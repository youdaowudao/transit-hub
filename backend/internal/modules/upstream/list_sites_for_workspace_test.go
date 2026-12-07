package upstream

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type failingListCache struct {
	*fakeSiteCache
	err error
}

func (c *failingListCache) ListByUser(ctx context.Context, userID string) ([]*Site, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.fakeSiteCache.ListByUser(ctx, userID)
}

func listSitesFixture(t *testing.T, cacheErr error) (*Service, *failingListCache) {
	t.Helper()
	cache := &failingListCache{fakeSiteCache: newFakeSiteCache(), err: cacheErr}
	service := NewService(failureFixPlatform(nil), &enabledTestRepository{}, nil, cache)
	service.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user-1": "workspace-a"}})
	t.Cleanup(service.Close)
	for _, site := range []*Site{
		{ID: "a1", UserID: "user-1", AdminAccountID: "workspace-a", Name: "A1", RechargeRate: 2},
		{ID: "a2", UserID: "user-1", AdminAccountID: "workspace-a", Name: "A2", RechargeRate: 1},
		{ID: "b1", UserID: "user-1", AdminAccountID: "workspace-b", Name: "B1", RechargeRate: 1},
	} {
		cache.add(site)
	}
	return service, cache
}

func responseIDs(responses []Response) []string {
	ids := make([]string, 0, len(responses))
	for _, response := range responses {
		ids = append(ids, response.ID)
	}
	return ids
}

// 首页和分组利润共用 ListSitesForWorkspace，它与 List 在同一工作区必须给出相同的站点。
func TestListSitesForWorkspaceMatchesListAndFiltersWorkspace(t *testing.T) {
	service, _ := listSitesFixture(t, nil)
	fromList := service.List(context.Background(), "user-1")
	fromWorkspace, err := service.ListSitesForWorkspace(context.Background(), "user-1", "workspace-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(fromWorkspace) != 2 || !reflect.DeepEqual(responseIDsSorted(fromList), responseIDsSorted(fromWorkspace)) {
		t.Fatalf("list=%v workspace=%v", responseIDs(fromList), responseIDs(fromWorkspace))
	}
	other, err := service.ListSitesForWorkspace(context.Background(), "user-1", "workspace-b")
	if err != nil || len(other) != 1 || other[0].ID != "b1" {
		t.Fatalf("显式指定工作区时只返回该工作区的站点：%v err=%v", responseIDs(other), err)
	}
}

func responseIDsSorted(responses []Response) []string {
	ids := responseIDs(responses)
	for i := range ids {
		for j := i + 1; j < len(ids); j++ {
			if ids[j] < ids[i] {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	return ids
}

// 站点列表读取失败：ListSitesForWorkspace 返回错误，List 保持旧行为（返回空）。
func TestListSitesForWorkspaceReportsCacheFailure(t *testing.T) {
	service, _ := listSitesFixture(t, errors.New("cache down"))
	responses, err := service.ListSitesForWorkspace(context.Background(), "user-1", "workspace-a")
	if err == nil || responses != nil {
		t.Fatalf("读取失败必须返回错误：%v %v", responses, err)
	}
	if got := service.List(context.Background(), "user-1"); got != nil {
		t.Fatalf("List 的旧行为是读取失败时返回空：%v", got)
	}
}

// 有同步重试记录的站点：两个入口都附带重试进度，结果一致。
func TestListSitesForWorkspaceKeepsSyncRetryProgress(t *testing.T) {
	service, _ := listSitesFixture(t, nil)
	scope := refreshWorkspaceKey{userID: "user-1", adminAccountID: "workspace-a"}
	service.syncRetries.Store("a1", &siteSyncRetry{scope: scope, SiteSyncRetry: SiteSyncRetry{Phase: syncRetryWaiting, Attempted: 2, ErrorDetail: "读取失败"}})
	fromList := service.List(context.Background(), "user-1")
	fromWorkspace, err := service.ListSitesForWorkspace(context.Background(), "user-1", "workspace-a")
	if err != nil {
		t.Fatal(err)
	}
	find := func(responses []Response) *SiteSyncRetry {
		for _, response := range responses {
			if response.ID == "a1" {
				return response.SyncRetry
			}
		}
		return nil
	}
	left, right := find(fromList), find(fromWorkspace)
	if left == nil || right == nil || !reflect.DeepEqual(left, right) || right.Attempted != 2 || right.Phase != syncRetryWaiting {
		t.Fatalf("list=%+v workspace=%+v", left, right)
	}
}
