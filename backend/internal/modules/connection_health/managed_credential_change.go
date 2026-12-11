package connection_health

import (
	"context"
	"errors"
	"reflect"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

type managedCredentialChangePlatform interface {
	ReadSub2APIImportConfigurationContext(context.Context, upstream.Session, string) (upstream.Sub2APIImportConfiguration, error)
	ReadSub2APIImportAccountCredentialContext(context.Context, upstream.Session, upstream.Sub2APIImportConfiguration) (upstream.ProbeCredential, error)
	UpdateSub2APIAdminAccountCredentialContext(context.Context, upstream.Session, string, string, string, ...string) error
}

// ChangeManagedSub2APIAccountCredential uses the existing manual target and
// workspace mutation leases. An unknown write is never replayed or rolled back
// here. Only the two credential fields are sent to the main site.
func (s *Service) ChangeManagedSub2APIAccountCredential(ctx context.Context, user, workspace string, session upstream.Session, expected upstream.Sub2APIImportConfiguration, original, replacement upstream.ProbeCredential, guard func(context.Context) error) (my_sites.ManagedAccountCredentialChangeResult, error) {
	result := my_sites.ManagedAccountCredentialChangeResult{}
	platform, ok := s.platformGroups.(managedCredentialChangePlatform)
	if !ok || session.Platform != upstream.PlatformSub2API || expected.ID == "" || expected.Type != "apikey" || guard == nil {
		return result, &my_sites.ManagedCredentialChangeError{Detail: "主站凭据修改接口未接入"}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	leased, release, err := s.prepareManualAction(ctx, user, workspace, buildTargetID(string(upstream.PlatformSub2API), workspace, expected.ID))
	if err != nil {
		return result, &my_sites.ManagedCredentialChangeError{Detail: "当前账号或工作区正在执行其他主站操作，未发送凭据修改请求"}
	}
	defer release()
	before, err := platform.ReadSub2APIImportConfigurationContext(leased, session, expected.ID)
	if err != nil {
		return result, err
	}
	if before.ID != expected.ID || before.Type != "apikey" || before.Platform != expected.Platform || !sameGroupChangeIDs(groupChangeIDs(before.Groups), groupChangeIDs(expected.Groups)) {
		return result, &my_sites.ManagedCredentialChangeError{Detail: "主站账号平台、类型或分组已改变，未发送修改请求"}
	}
	beforeCred, err := platform.ReadSub2APIImportAccountCredentialContext(leased, session, before)
	if err != nil {
		return result, err
	}
	if beforeCred.BaseURL != original.BaseURL || beforeCred.Key != original.Key {
		return result, &my_sites.ManagedCredentialChangeError{Detail: "主站原凭据已改变，未发送修改请求"}
	}
	if err = ctx.Err(); err != nil {
		result.OriginalUnchanged = true
		return result, err
	}
	if err = guard(leased); err != nil {
		result.OriginalUnchanged = true
		return result, err
	}
	if err = ctx.Err(); err != nil {
		result.OriginalUnchanged = true
		return result, err
	}
	done, err := s.registerActionDispatch()
	if err != nil {
		result.OriginalUnchanged = true
		return result, err
	}
	defer done()
	writeErr := platform.UpdateSub2APIAdminAccountCredentialContext(leased, session, expected.ID, replacement.BaseURL, replacement.Key, original.Key)
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(leased), 10*time.Second)
	defer cancel()
	after, readErr := platform.ReadSub2APIImportConfigurationContext(readCtx, session, expected.ID)
	if readErr != nil {
		return result, errors.Join(writeErr, readErr)
	}
	afterCred, readErr := platform.ReadSub2APIImportAccountCredentialContext(readCtx, session, after)
	if readErr != nil {
		return result, errors.Join(writeErr, readErr)
	}
	if after.ID != before.ID || after.Type != before.Type || after.Platform != before.Platform {
		return result, &my_sites.ManagedCredentialChangeError{Detail: "主站读回的账号身份与原账号不一致"}
	}
	if writeErr != nil {
		outcome := upstream.RemoteMutationOutcome(writeErr)
		if (outcome == upstream.MutationNotSent || outcome == upstream.MutationConfirmedRejected) && afterCred.BaseURL == original.BaseURL && afterCred.Key == original.Key {
			result.OriginalUnchanged = true
		}
		return result, writeErr
	}
	// These are existing configured (not derived health/usage) fields. The
	// write request must not overwrite any of them.
	if afterCred.BaseURL != replacement.BaseURL || afterCred.Key != replacement.Key || before.Name != after.Name || before.Priority != after.Priority || before.Concurrency != after.Concurrency || before.Passthrough != after.Passthrough || before.PoolMode != after.PoolMode || before.UpstreamBillingProbeEnabled != after.UpstreamBillingProbeEnabled || before.UpstreamBillingRateSyncEnabled != after.UpstreamBillingRateSyncEnabled || !sameGroupChangeIDs(groupChangeIDs(before.Groups), groupChangeIDs(after.Groups)) || !reflect.DeepEqual(before.ModelMapping, after.ModelMapping) {
		return result, &my_sites.ManagedCredentialChangeError{Detail: "主站读回未确认新凭据或原账号设置保持不变"}
	}
	result.Configuration, result.Confirmed = after, true
	return result, nil
}
