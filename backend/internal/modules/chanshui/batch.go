package chanshui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"transithub/backend/internal/modules/connection_health"
)

type catalogReader interface {
	ListAuditCatalog(context.Context, string, string) (connection_health.AuditCatalog, error)
}

type workspaceTargetReader interface {
	ResolveAuditContextInWorkspace(context.Context, string, string, string, string, bool) (connection_health.AuditContext, error)
}

type BatchInput struct {
	GroupID   string   `json:"groupId"`
	TargetIDs []string `json:"targetIds"`
	Model     string   `json:"model"`
	Preset    string   `json:"preset"`
	DetectionOptions
}

type BatchItem struct {
	TargetID    string `json:"targetId"`
	AccountName string `json:"accountName"`
	State       string `json:"state"`
	Message     string `json:"message,omitempty"`
	ReportID    string `json:"reportId,omitempty"`
}

type Batch struct {
	ID      string `json:"id"`
	GroupID string `json:"groupId"`
	Model   string `json:"model"`
	Preset  string `json:"preset"`
	DetectionOptions
	Stopped bool        `json:"stopped"`
	Done    bool        `json:"done"`
	Items   []BatchItem `json:"items"`
	owner   Owner
}

func (s *Service) startBatch(ctx context.Context, owner Owner, input BatchInput) (Batch, error) {
	if err := normalizeChoice(&input.Model, &input.Preset); err != nil {
		return Batch{}, err
	}
	if err := input.DetectionOptions.normalize(); err != nil {
		return Batch{}, err
	}
	if len(input.TargetIDs) == 0 {
		return Batch{}, problem(422, "account", "请在检测页勾选要检测的账号；本次没有提交检测")
	}
	selected := make(map[string]struct{}, len(input.TargetIDs))
	for _, id := range input.TargetIDs {
		if id == "" {
			return Batch{}, problem(422, "account", "所选账号编号为空，请重新选择账号；本次没有提交检测")
		}
		if _, exists := selected[id]; exists {
			return Batch{}, problem(422, "account", "所选账号重复，请重新选择账号；本次没有提交检测")
		}
		selected[id] = struct{}{}
	}
	reader, ok := s.targets.(catalogReader)
	if !ok {
		return Batch{}, problem(503, "catalog", "无法读取分组账号，请更新调度站后重新打开分组；没有提交检测")
	}
	if _, ok := s.targets.(workspaceTargetReader); !ok {
		return Batch{}, problem(503, "account", "无法核查原工作区的账号信息，请更新调度站后重新打开分组；没有提交检测")
	}
	catalog, err := reader.ListAuditCatalog(ctx, owner.UserID, owner.WorkspaceID)
	if err != nil {
		var known *connection_health.AuditCatalogError
		if errors.As(err, &known) {
			return Batch{}, problem(known.Status, "catalog", known.Message)
		}
		return Batch{}, problem(503, "catalog", "读取分组账号失败，请检查分组健康和后端日志后重试；没有提交检测")
	}
	if catalog.WorkspaceID != owner.WorkspaceID {
		return Batch{}, problem(409, "workspace", "分组账号名单不属于此次工作区，请重新打开模型检测；没有提交检测")
	}
	batch := &Batch{owner: owner, GroupID: input.GroupID, Model: input.Model, Preset: input.Preset, DetectionOptions: input.DetectionOptions}
	for _, group := range catalog.Groups {
		if group.ID == input.GroupID {
			for _, account := range group.Accounts {
				if _, exists := selected[account.TargetID]; !exists {
					continue
				}
				batch.Items = append(batch.Items, BatchItem{TargetID: account.TargetID, AccountName: account.AccountName, State: "waiting"})
				delete(selected, account.TargetID)
			}
			break
		}
	}
	if len(selected) != 0 || len(batch.Items) == 0 {
		return Batch{}, problem(422, "catalog", "有选中的账号已经不属于当前分组名单，请更新分组和账号后重新选择；本次没有提交任何检测")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Batch{}, problem(503, "batch", "无法生成批量编号，请稍后重试；没有提交检测")
	}
	batch.ID = hex.EncodeToString(id[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return Batch{}, problem(503, "batch", closingMessage)
	}
	s.batches[batch.ID] = batch
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		s.runBatch(batch, 10*time.Second)
	}()
	return snapshotBatch(batch), nil
}

