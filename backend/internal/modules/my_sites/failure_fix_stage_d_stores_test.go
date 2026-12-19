package my_sites

import (
	"context"
	"errors"
	"testing"
	"transithub/backend/internal/modules/upstream"
)

type siteRemovalUnreadableConnections struct{ missingConnectionRepository }

func (r *siteRemovalUnreadableConnections) ListRealConnections(context.Context, string, string) ([]RealConnection, error) {
	return nil, errors.New("fixture read failure")
}

func TestSiteRemovalRemoteReadFailureIsReportedWithoutBlockingLocalPhase(t *testing.T) {
	for _, store := range []RealConnectionRepository{nil, &siteRemovalUnreadableConnections{}} {
		service := NewService(nil, nil, nil)
		service.connRepository = store
		result := service.PrepareSiteRemovalRemote(t.Context(), upstream.Site{ID: "fixture-site", UserID: "fixture-user", AdminAccountID: "fixture-workspace"})
		if len(result.RemoteIssues) != 1 || result.RemoteIssues[0].Result != "未执行远端清理" || result.DeletedAccounts != 0 || result.DeletedKeys != 0 {
			t.Fatal("unreadable remote references were reported as completed")
		}
	}
}
