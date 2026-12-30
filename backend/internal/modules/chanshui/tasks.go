package chanshui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"transithub/backend/internal/modules/connection_health"
)

// The author server uses this ID for ownership of Hub-submitted reports. The
// Hub keeps the submitting user and original account in PostgreSQL instead of
// storing the author's task token.
const hubVisitorID = "4b129ac10e4c4604a0feecc0dfe76339"
const retryContextMessage = "原报告的账号、分组、地址或协议已变化，请新建检测；原报告没有修改。"

var reportIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type DetectInput struct {
	TargetID string `json:"targetId"`
	GroupID  string `json:"groupId"`
	Model    string `json:"model"`
	Preset   string `json:"preset"`
	DetectionOptions
	ExpectedContext ExpectedContext `json:"expectedContext"`
}

type detectResult struct {
	ReportID string `json:"reportId"`
	Saved    bool   `json:"saved"`
	Message  string `json:"message,omitempty"`
}

const DefaultDetectionPreset = "deep"

func normalizeChoice(model, preset *string) error {
	*model = strings.TrimSpace(*model)
	if *model == "" || len(*model) > 256 || strings.ContainsAny(*model, "\r\n\t") {
		return problem(422, "model", "请选用有效模型后重试；这次没有提交检测")
	}
	if looksLikeAPIKey(*model) {
		return problem(422, "model", "模型名称疑似误填了 API Key，请改填模型名后重试。本次请求已拦截。")
	}
	*preset = strings.ToLower(strings.TrimSpace(*preset))
	if *preset == "" {
		*preset = DefaultDetectionPreset
	}
	if *preset != "fast" && *preset != "standard" && *preset != "deep" {
		return problem(422, "preset", "检测预设无效，请选择快速、标准或深度后重试；这次没有提交检测")
	}
	return nil
}

func validateTaskContext(owner Owner, input DetectInput, audit connection_health.AuditContext) error {
	if !audit.CanRun {
		return problem(422, "account", audit.Reason)
	}
	if expected(audit) != input.ExpectedContext || audit.WorkspaceID != owner.WorkspaceID || audit.TargetID != input.TargetID || audit.GroupID != input.GroupID {
		return problem(409, "context", "账号、分组、地址或协议已变化，请刷新账号信息后重新确认；尚未发出检测请求")
	}
	return nil
}

func (s *Service) detect(ctx context.Context, owner Owner, input DetectInput) (detectResult, error) {
	if err := normalizeChoice(&input.Model, &input.Preset); err != nil {
		return detectResult{}, err
	}
	if err := input.DetectionOptions.normalize(); err != nil {
		return detectResult{}, err
	}
	audit, err := s.targets.ResolveAuditContext(ctx, owner.UserID, input.TargetID, input.GroupID, true)
	if err != nil {
		return detectResult{}, problem(409, "account", err.Error())
	}
	if err := validateTaskContext(owner, input, audit); err != nil {
		return detectResult{}, err
	}
	return s.submit(ctx, owner, audit, input.Model, input.Preset, input.DetectionOptions, nil)
}

func (s *Service) submit(ctx context.Context, owner Owner, audit connection_health.AuditContext, model, preset string, options DetectionOptions, begin func() bool) (detectResult, error) {
	contextProtocol := audit.Protocol
	options.Protocol = options.protocolFor(model, audit)
	audit.Protocol = options.Protocol
	cred, err := detectionCredential(audit, model)
	if err != nil {
		return detectResult{}, err
	}
	var response struct {
		ReportID string `json:"report_id"`
	}
	body := struct {
		DetectionOptions
		BaseURL       string `json:"base_url"`
		Key           string `json:"key"`
		AnthropicAuth string `json:"anthropic_auth"`
		Model         string `json:"model"`
		Preset        string `json:"preset"`
	}{options, cred.BaseURL, cred.Key, cred.AnthropicAuth, model, preset}
	if err := s.callAuthor(ctx, http.MethodPost, "/api/detect", "提交检测", body, cred.Key, 202, &response, begin); err != nil {
		return detectResult{}, err
	}
	if !reportIDPattern.MatchString(response.ReportID) {
		return detectResult{}, unknownSubmission("检测程序未返回可用的报告编号")
	}
	report := Report{
		ReportID: response.ReportID, Owner: owner, TargetID: audit.TargetID, AccountID: audit.AccountID,
		AccountName: audit.AccountName, GroupID: audit.GroupID, Model: model, BaseURL: audit.BaseURL, Protocol: audit.Protocol, ContextProtocol: contextProtocol, CreatedAt: time.Now().UTC(),
	}
	// The author already accepted the report. Keep the association even if the
	// browser leaves while waiting for the response, subject to a short limit.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if s.reports != nil && s.reports.save(saveCtx, report) == nil {
		return detectResult{ReportID: report.ReportID, Saved: true}, nil
	}
	log.Print("chanshui: author accepted a report, but its account association could not be saved")
	return detectResult{ReportID: report.ReportID, Message: fmt.Sprintf("检测已提交（报告编号 %s），但未能记录原账号，不能重试；请不要重复提交。", report.ReportID)}, nil
}