func snapshotBatch(batch *Batch) Batch {
	result := *batch
	result.Items = append([]BatchItem(nil), batch.Items...)
	return result
}

func (s *Service) batchByOwner(user, id string, stop bool) (Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := s.batches[id]
	if batch == nil || batch.owner.UserID != user {
		return Batch{}, problem(404, "batch", "没有找到你的这批检测。若调度站刚重启，未提交的账号不会继续，请重新选择分组")
	}
	if stop && !batch.Done {
		batch.Stopped = true
	}
	return snapshotBatch(batch), nil
}

func (s *Service) runBatch(batch *Batch, interval time.Duration) {
	defer func() {
		s.mu.Lock()
		batch.Done = true
		s.mu.Unlock()
	}()
	for i := range batch.Items {
		s.mu.Lock()
		item := batch.Items[i]
		stopped := batch.Stopped
		s.mu.Unlock()
		if s.ctx.Err() != nil {
			return
		}
		var result detectResult
		var err error
		if stopped {
			err = problem(409, "batch-stop", "已停止批量，未开始此项检测")
		} else {
			result, err = s.submitBatchItem(batch, item.TargetID)
		}
		s.mu.Lock()
		if err != nil {
			p := asProblem(err)
			item.State, item.Message = "not_submitted", p.Message
			if p.Detail != "" {
				item.Message += " " + p.Detail
			}
		} else {
			item.State, item.ReportID, item.Message = "running", result.ReportID, result.Message
		}
		batch.Items[i] = item
		s.mu.Unlock()
		if result.ReportID == "" {
			continue
		}
		if !s.waitBatchItem(result.ReportID, interval) {
			return
		}
		s.mu.Lock()
		batch.Items[i].State = "ended"
		s.mu.Unlock()
	}
}

func (s *Service) submitBatchItem(batch *Batch, target string) (detectResult, error) {
	reader := s.targets.(workspaceTargetReader)
	audit, err := reader.ResolveAuditContextInWorkspace(s.ctx, batch.owner.UserID, batch.owner.WorkspaceID, target, batch.GroupID, true)
	if err != nil {
		return detectResult{}, problem(409, "account", err.Error())
	}
	if !audit.CanRun {
		return detectResult{}, problem(422, "account", audit.Reason)
	}
	if audit.WorkspaceID != batch.owner.WorkspaceID || audit.TargetID != target || audit.GroupID != batch.GroupID {
		return detectResult{}, problem(409, "account", "账号已不属于原分组或工作区；本次没有提交检测")
	}
	return s.submit(s.ctx, batch.owner, audit, batch.Model, batch.Preset, batch.DetectionOptions, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !batch.Stopped && s.ctx.Err() == nil
	})
}

func (s *Service) waitBatchItem(id string, interval time.Duration) bool {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return false
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(s.ctx, startupTimeout+10*time.Second)
			var status struct {
				Status string `json:"status"`
			}
			err := s.callAuthor(ctx, http.MethodGet, "/api/detect/"+id, "读取批量检测结果", nil, "", 200, &status, nil)
			cancel()
			if err == nil {
				switch status.Status {
				case "done", "partial", "failed", "cancelled", "interrupted":
					return true
				}
			}
		}
	}
}

func (s *Service) batchRoute(w http.ResponseWriter, r *http.Request, owner Owner, parts []string) {
	var out Batch
	var err error
	status := 200
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		var input BatchInput
		if err := decode(r, &input); err != nil {
			fail(w, err)
			return
		}
		out, err = s.startBatch(r.Context(), owner, input)
		status = 202
	case len(parts) == 2 && r.Method == http.MethodGet:
		out, err = s.batchByOwner(owner.UserID, parts[1], false)
	case len(parts) == 3 && parts[2] == "stop" && r.Method == http.MethodPost:
		out, err = s.batchByOwner(owner.UserID, parts[1], true)
	default:
		w.WriteHeader(405)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, status, out)
}
