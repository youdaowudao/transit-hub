package chanshui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"transithub/backend/internal/modules/connection_health"
)

// AIDetectionInput contains only the ordinary model detection parameters.
type AIDetectionInput struct {
	AccountID string `json:"accountId"`
	GroupID   string `json:"groupId"`
	Model     string `json:"model"`
	Preset    string `json:"preset"`
	DetectionOptions
}

func (input *AIDetectionInput) Normalize() error {
	input.AccountID = strings.TrimSpace(input.AccountID)
	input.GroupID = strings.TrimSpace(input.GroupID)
	if input.AccountID == "" || input.GroupID == "" || len(input.AccountID) > 128 || len(input.GroupID) > 128 || strings.ContainsAny(input.AccountID+input.GroupID, ":\r\n\t") {
		return problem(422, "account", "请填写有效的主站账号和分组编号；尚未提交检测")
	}
	if err := normalizeChoice(&input.Model, &input.Preset); err != nil {
		return err
	}
	return input.DetectionOptions.normalize()
}

type AIDetectionReceipt struct {
	ReportID string
	Message  string
}

// SubmitAI uses the same account resolution and author submission as a batch item.
// The caller is responsible for granting access to the explicitly named workspace.
func (s *Service) SubmitAI(ctx context.Context, owner Owner, input AIDetectionInput, begin func() bool) (AIDetectionReceipt, error) {
	if !s.cfg.ChanshuiEnabled {
		return AIDetectionReceipt{}, disabled()
	}
	legacyProtocol := input.Protocol == LegacyGroupProtocol
	if legacyProtocol {
		input.Protocol = ""
	}
	if err := input.Normalize(); err != nil {
		return AIDetectionReceipt{}, err
	}
	reader, ok := s.targets.(workspaceTargetReader)
	if !ok {
		return AIDetectionReceipt{}, problem(503, "account", "当前版本无法核对指定工作区的账号，请更新调度站；没有提交检测")
	}
	targetID := "sub2api:" + owner.WorkspaceID + ":" + input.AccountID
	audit, err := reader.ResolveAuditContextInWorkspace(ctx, owner.UserID, owner.WorkspaceID, targetID, input.GroupID, true)
	if err != nil {
		return AIDetectionReceipt{}, problem(409, "account", err.Error())
	}
	if !audit.CanRun {
		return AIDetectionReceipt{}, problem(422, "account", audit.Reason)
	}
	if audit.WorkspaceID != owner.WorkspaceID || audit.TargetID != targetID || audit.AccountID != input.AccountID || audit.GroupID != input.GroupID {
		return AIDetectionReceipt{}, problem(409, "account", "账号已不属于指定工作区或分组，请重新核对账号；没有提交检测")
	}
	if legacyProtocol {
		input.Protocol = audit.Protocol
	}
	result, err := s.submit(ctx, owner, audit, input.Model, input.Preset, input.DetectionOptions, begin)
	return AIDetectionReceipt{ReportID: result.ReportID, Message: result.Message}, err
}

func (s *Service) AICatalog(ctx context.Context, owner Owner) (connection_health.AuditCatalog, error) {
	if !s.cfg.ChanshuiEnabled {
		return connection_health.AuditCatalog{}, disabled()
	}
	reader, ok := s.targets.(catalogReader)
	if !ok {
		return connection_health.AuditCatalog{}, problem(503, "catalog", "当前版本无法读取检测账号名单，请更新调度站")
	}
	catalog, err := reader.ListAuditCatalog(ctx, owner.UserID, owner.WorkspaceID)
	if err != nil {
		var detail *connection_health.AuditCatalogError
		if errors.As(err, &detail) {
			return catalog, problem(detail.Status, "catalog", detail.Message)
		}
		return catalog, problem(503, "catalog", "读取检测账号名单失败，请检查主站连接与后端日志")
	}
	if catalog.WorkspaceID != owner.WorkspaceID {
		return connection_health.AuditCatalog{}, problem(409, "workspace", "账号名单与指定工作区不一致，请重试")
	}
	return catalog, nil
}

// ReadAIReport returns the author's full, already credential-redacted report and
// progress JSON. Only the AI task owner association may supply the report ID.
func (s *Service) ReadAIReport(ctx context.Context, id string) (json.RawMessage, error) {
	if !s.cfg.ChanshuiEnabled {
		return nil, disabled()
	}
	if !reportIDPattern.MatchString(id) {
		return nil, problem(404, "report", "报告编号无效，请核对原检测任务")
	}
	var report json.RawMessage
	err := s.callAuthor(ctx, http.MethodGet, "/api/detect/"+id, "读取检测结果", nil, "", 200, &report, nil)
	return report, err
}

// AIHistory uses the original Hub report associations, including reports created
// from the normal UI. A report without a Hub workspace association cannot be
// assigned to a workspace by the caller.
func (s *Service) AIHistory(ctx context.Context, owner Owner, from, to time.Time) ([]Report, error) {
	if !s.cfg.ChanshuiEnabled {
		return nil, disabled()
	}
	reader, ok := s.reports.(interface {
		listWorkspace(context.Context, Owner, time.Time, time.Time) ([]Report, error)
	})
	if !ok {
		return nil, reportReadProblem()
	}
	reports, err := reader.listWorkspace(ctx, owner, from, to)
	if err != nil {
		return nil, reportReadProblem()
	}
	sanitizeReportModels(reports)
	return reports, nil
}

func (s *Service) checkAIHistoryOwner(ctx context.Context, owner Owner, id string) error {
	if !s.cfg.ChanshuiEnabled {
		return disabled()
	}
	if !reportIDPattern.MatchString(id) {
		return problem(404, "report", "没有找到此工作区的报告，请核对报告编号和保存期限")
	}
	if s.reports == nil {
		return reportReadProblem()
	}
	report, err := s.reports.get(ctx, owner.UserID, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && report.Owner != owner) {
		return problem(404, "report", "没有找到此工作区的报告，请核对报告编号和保存期限")
	}
	if err != nil {
		return reportReadProblem()
	}
	return nil
}

func (s *Service) AIHistoryReport(ctx context.Context, owner Owner, id string) (json.RawMessage, error) {
	if err := s.checkAIHistoryOwner(ctx, owner, id); err != nil {
		return nil, err
	}
	return s.ReadAIReport(ctx, id)
}

// The author stores the vision question image separately from the report JSON.
func (s *Service) AIHistoryImage(ctx context.Context, owner Owner, id string) ([]byte, error) {
	if err := s.checkAIHistoryOwner(ctx, owner, id); err != nil {
		return nil, err
	}
	if err := s.runtime.ensure(ctx); err != nil {
		return nil, err
	}
	res, err := s.runtime.probe(ctx, "/api/reports/"+id+"/vision.png")
	if err != nil {
		return nil, problem(502, "report", "读取报告识图图片失败，请检查检测服务后重试")
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return nil, problem(404, "report", "此报告没有可用的识图图片，请查看报告中识图检测的状态")
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" {
		return nil, problem(502, "report", "检测服务未返回有效识图图片，请检查检测服务日志后重试")
	}
	const maxImage = 8 << 20
	image, err := io.ReadAll(io.LimitReader(res.Body, maxImage+1))
	if err != nil || len(image) > maxImage {
		return nil, problem(502, "report", "识图图片读取失败或超过大小限制，请在检测站查看原报告")
	}
	return image, nil
}