func (s *Service) retryReport(ctx context.Context, owner Owner, id string) error {
	missing := problem(404, "report", "没有找到当前登录可用的原账号记录，可能已超过30天、由其他用户提交或提交时未保存账号。请核对报告和工作区或新建检测；原报告没有修改")
	if !reportIDPattern.MatchString(id) {
		return missing
	}
	if s.reports == nil {
		return reportReadProblem()
	}
	r, err := s.reports.get(ctx, owner.UserID, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return missing
	}
	if err != nil {
		return reportReadProblem()
	}
	if r.Owner.UserID != owner.UserID {
		return missing
	}
	rejected := problem(409, "context", retryContextMessage)
	if r.Owner.WorkspaceID != owner.WorkspaceID {
		return rejected
	}
	if looksLikeAPIKey(r.Model) {
		return problem(422, "model", "原报告的模型名称疑似误填了 API Key，请填写正确的模型名后新建检测。")
	}
	audit, err := s.targets.ResolveAuditContext(ctx, owner.UserID, r.TargetID, r.GroupID, true)
	if err != nil {
		rejected.Detail = err.Error()
		return rejected
	}
	contextProtocol := r.ContextProtocol
	if contextProtocol == "" {
		contextProtocol = r.Protocol // Reports created before independent protocol selection.
	}
	if !audit.CanRun || audit.WorkspaceID != r.Owner.WorkspaceID || audit.TargetID != r.TargetID || audit.GroupID != r.GroupID || audit.AccountID != r.AccountID || audit.BaseURL != r.BaseURL || audit.Protocol != contextProtocol {
		rejected.Detail = audit.Reason
		return rejected
	}
	audit.Protocol = r.Protocol
	cred, err := detectionCredential(audit, r.Model)
	if err != nil {
		return err
	}
	return s.callAuthor(ctx, http.MethodPost, "/api/detect/"+id+"/retry", "重试失败项", map[string]string{"key": cred.Key, "anthropic_auth": cred.AnthropicAuth}, cred.Key, 202, nil, nil)
}

func reportReadProblem() *Problem {
	return problem(503, "reports", "读取报告账号关联失败，未重试任何报告；请检查调度站数据库与后端日志后重试")
}

func (s *Service) targetInfo(w http.ResponseWriter, r *http.Request, owner Owner, target, action string) {
	modelsCall := action == "models"
	if (modelsCall && r.Method != http.MethodPost) || (!modelsCall && r.Method != http.MethodGet) {
		w.WriteHeader(405)
		return
	}
	var input struct {
		GroupID         string          `json:"groupId"`
		ExpectedContext ExpectedContext `json:"expectedContext"`
	}
	if modelsCall {
		if err := decode(r, &input); err != nil {
			fail(w, err)
			return
		}
	} else {
		input.GroupID = r.URL.Query().Get("groupId")
	}
	audit, err := s.targets.ResolveAuditContext(r.Context(), owner.UserID, target, input.GroupID, modelsCall)
	if err != nil {
		fail(w, problem(409, "account", err.Error()))
		return
	}
	if audit.WorkspaceID != owner.WorkspaceID {
		fail(w, problem(409, "workspace", "工作区已切换，请重新打开账号后重试"))
		return
	}
	if !modelsCall {
		reply(w, 200, struct {
			connection_health.AuditContext
			ExpectedContext ExpectedContext `json:"expectedContext"`
		}{audit, expected(audit)})
		return
	}
	if !audit.CanRun {
		fail(w, problem(422, "account", audit.Reason))
		return
	}
	if expected(audit) != input.ExpectedContext {
		fail(w, problem(409, "context", "账号地址、分组或协议已变化，请刷新账号后重新读取模型"))
		return
	}
	cred, err := checkedCredential(audit)
	if err != nil {
		fail(w, err)
		return
	}
	var list struct {
		Models []string `json:"models"`
	}
	body := map[string]string{"protocol": cred.Protocol, "base_url": cred.BaseURL, "key": cred.Key, "anthropic_auth": cred.AnthropicAuth}
	if err := s.callAuthor(r.Context(), http.MethodPost, "/api/models", "读取上游模型列表", body, cred.Key, 200, &list, nil); err != nil {
		fail(w, err)
		return
	}
	models := make([]map[string]string, 0, len(list.Models))
	for _, id := range list.Models {
		if id != "" && !looksLikeAPIKey(id) && (cred.Key == "" || !strings.Contains(id, cred.Key)) {
			models = append(models, map[string]string{"id": id})
		}
	}
	reply(w, 200, map[string]any{"models": models})
}

