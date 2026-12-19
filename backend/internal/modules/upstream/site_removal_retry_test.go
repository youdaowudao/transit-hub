package upstream

import (
	"context"
	"errors"
	"testing"
)

type removalRetryRepository struct {
	enabledTestRepository
	stored      *Site
	deleteCalls int
	failRead    bool
}

func (r *removalRetryRepository) DeleteSite(_ context.Context, _ string, _ string, _ ...SiteReferencesCleanup) error {
	r.deleteCalls++
	if r.deleteCalls == 1 {
		r.failRead = true
		return &siteCommitError{err: errors.New("fixture commit response lost")}
	}
	r.stored = nil
	return nil
}
func (r *removalRetryRepository) GetSiteForRemoval(_ context.Context, user, workspace, id string) (*Site, error) {
	if r.failRead {
		return nil, errors.New("fixture database unavailable")
	}
	if r.stored == nil || r.stored.UserID != user || r.stored.AdminAccountID != workspace || r.stored.ID != id {
		return nil, nil
	}
	return r.stored, nil
}

func TestSiteRemovalUnknownCommitRetriesFromStoredRecord(t *testing.T) {
	site := newTestSite("site", "user", "workspace", 1, nil)
	cache := newFakeSiteCache()
	cache.add(site)
	repo := &removalRetryRepository{stored: site}
	service := NewService(nil, repo, nil, cache)
	t.Cleanup(service.Close)
	service.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace", "other-user": "other-workspace"}})
	service.SetSiteReferenceChecker(&failureFixReferences{})
	result, err := service.Remove(t.Context(), "user", site.ID)
	var failure *SiteRemovalFailure
	if result.Success || !errors.As(err, &failure) || failure.Result != "数据库提交结果尚未确认" {
		t.Fatal("unknown commit reported incorrect result")
	}
	if cached, _ := cache.Get(t.Context(), site.ID); cached != nil {
		t.Fatal("unknown commit restored possibly deleted cache")
	}
	repo.failRead = false
	if result, err := service.Remove(t.Context(), "other-user", site.ID); err == nil || result.Success || repo.deleteCalls != 1 {
		t.Fatal("foreign caller reclaimed an uncertain site")
	}
	result, err = service.Remove(t.Context(), "user", site.ID)
	if err != nil || !result.Success || repo.deleteCalls != 2 || repo.stored != nil {
		t.Fatal("retry did not delete the durable site")
	}
}
