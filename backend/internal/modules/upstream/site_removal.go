package upstream

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

type SiteRemovalIssue struct {
	Resource   string `json:"resource"`
	ResourceID string `json:"resourceId"`
	Reason     string `json:"reason"`
	Result     string `json:"result"`
	Next       string `json:"next"`
}

type SiteRemovalResult struct {
	Success         bool               `json:"success"`
	RemoteIssues    []SiteRemovalIssue `json:"remoteIssues"`
	DeletedAccounts int                `json:"deletedAccounts"`
	DeletedKeys     int                `json:"deletedKeys"`
}

type SiteRemovalFailure struct {
	Step   string `json:"step"`
	Reason string `json:"reason"`
	Result string `json:"result"`
	Next   string `json:"next"`
	status int
}

func (e *SiteRemovalFailure) Error() string { return e.Reason }

func removalFailure(step string, err error, result string) *SiteRemovalFailure {
	return &SiteRemovalFailure{Step: step, Reason: safeSnapshotCause(err), Result: result,
		Next: "请恢复 Hub 存储连接后在本窗口重试；若已退出，请重新核对本站保存记录。", status: http.StatusInternalServerError}
}

type removalSiteReader interface {
	GetSiteForRemoval(context.Context, string, string, string) (*Site, error)
}

func (s *Service) readSiteForRemoval(ctx context.Context, user, workspace, id string) (*Site, error) {
	if reader, ok := s.repository.(removalSiteReader); ok {
		readCtx, cancel := context.WithTimeout(ctx, persistenceTimeout)
		defer cancel()
		return reader.GetSiteForRemoval(readCtx, user, workspace, id)
	}
	return nil, nil
}

// Remove coordinates remote best-effort cleanup and a single durable local deletion.
func (s *Service) Remove(ctx context.Context, userID, id string) (SiteRemovalResult, error) {
	result := SiteRemovalResult{RemoteIssues: []SiteRemovalIssue{}}
	workspace, err := s.requireCurrentAdminAccountID(ctx, userID)
	if err != nil {
		return result, err
	}
	site, err := s.cache.Get(ctx, id)
	if err != nil {
		return result, removalFailure("读取本站缓存", err, "本地站点尚未删除")
	}
	if site == nil {
		site, err = s.readSiteForRemoval(ctx, userID, workspace, id)
		if err != nil {
			return result, removalFailure("读取本站保存记录", err, "本地删除结果尚未确认")
		}
	}
	if site == nil || site.UserID != userID || site.AdminAccountID != workspace {
		return result, newRequestError(ErrorNotFound, "")
	}

	s.mu.Lock()
	checker := s.references
	s.mu.Unlock()
	if checker == nil {
		return result, removalFailure("准备本地关联清理", errors.New("Hub 未配置站点关联清理能力"), "本地站点尚未删除")
	}
	release, err := checker.BeginSiteRemoval(userID, workspace, id)
	if err != nil {
		return result, &SiteRemovalFailure{Step: "准备删除", Reason: "该站点正在处理其他对接，请稍后重试", Result: "本地站点尚未删除", Next: "请等其他操作结束后在本窗口重试", status: http.StatusConflict}
	}
	defer release()

	// Re-read under site operation ownership and stop every late cache publisher.
	s.mu.Lock()
	latest, err := s.cache.Get(ctx, id)
	if err == nil && latest == nil {
		latest, err = s.readSiteForRemoval(ctx, userID, workspace, id)
	}
	if err != nil || latest == nil || latest.UserID != userID || latest.AdminAccountID != workspace {
		s.mu.Unlock()
		if err != nil {
			return result, removalFailure("重新读取本站资料", err, "本地删除结果尚未确认")
		}
		return result, newRequestError(ErrorNotFound, "")
	}
	original := cloneSite(latest)
	var originalSnapshot *KeyUsageSnapshot
	if store := s.keyUsageStore(); store != nil {
		originalSnapshot, err = store.GetKeyUsageSnapshot(ctx, id)
		if err != nil {
			s.mu.Unlock()
			return result, removalFailure("读取本站 Key 用量缓存", err, "本地站点尚未删除")
		}
	}
	s.deletedSites[id] = struct{}{}
	s.cancelSiteSyncRetryLocked(id)
	s.clearTimerLocked(id)
	s.cancelGroupCostWork(costWorkKey(&original))
	s.mu.Unlock()

	result = checker.PrepareSiteRemovalRemote(ctx, original)
	if result.RemoteIssues == nil {
		result.RemoteIssues = []SiteRemovalIssue{}
	}
	// A disconnected client must not interrupt the local transaction.
	localCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*persistenceTimeout)
	defer cancel()
	restore := func() {
		restoreCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), persistenceTimeout)
		defer stop()
		s.mu.Lock()
		delete(s.deletedSites, id)
		s.mu.Unlock()
		s.restoreSite(restoreCtx, id, &original)
		if originalSnapshot != nil {
			_, _ = s.keyUsageStore().SaveKeyUsageSnapshot(restoreCtx, id, *originalSnapshot)
		}
	}
	if err := s.cache.Delete(localCtx, id, userID); err != nil {
		restore()
		return result, removalFailure("删除本站缓存", err, "数据库中的原站点保留")
	}
	if store := s.keyUsageStore(); store != nil {
		if err := store.DeleteKeyUsageSnapshot(localCtx, id); err != nil {
			restore()
			return result, removalFailure("删除本站 Key 用量缓存", err, "数据库中的原站点保留")
		}
	}
	if store := s.groupCostStore(); store != nil {
		if err := store.DeleteGroupCostSamples(localCtx, id); err != nil {
			restore()
			return result, removalFailure("删除本站分组成本缓存", err, "数据库中的原站点保留")
		}
	}

	cleanup := func(ctx context.Context, tx pgx.Tx, user, aid, site string) error {
		if user != userID || aid != workspace || site != id {
			return newRequestError(ErrorNotFound, "")
		}
		return checker.RemoveSiteReferencesTx(ctx, tx, user, aid, site)
	}
	if s.repository != nil {
		err = s.repository.DeleteSite(localCtx, userID, id, cleanup)
	}
	if err != nil {
		var uncertain *siteCommitError
		if errors.As(err, &uncertain) {
			if _, ok := s.repository.(removalSiteReader); !ok {
				return result, removalFailure("核查数据库删除记录", err, "数据库提交结果尚未确认")
			}
			stored, readErr := s.readSiteForRemoval(context.WithoutCancel(ctx), userID, workspace, id)
			if readErr != nil {
				return result, removalFailure("核查数据库删除记录", err, "数据库提交结果尚未确认")
			}
			if stored == nil {
				result.Success = true
				return result, nil
			}
			original = *stored
		}
		restore()
		return result, removalFailure("保存本站及本地关联删除", err, "数据库中的原站点及本地关联保留")
	}
	result.Success = true
	return result, nil
}