func unknownSubmission(cause string) *Problem {
	p := problem(502, "submission", cause+"，不能确认是否已提交；请先在左侧报告列表核查，不要重复提交")
	p.OperationResult, p.Retryable = "unknown", false
	return p
}

func redactKey(message, key string) string {
	if key != "" {
		return strings.ReplaceAll(message, key, "[已隐藏]")
	}
	return message
}

func (s *Service) callAuthor(ctx context.Context, method, path, action string, body any, key string, want int, out any, begin func() bool) error {
	if err := s.runtime.ensure(ctx); err != nil {
		return err
	}
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.runtime.target.String()+path, reader)
	if err != nil {
		return problem(503, action, action+"的请求无法创建，请检查检测服务配置后重试；尚未发送")
	}
	req.Header.Set("X-Visitor-ID", hubVisitorID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if begin != nil && !begin() {
		return problem(409, "batch-stop", "已停止批量，未开始此项检测")
	}
	res, err := s.runtime.client.Do(req)
	asking := path == "/api/ask"
	mutation := want == http.StatusAccepted || asking
	unknown := unknownSubmission
	if asking {
		unknown = unknownAsk
	}
	if err != nil {
		cause := redactKey(err.Error(), key)
		if mutation {
			return unknown(action + "未收到检测程序响应：" + cause)
		}
		return problem(502, action, action+"未收到检测程序响应："+cause+"；没有提交检测，请检查检测服务后重试")
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		var rejected struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&rejected)
		why := redactKey(strings.TrimSpace(rejected.Error), key)
		if why == "" {
			why = fmt.Sprintf("检测程序未返回具体原因（HTTP %d），请查看检测服务日志", res.StatusCode)
			if mutation && (res.StatusCode >= 500 || res.StatusCode < 400) {
				return unknown(action + "失败：" + why)
			}
		}
		if asking && (res.StatusCode >= 500 || res.StatusCode < 400) {
			return unknown(action + "失败：" + why)
		}
		status := res.StatusCode
		if status < 400 || status > 599 {
			status = 502
		}
		return problem(status, action, action+"失败："+why+"；本次没有接受这项操作，请按上述原因处理后再试")
	}
	if out != nil && json.NewDecoder(res.Body).Decode(out) != nil {
		if mutation {
			return unknown(action + "的受理响应无法读取")
		}
		return problem(502, action, action+"的响应格式无法读取，请检查检测服务版本后重试；没有提交检测")
	}
	return nil
}

func (s *Service) taskRoute(w http.ResponseWriter, r *http.Request, owner Owner, parts []string) {
	ctx := r.Context()
	switch {
	case len(parts) == 1 && parts[0] == "detect" && r.Method == http.MethodPost:
		var input DetectInput
		if err := decode(r, &input); err != nil {
			fail(w, err)
			return
		}
		out, err := s.detect(ctx, owner, input)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, 202, out)
	case len(parts) == 1 && parts[0] == "ask" && r.Method == http.MethodPost:
		var input AskInput
		if err := decode(r, &input); err != nil {
			fail(w, err)
			return
		}
		out, err := s.ask(ctx, owner, input)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, 200, out)
	case len(parts) == 1 && parts[0] == "reports" && r.Method == http.MethodGet:
		if s.reports == nil {
			fail(w, reportReadProblem())
			return
		}
		items, err := s.reports.list(ctx, owner.UserID)
		if err != nil {
			fail(w, reportReadProblem())
			return
		}
		sanitizeReportModels(items)
		reply(w, 200, map[string]any{"reports": items})
	case len(parts) == 3 && parts[0] == "reports" && parts[2] == "retry" && r.Method == http.MethodPost:
		if err := s.retryReport(ctx, owner, parts[1]); err != nil {
			fail(w, err)
			return
		}
		reply(w, 202, map[string]string{"reportId": parts[1]})
	case parts[0] == "batches":
		s.batchRoute(w, r, owner, parts)
	default:
		fail(w, problem(404, "route", "没有找到此检测操作，请重新打开模型检测窗口后重试"))
	}
}
