package my_sites

import (
	"context"
	"errors"
	"fmt"
	"github.com/redis/go-redis/v9"
	"os"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/shared/workspacescope"
)

type syncConfigFixture struct {
	cfg settings.MainAccountSyncWorkspace
}

func (f *syncConfigFixture) ListAccountSyncWorkspaces(context.Context) ([]settings.MainAccountSyncWorkspace, error) {
	return []settings.MainAccountSyncWorkspace{f.cfg}, nil
}
func (f *syncConfigFixture) AccountSyncWorkspace(context.Context, workspacescope.Scope, bool) (settings.MainAccountSyncWorkspace, error) {
	return f.cfg, nil
}
func syncFixture(t *testing.T) (*MainAccountSyncSchedule, *syncConfigFixture, *time.Time) {
	raw := os.Getenv("TEST_REDIS_URL")
	if raw == "" {
		t.Skip("explicit Redis fixture required")
	}
	opts, err := redis.ParseURL(raw)
	if err != nil {
		t.Fatal("invalid Redis fixture")
	}
	client := redis.NewClient(opts)
	at := time.Date(2026, 12, 24, 15, 55, 0, 0, time.UTC)
	cfg := &syncConfigFixture{}
	cfg.cfg.Scope = workspacescope.Scope{UserID: fmt.Sprintf("sync-fixture-%d", time.Now().UnixNano()), AdminAccountID: "test", CreatedAt: at.Format(time.RFC3339Nano)}
	cfg.cfg.Enabled = true
	cfg.cfg.IntervalMinutes = 30
	prefix := syncPrefix(cfg.cfg.Scope)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := client.Del(ctx, prefix+"last", prefix+"lock", prefix+"cursor", prefix+"unbound").Err(); err != nil {
			t.Error("fixture cleanup failed")
		}
		client.Close()
	})
	return &MainAccountSyncSchedule{configs: cfg, redis: client, now: func() time.Time { return at }}, cfg, &at
}

func TestConnectionFollowWatchDisabledInventory(t *testing.T) {
	cfg := &scheduleConfigFake{items: []settings.MainAccountCheckWorkspace{{Scope: workspacescope.Scope{AdminAccountID: "ws"}}}}
	s := InventorySchedule{configs: cfg}
	checks := 0
	s.SetSyncWatchdog(func(ctx context.Context, scope workspacescope.Scope) error { checks++; return nil })
	s.collect(t.Context(), time.Now())
	if checks != 1 {
		t.Fatalf("disabled inventory stopped watchdog calls=%d", checks)
	}
}
func TestConnectionFollowFailureStepRedis(t *testing.T) {
	s, cfg, _ := syncFixture(t)
	s.run = func(context.Context, string, string, followProgress) (int, error) {
		return 0, inventoryFailure("分组", context.DeadlineExceeded)
	}
	if s.tick(t.Context()) == nil {
		t.Fatal("missing error")
	}
	last, err := s.RecentSync(t.Context(), cfg.cfg.Scope)
	if err != nil || last == nil || !strings.Contains(last.Error, "分组列表") || strings.Contains(last.Error, "账单") {
		t.Fatal("lost group listing step")
	}
}
func TestConnectionFollowScheduleDueRestartAndTokenRedis(t *testing.T) {
	s, cfg, clock := syncFixture(t)
	prefix := syncPrefix(cfg.cfg.Scope)
	ctx := t.Context()
	calls := 0
	s.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
		calls++
		if calls > 1 && p.pending("5", time.Unix(1, 123)) {
			t.Error("lost exact cursor")
		}
		p.record("5", "", true, time.Unix(1, 123))
		p.record("6", "未核对", false, time.Unix(2, 0))
		if calls == 3 {
			if err := s.redis.Set(ctx, prefix+"lock", "replacement", time.Minute).Err(); err != nil {
				t.Fatal("replace lock")
			}
			p.record("5", "", true, time.Unix(3, 0))
		}
		return 1, nil
	}
	tick := func(want int) {
		t.Helper()
		if err := s.tick(ctx); err != nil || calls != want {
			t.Fatalf("calls=%d want %d err=%v", calls, want, err)
		}
	}
	tick(1)
	*clock = clock.Add(10 * time.Minute)
	tick(1)
	cfg.cfg.IntervalMinutes = 10
	tick(2)
	s = &MainAccountSyncSchedule{configs: cfg, redis: s.redis, now: s.now, run: s.run}
	tick(2)
	*clock = clock.Add(10 * time.Minute)
	cfg.cfg.Enabled = false
	tick(2)
	cfg.cfg.Enabled = true
	if err := s.tick(ctx); !errors.Is(err, errFollowStale) {
		t.Fatal("expired round published")
	}
	tick(3)
	if s.redis.Get(ctx, prefix+"lock").Val() != "replacement" || s.redis.HGet(ctx, prefix+"cursor", "5").Val() != "1000000123" || s.redis.HExists(ctx, prefix+"cursor", "6").Val() {
		t.Fatal("stale lock owner overwrote cursor or newer lock")
	}
	last, err := s.RecentSync(ctx, cfg.cfg.Scope)
	if err != nil || last == nil || !last.StartedAt.Equal(clock.Add(-10*time.Minute)) {
		t.Fatal("stale result overwrote last")
	}
}
func TestConnectionFollowScheduleShutdownRedis(t *testing.T) {
	s, cfg, _ := syncFixture(t)
	started, done := make(chan struct{}), make(chan struct{})
	s.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
		close(started)
		<-ctx.Done()
		close(done)
		return 0, ctx.Err()
	}
	s.Start()
	defer s.Shutdown(t.Context())
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("no first tick")
	}
	if err := s.tick(t.Context()); err != nil {
		t.Fatal("second scheduler")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("shutdown returned with a running job")
	}
	if s.redis.Exists(ctx, syncPrefix(cfg.cfg.Scope)+"last", syncPrefix(cfg.cfg.Scope)+"lock").Val() != 0 {
		t.Fatal("canceled job published or left lock")
	}
}

func TestConnectionFollowConcurrentRoundAndTemporaryFailureRedis(t *testing.T) {
	s, cfg, clock := syncFixture(t)
	prefix := syncPrefix(cfg.cfg.Scope)
	ctx := t.Context()
	used := clock.Add(-time.Minute)
	retry := errors.New("temporary login failure")
	s.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
		p.record("10", "", true, used)
		p.record("20", "账单读取暂时失败", false, used)
		return 1, retry
	}
	if err := s.tick(ctx); !errors.Is(err, retry) {
		t.Fatal("transient error dropped")
	}
	*clock = clock.Add(30 * time.Minute)
	s.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
		if p.pending("10", used) || !p.pending("20", used) {
			t.Error("wrong account selected after retry")
		}
		p.record("20", "", true, used)
		return 0, nil
	}
	if err := s.tick(ctx); err != nil {
		t.Fatal(err)
	}
	if s.redis.HLen(ctx, prefix+"cursor").Val() != 2 {
		t.Fatal("partial cursors lost")
	}
	*clock = clock.Add(30 * time.Minute)
	s.run = func(ctx context.Context, u, w string, p followProgress) (int, error) {
		p.record("30", "", true, used)
		cfg.cfg.Enabled = false
		return 1, nil
	}
	if err := s.tick(ctx); err != nil {
		t.Fatal(err)
	}
	if s.redis.HExists(ctx, prefix+"cursor", "30").Val() {
		t.Fatal("disabled mid-round still published")
	}
}
