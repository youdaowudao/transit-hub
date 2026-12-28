package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/workspacescope"
)

type mainSyncSettings interface {
	ListAccountSyncWorkspaces(context.Context) ([]settings.MainAccountSyncWorkspace, error)
	AccountSyncWorkspace(context.Context, workspacescope.Scope, bool) (settings.MainAccountSyncWorkspace, error)
}
type mainSyncJob func(context.Context, string, string, followProgress) (int, error)
type MainAccountSyncSchedule struct {
	configs mainSyncSettings
	redis   *redis.Client
	run     mainSyncJob
	now     func() time.Time
	service *Service
	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewMainAccountSyncSchedule(cfg *settings.Service, sites *Service, client *redis.Client) *MainAccountSyncSchedule {
	sites.followStore = client
	sites.followConfig = cfg
	return &MainAccountSyncSchedule{configs: cfg, service: sites, redis: client, run: sites.syncMainAccounts, now: time.Now}
}
func syncPrefix(scope workspacescope.Scope) string {
	return "my-sites:account-sync:" + scheduleScopeKey(scope) + ":"
}

func (s *MainAccountSyncSchedule) RecentSync(ctx context.Context, scope workspacescope.Scope) (*settings.MainAccountSyncRecord, error) {
	if s.redis == nil {
		return nil, errors.New("Redis 尚未连接")
	}
	body, err := s.redis.Get(ctx, syncPrefix(scope)+"last").Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	var last settings.MainAccountSyncRecord
	if err != nil || json.Unmarshal(body, &last) != nil || last.StartedAt.IsZero() {
		return nil, errors.New("最近的同步记录暂时无法读取")
	}
	return &last, nil
}

func syncDue(now time.Time, cfg settings.MainAccountSyncWorkspace, last *settings.MainAccountSyncRecord) bool {
	return cfg.Enabled && cfg.Problem == "" && (last == nil || !now.Before(last.StartedAt.Add(time.Duration(cfg.IntervalMinutes)*time.Minute)))
}

func (s *MainAccountSyncSchedule) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if err := s.tick(ctx); err != nil && ctx.Err() == nil {
				log.Print("[main-account-sync] 本轮主站资料同步失败，请在设置查看结果，核对本地存储与主站登录。")
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	}()
}
func (s *MainAccountSyncSchedule) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *MainAccountSyncSchedule) tick(ctx context.Context) error {
	workspaces, err := s.configs.ListAccountSyncWorkspaces(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, item := range workspaces {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !item.Enabled || item.Problem != "" {
			continue
		}
		last, err := s.RecentSync(ctx, item.Scope)
		if err == nil && syncDue(s.now(), item, last) {
			err = s.attempt(ctx, item.Scope)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

var releaseFollowLock = redis.NewScript(`if redis.call("get",KEYS[1])==ARGV[1] then return redis.call("del",KEYS[1]) end return 0`)
var finishFollowRound = redis.NewScript(`
if redis.call("get",KEYS[1])~=ARGV[1] then return 0 end
redis.call("set",KEYS[2],ARGV[2])
redis.call("del",KEYS[3])
local values=cjson.decode(ARGV[3])
for id,stamp in pairs(values) do redis.call("hset",KEYS[3],id,stamp) end
redis.call("set",KEYS[4],ARGV[4])
redis.call("del",KEYS[1])
return 1`)

func (s *MainAccountSyncSchedule) attempt(ctx context.Context, scope workspacescope.Scope) error {
	id, err := notifications.NewID()
	if err != nil {
		return err
	}
	prefix := syncPrefix(scope)
	locked, err := s.redis.SetNX(ctx, prefix+"lock", id, 6*time.Minute).Result()
	if err != nil || !locked {
		return err
	}
	defer func() {
		done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = releaseFollowLock.Run(done, s.redis, []string{prefix + "lock"}, id).Err()
	}()
	cfg, err := s.configs.AccountSyncWorkspace(ctx, scope, false)
	if err != nil {
		return err
	}
	last, err := s.RecentSync(ctx, scope)
	now := s.now().UTC()
	if err != nil || !syncDue(now, cfg, last) {
		return err
	}
	record := settings.MainAccountSyncRecord{StartedAt: now}
	if last != nil {
		record.LastSuccessAt = last.LastSuccessAt
		record.Failures = last.Failures
	}
	p := followProgress{stats: &followCounts{}, cursors: map[string]int64{}, reasons: map[string]string{}}
	values, err := s.redis.HGetAll(ctx, prefix+"cursor").Result()
	if err != nil {
		return err
	}
	for account, text := range values {
		stamp, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return errors.New("无法核对账号的上次使用时间")
		}
		p.cursors[account] = stamp
	}
	data, err := s.redis.Get(ctx, prefix+"unbound").Bytes()
	if err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	if err == nil && (json.Unmarshal(data, &p.reasons) != nil || p.reasons == nil) {
		return errors.New("无法核实最近账号同步进度")
	}
	job, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	changed, runErr := s.run(job, scope.UserID, scope.AdminAccountID, p)
	if runErr == nil {
		runErr = job.Err()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	current, err := s.configs.AccountSyncWorkspace(finishCtx, scope, false)
	if err != nil || !current.Enabled || current.Problem != "" {
		return err
	}
	end := s.now().UTC()
	record.FinishedAt = &end
	record.Updated = changed
	record.Registered = p.stats.registered
	record.Verified = p.stats.verified
	record.VerificationFailures = p.stats.failures
	if p.stats.inventoryDone && errors.Is(runErr, context.DeadlineExceeded) && !errors.Is(runErr, errSaveFollow) {
		// The inventory transaction succeeded. Individual verification cursors
		// are saved only for completed proofs, so unfinished accounts remain due.
		runErr = nil
	}
	if runErr == nil {
		record.LastSuccessAt = &end
		record.Failures = 0
	} else {
		record.Error = syncStepProblem(runErr)
		record.Failures++
	}
	payload, _ := json.Marshal(record)
	stamps := make(map[string]string, len(p.cursors))
	for account, stamp := range p.cursors {
		stamps[account] = strconv.FormatInt(stamp, 10)
	}
	cursor, _ := json.Marshal(stamps)
	reasons, _ := json.Marshal(p.reasons)
	written, err := finishFollowRound.Run(finishCtx, s.redis, []string{prefix + "lock", prefix + "last", prefix + "cursor", prefix + "unbound"}, id, payload, cursor, reasons).Int()
	if err != nil {
		return err
	}
	if written != 1 {
		return errFollowStale
	}
	if err = s.CheckSyncSilence(finishCtx, scope); err != nil {
		return err
	}
	return runErr
}

type inventoryProblem string

func (e inventoryProblem) Error() string { return string(e) }
func inventoryFailure(step string, err error) error {
	prefix := "读取主站" + step + "列表失败，"
	var request *upstream.RequestError
	if errors.As(err, &request) {
		switch {
		case request.Timeout:
			return inventoryProblem(prefix + "主站响应超时，下轮重试")
		case request.StatusCode >= 300 && request.StatusCode <= 599:
			reason := "请检查主站服务"
			switch request.StatusCode {
			case 401:
				reason = "登录已失效，请重新登录"
			case 403:
				reason = "管理员权限不足，请核对权限"
			case 429:
				reason = "主站限制请求频率，下轮重试"
			}
			return inventoryProblem(fmt.Sprintf("%sHTTP %d，%s", prefix, request.StatusCode, reason))
		case request.MessageKey == upstream.ErrorInvalidResponse:
			return inventoryProblem(prefix + "返回格式无效或分页不完整，本轮保留原资料")
		case request.MessageKey == upstream.ErrorAuth:
			return inventoryProblem(prefix + "管理员登录已失效，请重新登录")
		case request.MessageKey == upstream.ErrorNetwork:
			return inventoryProblem(prefix + "无法连接主站，请检查网络")
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return inventoryProblem(prefix + "请求超时，下轮重试")
	}
	return inventoryProblem(prefix + "主站未返回有效数据，下轮重试")
}

func syncStepProblem(err error) string {
	var detail inventoryProblem
	if errors.As(err, &detail) {
		return detail.Error()
	}
	switch {
	case errors.Is(err, errSaveFollow):
		return errSaveFollow.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "主站资料同步超过 5 分钟，剩余账号将在下轮重试"
	}
	// Whitelist local diagnostics. Never persist arbitrary transport or SQL errors.
	switch err.Error() {
	case "主站账号编号或名称不完整，本轮保留原资料", "主站账号编号重复，本轮保留原资料", "请在主站管理重新登录 Sub2API 管理员账号":
		return err.Error()
	}
	return "读取或保存对接资料失败，请检查调度站数据库，下一轮将重试"
}
func (s *MainAccountSyncSchedule) CheckSyncSilence(ctx context.Context, scope workspacescope.Scope) error {
	cfg, err := s.configs.AccountSyncWorkspace(ctx, scope, false)
	if err != nil || !cfg.Enabled || cfg.Problem != "" {
		return err
	}
	last, err := s.RecentSync(ctx, scope)
	if err != nil {
		return err
	}
	prefix := syncPrefix(scope)
	created, err := time.Parse(time.RFC3339Nano, scope.CreatedAt)
	if err != nil {
		return err
	}
	since := created
	failures := 0
	if last != nil {
		failures = last.Failures
		if last.LastSuccessAt != nil {
			since = *last.LastSuccessAt
		}
	}
	if failures < 3 && s.now().Sub(since) <= 2*time.Duration(cfg.IntervalMinutes)*time.Minute {
		return nil
	}
	if s.service == nil || s.service.cleanupNoticeWriter == nil {
		return errors.New("缺少站内提醒服务")
	}
	repo, ok := s.service.connRepository.(*Repository)
	if !ok {
		return errors.New("未连接资料库")
	}
	tx, err := repo.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	key := fmt.Sprintf("main-sync:%s:%d", prefix, since.UnixNano())
	var sent bool
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))`, scope.AdminAccountID, key); err != nil {
		return err
	}
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM site_notifications WHERE user_id=$1 AND admin_account_id=$2 AND kind='connection.main_sync_delayed' AND event_key=$3)`, scope.UserID, scope.AdminAccountID, key).Scan(&sent); err != nil || sent {
		return err
	}
	_, _, err = s.service.cleanupNoticeWriter.AppendTx(ctx, tx, notifications.NoticeInput{UserID: scope.UserID, AdminAccountID: scope.AdminAccountID, Kind: "connection.main_sync_delayed", EventKey: key, SubjectType: "admin_account", SubjectID: scope.AdminAccountID, Level: notifications.LevelNormal, DiscoveredAt: s.now(), Content: notifications.Content{Title: "主站账号资料同步未完成", Summary: "本工作区多轮没有同步成功。请在设置查看最近一次同步结果，检查主站登录和调度服务。"}})
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read only the bounded diagnosis. Free-form station errors never enter the hash.
func (s *Service) AccountMappingReason(ctx context.Context, user, workspace, account string) string {
	repo, ok := s.connRepository.(*Repository)
	if !ok || s.followStore == nil || account == "" {
		return ""
	}
	scope, err := repo.CaptureCleanupWorkspace(ctx, user, workspace)
	if err != nil {
		return ""
	}
	data, err := s.followStore.Get(ctx, syncPrefix(scope)+"unbound").Bytes()
	var all map[string]string
	if err != nil || json.Unmarshal(data, &all) != nil {
		return ""
	}
	switch all[account] {
	case manualUnlinkReason, historicalBindingReason, "本轮核对超时，下轮重试", invalidMainGroups, errMainRequestAbsent.Error(), errBillNotFound.Error(), "主站账号尚未产生请求，等待首次用量后再登记", "站点名单读取失败，请检查上游登录和调度站缓存", "未找到地址唯一且已登录的上游站点", "请求号核对失败，请检查站点登录和账单完整性":
		return all[account]
	}
	return ""
}
