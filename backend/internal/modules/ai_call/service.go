package ai_call

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/connection_health"
)

type workspaceResolver interface {
	RequireCurrentID(context.Context, string) (string, error)
}
type detector interface {
	SubmitAI(context.Context, chanshui.Owner, chanshui.AIDetectionInput, func() bool) (chanshui.AIDetectionReceipt, error)
	ReadAIReport(context.Context, string) (json.RawMessage, error)
	AICatalog(context.Context, chanshui.Owner) (connection_health.AuditCatalog, error)
	AIHistory(context.Context, chanshui.Owner, time.Time, time.Time) ([]chanshui.Report, error)
	AIHistoryReport(context.Context, chanshui.Owner, string) (json.RawMessage, error)
	AIHistoryImage(context.Context, chanshui.Owner, string) ([]byte, error)
}
type taskStore interface {
	enabled(context.Context, chanshui.Owner) (bool, error)
	setEnabled(context.Context, chanshui.Owner, bool) error
	enqueue(context.Context, task) (task, error)
	get(context.Context, chanshui.Owner, string) (task, error)
	recover(context.Context) error
	next(context.Context, string) (task, error)
	update(context.Context, task) error
}

type Service struct {
	store     taskStore
	workspace workspaceResolver
	detector  detector
	user      string
	tokenHash []byte
	available bool
	wake      chan struct{}
	cancel    context.CancelFunc
	worker    sync.WaitGroup
}

func New(db *pgxpool.Pool, workspace workspaceResolver, detector detector, user, hash string, available bool) *Service {
	digest, err := hex.DecodeString(hash)
	if err != nil || len(digest) != sha256.Size {
		digest = nil
	}
	return &Service{store: repository{db}, workspace: workspace, detector: detector, user: user, tokenHash: digest, available: available, wake: make(chan struct{}, 1)}
}

func (s *Service) configured() bool {
	return s.user != "" && len(s.tokenHash) == sha256.Size && s.available
}

func (s *Service) authorized(token string) bool {
	if !s.configured() || !strings.HasPrefix(token, "th-ai-") || len(token) < 38 || len(token) > 256 {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(digest[:], s.tokenHash) == 1
}

func makeProblem(step, message, result string, retryable bool) *chanshui.Problem {
	return &chanshui.Problem{Step: step, Message: message, OperationResult: result, Retryable: retryable}
}

func safeProblem(err error) *chanshui.Problem {
	var p *chanshui.Problem
	if errors.As(err, &p) {
		return p
	}
	return makeProblem("storage", "无法确认任务记录，请检查调度站数据库与后端日志后使用原任务编号查询", "unknown", false)
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Start() {
	if !s.configured() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.worker.Add(1)
	go func() { defer s.worker.Done(); s.run(ctx) }()
}

func (s *Service) Shutdown(ctx context.Context) error {
	if s.cancel == nil {
		return nil
	}
	s.cancel()
	done := make(chan struct{})
	go func() { s.worker.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.store.recover(ctx); err == nil {
			break
		}
		if !s.wait(ctx, 5*time.Second) {
			return
		}
	}
	for ctx.Err() == nil {
		item, err := s.store.next(ctx, s.user)
		if err == nil {
			if item.Status == "submitting" {
				if !s.submit(ctx, &item) {
					return
				}
			}
			if item.Status == "running" {
				s.waitForReport(ctx, &item)
			} else if item.Status == "queued" {
				// A known author-side queue rejection is safe to wait and retry.
				if !pause(ctx, 10*time.Second) {
					return
				}
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			log.Print("ai call: cannot read detection queue")
		}
		if !s.wait(ctx, 10*time.Second) {
			return
		}
	}
}

func (s *Service) wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.wake:
		return true
	case <-timer.C:
		return true
	}
}

func pause(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *Service) submit(ctx context.Context, item *task) bool {
	allowed, err := s.store.enabled(ctx, item.Owner)
	if err != nil || !allowed {
		item.Status = "failed"
		item.Problem = makeProblem("permission", "模型检测权限不可用或读取失败，尚未提交；请检查授权开关与调度站数据库", "not_started", true)
	} else {
		// A second permission check immediately before the existing author send
		// prevents a disabled task from being submitted after account resolution.
		denied := false
		callCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		receipt, err := s.detector.SubmitAI(callCtx, item.Owner, item.AIDetectionInput, func() bool {
			ok, checkErr := s.store.enabled(callCtx, item.Owner)
			denied = checkErr != nil || !ok
			return !denied
		})
		cancel()
		if denied {
			item.Status = "failed"
			item.Problem = makeProblem("permission", "模型检测权限已关闭或无法确认，未提交；请检查授权后重新新建任务", "not_started", true)
		} else if err != nil {
			item.Problem = safeProblem(err)
			item.Status = "failed"
			if item.Problem.OperationResult == "unknown" {
				item.Status = "unknown"
			} else if item.Problem.Status == 429 && item.Problem.OperationResult == "not_started" {
				item.Status = "queued"
			}
		} else {
			item.Status = "running"
			item.Problem = nil
			item.ReportID, item.Message = receipt.ReportID, receipt.Message
		}
	}
	// Do not continue to another task until the accepted report or failure is durable.
	return s.persist(ctx, *item)
}

func (s *Service) persist(ctx context.Context, item task) bool {
	for {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := s.store.update(saveCtx, item)
		cancel()
		if err == nil {
			return true
		}
		if !s.wait(ctx, 5*time.Second) {
			return false
		}
	}
}

func reportStatus(report json.RawMessage) string {
	var state struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(report, &state)
	return state.Status
}

func terminal(status string) bool {
	switch status {
	case "done", "partial", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}

func (s *Service) waitForReport(ctx context.Context, item *task) {
	// The detector's existing maximum execution budget is 15 minutes. Allow
	// additional time for startup and temporarily unavailable report reads.
	deadline := time.Now().Add(20 * time.Minute)
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
		report, err := s.detector.ReadAIReport(readCtx, item.ReportID)
		cancel()
		if err == nil && terminal(reportStatus(report)) {
			item.Status = reportStatus(report)
			s.persist(ctx, *item)
			return
		}
		if time.Now().After(deadline) {
			item.Status = "unknown"
			item.Problem = makeProblem("report", "暂时无法确认检测是否结束，请按原任务编号查询报告或检查检测服务日志，勿重复提交", "unknown", false)
			s.persist(ctx, *item)
			return
		}
		if !pause(ctx, 10*time.Second) {
			return
		}
	}
}
