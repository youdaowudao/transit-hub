package my_sites

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

// connectionContext contains the two independently authenticated sides of a
// connection. Their platforms may differ and must never be inferred from one another.
type connectionContext struct {
	adminAccountID  string
	state           *State
	upstreamSite    *upstream.Site
	upstreamSession upstream.Session
	groupType       string
	groupName       string
	multiplierLabel string
}

func (c connectionContext) importCredentialSession() (upstream.Session, upstream.ImportCredentialOptions) {
	session := c.upstreamSession
	var options upstream.ImportCredentialOptions
	if session.Platform == upstream.PlatformNewAPI && c.upstreamSite != nil && strings.TrimSpace(c.upstreamSite.APIURL) != "" {
		session.BaseURL = c.upstreamSite.ImportBaseURL()
		// A saved empty query marker must not turn the appended Key path into a query.
		if base, ok := strings.CutSuffix(session.BaseURL, "?"); ok {
			session.BaseURL = strings.TrimRight(base, "/")
		}
		options.DisableRedirects = true
	}
	return session, options
}

func addToPricingMapping(value *bool) bool {
	return value == nil || *value
}

func normalizeOperationID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) > 128 {
		return "", requestError(ErrorRequest)
	}
	return value, nil
}

func (s *Service) prepareConnectionContext(ctx context.Context, userID, siteID, groupID, groupName, requestedType string, requireAdminResourceType bool) (connectionContext, error) {
	adminAccountID, err := s.currentAdminAccountID(ctx, userID)
	if err != nil {
		return connectionContext{}, err
	}
	state, err := s.authenticatedState(ctx, userID, adminAccountID)
	if err != nil {
		return connectionContext{}, err
	}
	return s.prepareConnectionContextWithState(ctx, userID, adminAccountID, state, siteID, groupID, groupName, requestedType, requireAdminResourceType)
}

func (s *Service) prepareConnectionContextWithState(ctx context.Context, userID, adminAccountID string, state *State, siteID, groupID, groupName, requestedType string, requireAdminResourceType bool) (connectionContext, error) {
	upstreamSite, err := s.upstreamLookup.GetSite(ctx, strings.TrimSpace(siteID))
	if err != nil || upstreamSite == nil || upstreamSite.Session == nil || upstreamSite.UserID != userID || upstreamSite.AdminAccountID != adminAccountID {
		return connectionContext{}, requestError(ErrorRequest)
	}

	groupType, multiplierLabel := resolveGroupInfo(upstreamSite.Metrics.Groups, strings.TrimSpace(groupID))
	if groupType == "" {
		groupType = strings.ToLower(strings.TrimSpace(requestedType))
	}
	resolvedName := strings.TrimSpace(groupName)
	if resolvedName == "" {
		resolvedName = strings.TrimSpace(groupID)
	}
	if resolvedName == "" {
		return connectionContext{}, requestError(ErrorRequest)
	}
	// A Sub2API admin account requires a concrete provider type even when the
	// upstream side is NewAPI and its group itself has no type metadata.
	if requireAdminResourceType && state.Session.Platform == upstream.PlatformSub2API && groupType == "" {
		return connectionContext{}, requestError(ErrorRequest)
	}

	return connectionContext{
		adminAccountID:  adminAccountID,
		state:           state,
		upstreamSite:    upstreamSite,
		upstreamSession: *upstreamSite.Session,
		groupType:       groupType,
		groupName:       resolvedName,
		multiplierLabel: multiplierLabel,
	}, nil
}

func (s *Service) idempotentConnection(ctx context.Context, userID, adminAccountID, operationID string) (*RealConnection, error) {
	if operationID == "" || s.connRepository == nil {
		return nil, nil
	}
	repo, ok := s.connRepository.(IdempotentRealConnectionRepository)
	if !ok {
		return nil, nil
	}
	return repo.GetRealConnectionByOperationID(ctx, userID, adminAccountID, operationID)
}

func (s *Service) rejectDuplicateTarget(ctx context.Context, userID, adminAccountID, siteID, groupID, groupName string, strict ...bool) error {
	if s.connRepository == nil {
		return nil
	}
	read := s.connRepository.ListRealConnections
	if repo, ok := s.connRepository.(*Repository); ok {
		read = repo.ListRealConnectionMetadata
	}
	connections, err := read(ctx, userID, adminAccountID)
	if err != nil {
		return err
	}
	for _, conn := range connections {
		if conn.UpstreamSiteID != siteID || (len(strict) == 0 || !strict[0]) && conn.Status != "" && conn.Status != ConnectionStatusActive {
			continue
		}
		if conn.UpstreamGroupID == groupID || (conn.UpstreamGroupID == "" && conn.UpstreamGroupName == groupName && (groupID == "" || len(strict) > 0 && strict[0])) {
			if len(strict) > 0 && strict[0] && conn.AdminAccountID != "" && (conn.AdminPlatform == "" || conn.AdminPlatform == string(upstream.PlatformSub2API)) && (conn.Status == "" || conn.Status == ConnectionStatusActive) {
				continue
			}
			if len(strict) > 0 && strict[0] && conn.Status != "" && conn.Status != ConnectionStatusActive {
				return importInvalid(ErrorConnectionExists, "这个分组仍有未解除的旧对接，本次未创建或修改资源；请先核对主站账号是否确已删除，或仅解除已确认不用的本地对接")
			}
			return requestError(ErrorConnectionExists)
		}
	}
	return nil
}

func (s *Service) resolveAdminGroups(ctx context.Context, state *State, requestedIDs []string) ([]string, []string, error) {
	if state == nil || len(requestedIDs) == 0 {
		return nil, nil, requestError(ErrorRequest)
	}
	groups, err := s.platformService.FetchAdminAllGroups(state.Session)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]upstream.AdminGroupInfo, len(groups))
	for _, group := range groups {
		byID[group.ID] = group
	}
	ids := make([]string, 0, len(requestedIDs))
	names := make([]string, 0, len(requestedIDs))
	seen := make(map[string]struct{}, len(requestedIDs))
	for _, requestedID := range requestedIDs {
		requestedID = strings.TrimSpace(requestedID)
		group, ok := byID[requestedID]
		if !ok {
			return nil, nil, requestError(ErrorRequest)
		}
		if _, exists := seen[group.ID]; exists {
			continue
		}
		seen[group.ID] = struct{}{}
		ids = append(ids, group.ID)
		names = append(names, group.Name)
	}
	if len(ids) == 0 {
		return nil, nil, requestError(ErrorRequest)
	}
	return ids, names, nil
}

func (s *Service) realConnectLegacy(ctx context.Context, userID string, req RealConnectRequest, workspace string, state *State) (RealConnectResponse, error) {
	if strings.TrimSpace(req.UpstreamSiteID) == "" || strings.TrimSpace(req.UpstreamGroupID) == "" || len(req.OwnGroupIDs) == 0 {
		return RealConnectResponse{}, requestError(ErrorRequest)
	}
	operationID, err := normalizeOperationID(req.OperationID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	req.UpstreamSiteID = strings.TrimSpace(req.UpstreamSiteID)
	req.UpstreamGroupID = strings.TrimSpace(req.UpstreamGroupID)
	release, err := s.tryBeginConnectionCreation(userID, workspace, req.UpstreamSiteID, req.UpstreamGroupID, operationID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	defer release()

	connectionCtx, err := s.prepareConnectionContextWithState(ctx, userID, workspace, state, req.UpstreamSiteID, req.UpstreamGroupID, req.UpstreamGroupName, req.GroupType, true)
	if err != nil {
		return RealConnectResponse{}, err
	}
	if existing, err := s.idempotentConnection(ctx, userID, connectionCtx.adminAccountID, operationID); err != nil {
		return RealConnectResponse{}, err
	} else if existing != nil {
		return RealConnectResponse{Connection: publicRealConnection(*existing)}, nil
	}
	if err := s.rejectDuplicateTarget(ctx, userID, connectionCtx.adminAccountID, req.UpstreamSiteID, req.UpstreamGroupID, connectionCtx.groupName); err != nil {
		return RealConnectResponse{}, err
	}
	ownGroupIDs, ownGroupNames, err := s.resolveAdminGroups(ctx, connectionCtx.state, req.OwnGroupIDs)
	if err != nil {
		return RealConnectResponse{}, err
	}

	connID, err := randomConnID()
	if err != nil {
		return RealConnectResponse{}, err
	}
	creationClock := s.now
	if creationClock == nil {
		creationClock = time.Now
	}
	creationDate := creationClock().In(businesstime.Location()).Format("0102")
	resourceName := fmt.Sprintf("%s%s-%s-%s", randomKeyPrefix(), creationDate, connectionCtx.upstreamSite.Name, connectionCtx.groupName)
	keyID, key, err := s.createUpstreamCredential(connectionCtx.upstreamSession, resourceName, req.UpstreamGroupID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	adminResourceID, adminResourceName, err := s.createAdminResource(connectionCtx, req.ChannelType, ownGroupIDs, key)
	if err != nil {
		var localErr requestError
		outcome := upstream.RemoteMutationOutcome(err)
		if connectionCtx.state.Session.Platform == upstream.PlatformSub2API && !errors.As(err, &localErr) && outcome != upstream.MutationNotSent && outcome != upstream.MutationConfirmedRejected {
			// Only an uncertain Sub2API create may have left a live account using this key.
			return RealConnectResponse{}, &ManagedResourcePendingError{MessageKey: "admin.mySites.errors.accountCreationPendingVerification", AdminResourceID: adminResourceID, UpstreamKeyID: keyID, Cause: err}
		}
		if rollbackErr := s.deleteUpstreamCredential(connectionCtx.upstreamSession, keyID); rollbackErr != nil {
			log.Printf("[real-connect] compensate upstream credential failed platform=%s id=%s", connectionCtx.upstreamSession.Platform, keyID)
		}
		return RealConnectResponse{}, err
	}

	conn := RealConnection{
		ID:                      connID,
		UserID:                  userID,
		WorkspaceAdminAccountID: connectionCtx.adminAccountID,
		UpstreamSiteID:          req.UpstreamSiteID,
		UpstreamGroupID:         req.UpstreamGroupID,
		UpstreamGroupName:       connectionCtx.groupName,
		UpstreamKeyID:           keyID,
		UpstreamKey:             key,
		AdminAccountID:          adminResourceID,
		AdminAccountName:        adminResourceName,
		OwnGroupIDs:             ownGroupIDs,
		OwnGroupNames:           ownGroupNames,
		GroupType:               connectionCtx.groupType,
		ProvisioningMode:        ProvisioningModeManaged,
		Status:                  ConnectionStatusActive,
		UpstreamPlatform:        string(connectionCtx.upstreamSession.Platform),
		AdminPlatform:           string(connectionCtx.state.Session.Platform),
		PricingMappingEnabled:   addToPricingMapping(req.AddToPricingMapping),
		OperationID:             operationID,
		CanDeleteRemote:         true,
		CreatedAt:               time.Now().Format(time.RFC3339),
	}
	if err := s.persistConnection(ctx, conn); err != nil {
		deleteErr := s.safeDeleteAdminResource(ctx, userID, connectionCtx.adminAccountID, connectionCtx.state.Session, adminResourceID, "compensate_delete")
		if deleteErr != nil {
			return RealConnectResponse{}, &ManagedResourcePendingError{MessageKey: "admin.mySites.errors.compensationPendingVerification", AdminResourceID: adminResourceID, UpstreamKeyID: keyID, Cause: errors.Join(err, deleteErr)}
		}
		if keyErr := s.deleteUpstreamCredential(connectionCtx.upstreamSession, keyID); keyErr != nil {
			return RealConnectResponse{}, &ManagedResourcePendingError{MessageKey: "admin.mySites.errors.upstreamKeyCleanupPendingVerification", AdminResourceID: adminResourceID, UpstreamKeyID: keyID, Cause: errors.Join(err, keyErr)}
		}
		return RealConnectResponse{}, err
	}
	return RealConnectResponse{Connection: publicRealConnection(conn)}, nil
}

func (s *Service) createUpstreamCredential(session upstream.Session, name, groupID string) (string, string, error) {
	switch session.Platform {
	case upstream.PlatformNewAPI:
		return s.platformService.CreateNewAPIToken(session, name, groupID)
	case upstream.PlatformSub2API:
		numericGroupID, err := strconv.Atoi(groupID)
		if err != nil {
			return "", "", requestError(ErrorRequest)
		}
		return s.platformService.CreateSub2APIKey(session, name, numericGroupID)
	default:
		return "", "", requestError(ErrorRequest)
	}
}

func (s *Service) deleteUpstreamCredential(session upstream.Session, keyID string) error {
	if strings.TrimSpace(keyID) == "" {
		return nil
	}
	if session.Platform == upstream.PlatformNewAPI {
		return s.platformService.DeleteNewAPIToken(session, keyID)
	}
	return s.platformService.DeleteSub2APIKey(session, keyID)
}

func (s *Service) createAdminResource(connectionCtx connectionContext, requestedChannelType int, ownGroupIDs []string, key string) (string, string, error) {
	if connectionCtx.state.Session.Platform == upstream.PlatformNewAPI {
		channelType := requestedChannelType
		if channelType <= 0 {
			channelType = groupTypeToNewAPIChannelType(connectionCtx.groupType)
		}
		name := fmt.Sprintf("%s-【%s】-%s", newAPIChannelTypeName(channelType), connectionCtx.upstreamSite.Name, connectionCtx.groupName)
		id, err := s.platformService.CreateNewAPIChannel(connectionCtx.state.Session, name, connectionCtx.upstreamSite.ImportBaseURL(), key, channelType, ownGroupIDs)
		return id, name, err
	}

	numericGroupIDs, err := stringsToInts(ownGroupIDs)
	if err != nil {
		return "", "", requestError(ErrorRequest)
	}
	rateLabel := connectionCtx.multiplierLabel
	if rateLabel == "" {
		rateLabel = connectionCtx.groupName
	}
	name := fmt.Sprintf("%s-【%s】-%s", groupTypePrefix(connectionCtx.groupType), connectionCtx.upstreamSite.Name, rateLabel)
	payload := buildLegacyAccountPayload(connectionCtx.groupType, connectionCtx.upstreamSite.ImportBaseURL(), key, numericGroupIDs, name)
	id, err := s.platformService.CreateSub2APIAdminAccount(connectionCtx.state.Session, payload)
	return id, name, err
}

func (s *Service) safeDeleteAdminResource(ctx context.Context, userID, workspace string, session upstream.Session, resourceID, source string) error {
	if session.Platform == upstream.PlatformSub2API {
		if s.safeAdminDeletion == nil {
			return requestError("admin.mySites.errors.safeDeletionUnavailable")
		}
		return s.safeAdminDeletion.DeleteManagedSub2APIAccount(ctx, userID, workspace, session, resourceID, source)
	}
	return s.deleteAdminResource(session, resourceID)
}

func (s *Service) deleteAdminResource(session upstream.Session, resourceID string) error {
	if strings.TrimSpace(resourceID) == "" {
		return nil
	}
	if session.Platform == upstream.PlatformNewAPI {
		return s.platformService.DeleteNewAPIChannel(session, resourceID)
	}
	return s.platformService.DeleteSub2APIAdminAccount(session, resourceID)
}

func (s *Service) persistConnection(ctx context.Context, conn RealConnection) error {
	if s.connRepository == nil {
		return requestError(ErrorRequest)
	}
	if repository, ok := s.connRepository.(AtomicRealConnectionRepository); ok {
		return repository.SaveRealConnectionWithPricingMapping(ctx, conn)
	}
	if err := s.connRepository.SaveRealConnection(ctx, conn); err != nil {
		return err
	}
	// Older/in-memory repositories do not expose a transaction boundary. Keep
	// their existing behavior for tests and rolling deployments.
	if conn.PricingMappingEnabled {
		s.addUpstreamMapping(ctx, conn.UserID, conn.WorkspaceAdminAccountID, conn.OwnGroupIDs, conn.UpstreamSiteID, conn.UpstreamGroupName)
	}
	return nil
}

func (s *Service) listOwnedUpstreamKeys(ctx context.Context, userID, adminAccountID, siteID string) (*upstream.Site, []upstream.Sub2APIKeyItem, error) {
	upstreamSite, err := s.upstreamLookup.GetSite(ctx, strings.TrimSpace(siteID))
	if err != nil || upstreamSite == nil || upstreamSite.Session == nil || upstreamSite.UserID != userID || upstreamSite.AdminAccountID != adminAccountID {
		return nil, nil, requestError(ErrorRequest)
	}
	var keys []upstream.Sub2APIKeyItem
	if upstreamSite.Session.Platform == upstream.PlatformNewAPI {
		keys, err = s.platformService.ListNewAPITokens(*upstreamSite.Session)
	} else {
		keys, err = s.platformService.ListSub2APIKeys(*upstreamSite.Session)
	}
	return upstreamSite, keys, err
}

func credentialMatchesGroup(item upstream.Sub2APIKeyItem, groupID, groupName string) bool {
	groupID = strings.TrimSpace(groupID)
	groupName = strings.TrimSpace(groupName)
	return (item.GroupID != "" && (item.GroupID == groupID || item.GroupID == groupName)) ||
		(item.GroupName != "" && (item.GroupName == groupName || item.GroupName == groupID))
}

// ListUpstreamCredentials returns only credentials that belong to the selected
// upstream group and strips the full secret before crossing the HTTP boundary.
func (s *Service) ListUpstreamCredentials(ctx context.Context, userID, siteID, groupID, groupName string) ([]UpstreamCredentialOption, error) {
	adminAccountID, err := s.currentAdminAccountID(ctx, userID)
	if err != nil {
		return nil, err
	}
	var keys []upstream.Sub2APIKeyItem
	mainSession, available, err := s.StoredSession(ctx, userID, adminAccountID)
	if err != nil {
		return nil, err
	}
	if available && mainSession.Platform == upstream.PlatformSub2API {
		site, readErr := s.upstreamLookup.GetSite(ctx, strings.TrimSpace(siteID))
		if readErr != nil || site == nil || site.Session == nil || site.UserID != userID || site.AdminAccountID != adminAccountID {
			return nil, requestError(ErrorRequest)
		}
		actualGroup, readErr := resolveImportSourceGroup(site, strings.TrimSpace(groupID))
		if readErr != nil {
			return nil, importValidationFailure(readErr)
		}
		groupName = actualGroup.Name
		c := connectionContext{upstreamSite: site, upstreamSession: *site.Session}
		session, options := c.importCredentialSession()
		if err := validateImportAPIAddress(c, session, options); err != nil {
			return nil, importValidationFailure(err)
		}
		keys, err = s.platformService.ListImportUpstreamCredentialsContext(ctx, session, options)
		if err != nil {
			return nil, reusableSelectionFailure(err, "upstream", "读取上游 Key 列表时失败", "请核对上游登录及 Key 列表查询权限，然后刷新重新选择。", http.StatusInternalServerError)
		}
	} else {
		_, keys, err = s.listOwnedUpstreamKeys(ctx, userID, adminAccountID, siteID)
	}
	if err != nil {
		return nil, err
	}
	result := make([]UpstreamCredentialOption, 0, len(keys))
	for _, key := range keys {
		if available && mainSession.Platform == upstream.PlatformSub2API {
			if key.GroupID != strings.TrimSpace(groupID) {
				continue
			}
		} else if !credentialMatchesGroup(key, groupID, groupName) {
			continue
		}
		result = append(result, UpstreamCredentialOption{
			ID: key.ID, Name: key.Name, GroupID: key.GroupID, GroupName: key.GroupName,
			Status: key.Status, KeyPreview: safeCredentialPreview(key.Key),
		})
	}
	return result, nil
}

func safeCredentialPreview(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if len(value) <= 8 {
		return "****"
	}
	if len(value) <= 14 {
		return "****" + value[len(value)-4:]
	}
	return value[:6] + "..." + value[len(value)-4:]
}

// ListAdminResources lists existing accounts/channels in one current-admin
// group. Selection is revalidated by RealBind; this endpoint is presentation only.
func (s *Service) ListAdminResources(ctx context.Context, userID, adminGroupID string) ([]AdminResourceOption, error) {
	adminAccountID, err := s.currentAdminAccountID(ctx, userID)
	if err != nil {
		return nil, err
	}
	state, err := s.authenticatedState(ctx, userID, adminAccountID)
	if err != nil {
		return nil, err
	}
	group, err := s.findAdminGroup(ctx, state, adminGroupID)
	if err != nil {
		if state.Session.Platform == upstream.PlatformSub2API {
			return nil, reusableSelectionFailure(err, "main", "读取主站已有账号及分组时失败", "请检查主站接口权限、登录资料或对应分组。", http.StatusInternalServerError)
		}
		return nil, err
	}
	resources, err := s.platformService.ListAdminGroupAccounts(state.Session, group)
	if err != nil {
		if state.Session.Platform == upstream.PlatformSub2API {
			return nil, reusableSelectionFailure(err, "main", "读取主站已有账号及分组时失败", "请检查主站接口权限、登录资料或对应分组。", http.StatusInternalServerError)
		}
		return nil, err
	}
	result := make([]AdminResourceOption, 0, len(resources))
	for _, resource := range resources {
		groupIDs := resource.GroupIDs
		if len(groupIDs) == 0 {
			groupIDs = []string{group.ID}
		}
		result = append(result, AdminResourceOption{
			ID: resource.ID, Name: resource.Name, Type: resource.Type,
			Status: resource.Status, Platform: resource.Platform, GroupIDs: groupIDs,
		})
	}
	return result, nil
}

func (s *Service) findAdminGroup(ctx context.Context, state *State, groupID string) (upstream.AdminGroupInfo, error) {
	groups, err := s.platformService.FetchAdminAllGroups(state.Session)
	if err != nil {
		return upstream.AdminGroupInfo{}, err
	}
	groupID = strings.TrimSpace(groupID)
	for _, group := range groups {
		if group.ID == groupID || group.Name == groupID {
			return group, nil
		}
	}
	return upstream.AdminGroupInfo{}, requestError(ErrorRequest)
}

func (s *Service) resolveExistingAdminResource(ctx context.Context, state *State, groupID, resourceID string) (upstream.AdminGroupAccountInfo, []string, []string, error) {
	group, err := s.findAdminGroup(ctx, state, groupID)
	if err != nil {
		return upstream.AdminGroupAccountInfo{}, nil, nil, err
	}
	resources, err := s.platformService.ListAdminGroupAccounts(state.Session, group)
	if err != nil {
		return upstream.AdminGroupAccountInfo{}, nil, nil, err
	}
	var selected *upstream.AdminGroupAccountInfo
	for i := range resources {
		if resources[i].ID == strings.TrimSpace(resourceID) {
			selected = &resources[i]
			break
		}
	}
	if selected == nil {
		return upstream.AdminGroupAccountInfo{}, nil, nil, requestError(ErrorRequest)
	}
	groupIDs := selected.GroupIDs
	if len(groupIDs) == 0 {
		groupIDs = []string{group.ID}
	}
	returnResource := *selected
	ids, names, err := s.resolveAdminGroups(ctx, state, groupIDs)
	if err != nil {
		return upstream.AdminGroupAccountInfo{}, nil, nil, err
	}
	return returnResource, ids, names, nil
}

func (s *Service) resolveExistingCredential(site *upstream.Site, keys []upstream.Sub2APIKeyItem, keyID, groupID, groupName string, allowLegacy bool, legacyKey string) (string, error) {
	for _, item := range keys {
		if item.ID != strings.TrimSpace(keyID) {
			continue
		}
		if !allowLegacy && !credentialMatchesGroup(item, groupID, groupName) {
			return "", requestError(ErrorRequest)
		}
		if site.Session.Platform == upstream.PlatformNewAPI {
			return s.platformService.FetchNewAPITokenKey(*site.Session, item.ID)
		}
		if strings.TrimSpace(item.Key) == "" {
			return "", requestError(ErrorRequest)
		}
		return item.Key, nil
	}
	// Old clients historically sent the Sub2API key value themselves. Preserve
	// that fallback only for legacy requests without an admin resource selection.
	if allowLegacy && site.Session.Platform == upstream.PlatformSub2API && strings.TrimSpace(legacyKey) != "" {
		return strings.TrimSpace(legacyKey), nil
	}
	return "", requestError(ErrorRequest)
}

func (s *Service) realBindExisting(ctx context.Context, userID string, req RealBindRequest) (RealConnectResponse, error) {
	if strings.TrimSpace(req.UpstreamSiteID) == "" || strings.TrimSpace(req.UpstreamGroupID) == "" || strings.TrimSpace(req.UpstreamKeyID) == "" {
		return RealConnectResponse{}, requestError(ErrorRequest)
	}
	legacyRequest := strings.TrimSpace(req.AdminGroupID) == "" && strings.TrimSpace(req.AdminResourceID) == ""
	var selectedWorkspace string
	if !legacyRequest {
		if strings.TrimSpace(req.AdminGroupID) == "" || strings.TrimSpace(req.AdminResourceID) == "" {
			return RealConnectResponse{}, requestError(ErrorRequest)
		}
		workspace, err := s.currentAdminAccountID(ctx, userID)
		if err != nil {
			return RealConnectResponse{}, err
		}
		selectedWorkspace = workspace
		session, available, err := s.StoredSession(ctx, userID, workspace)
		if err != nil {
			return RealConnectResponse{}, err
		}
		if !available {
			return RealConnectResponse{}, requestError(ErrorAuthRequired)
		}
		if session.Platform == upstream.PlatformSub2API {
			return s.realConnectManagedForWorkspace(ctx, userID, workspace, RealConnectRequest{UpstreamSiteID: req.UpstreamSiteID, UpstreamGroupID: req.UpstreamGroupID, UpstreamGroupName: req.UpstreamGroupName, UpstreamKeyID: req.UpstreamKeyID, AdminGroupID: req.AdminGroupID, AdminResourceID: req.AdminResourceID, GroupType: req.GroupType, AddToPricingMapping: req.AddToPricingMapping, OperationID: req.OperationID})
		}
	}
	operationID, err := normalizeOperationID(req.OperationID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	var connectionCtx connectionContext
	if selectedWorkspace != "" {
		state, stateErr := s.authenticatedState(ctx, userID, selectedWorkspace)
		if stateErr != nil {
			return RealConnectResponse{}, stateErr
		}
		// Never let a changed login fall through the weaker legacy binding path.
		if state.Session.Platform == upstream.PlatformSub2API {
			return RealConnectResponse{}, importValidationFailure(importInvalid(ErrorRequest, "主站登录平台已变化，本次未绑定资源，请重新打开导入窗口"))
		}
		connectionCtx, err = s.prepareConnectionContextWithState(ctx, userID, selectedWorkspace, state, req.UpstreamSiteID, req.UpstreamGroupID, req.UpstreamGroupName, req.GroupType, false)
	} else {
		connectionCtx, err = s.prepareConnectionContext(ctx, userID, req.UpstreamSiteID, req.UpstreamGroupID, req.UpstreamGroupName, req.GroupType, false)
	}
	if err != nil {
		return RealConnectResponse{}, err
	}
	req.UpstreamSiteID = strings.TrimSpace(req.UpstreamSiteID)
	req.UpstreamGroupID = strings.TrimSpace(req.UpstreamGroupID)
	release, err := s.tryBeginConnectionCreation(userID, connectionCtx.adminAccountID, req.UpstreamSiteID, req.UpstreamGroupID, operationID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	defer release()
	if existing, err := s.idempotentConnection(ctx, userID, connectionCtx.adminAccountID, operationID); err != nil {
		return RealConnectResponse{}, err
	} else if existing != nil {
		return RealConnectResponse{Connection: publicRealConnection(*existing)}, nil
	}
	if err := s.rejectDuplicateTarget(ctx, userID, connectionCtx.adminAccountID, req.UpstreamSiteID, req.UpstreamGroupID, connectionCtx.groupName, connectionCtx.state.Session.Platform == upstream.PlatformSub2API); err != nil {
		return RealConnectResponse{}, err
	}

	if !legacyRequest && (strings.TrimSpace(req.AdminGroupID) == "" || strings.TrimSpace(req.AdminResourceID) == "") {
		return RealConnectResponse{}, requestError(ErrorRequest)
	}
	_, keys, err := s.listOwnedUpstreamKeys(ctx, userID, connectionCtx.adminAccountID, req.UpstreamSiteID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	key, err := s.resolveExistingCredential(connectionCtx.upstreamSite, keys, req.UpstreamKeyID, req.UpstreamGroupID, connectionCtx.groupName, legacyRequest, req.UpstreamKey)
	if err != nil {
		return RealConnectResponse{}, err
	}

	releaseKey, err := s.tryBeginConnectionKeyUse(userID, key)
	if err != nil {
		return RealConnectResponse{}, err
	}
	defer releaseKey()
	_, keys, err = s.listOwnedUpstreamKeys(ctx, userID, connectionCtx.adminAccountID, req.UpstreamSiteID)
	if err != nil {
		return RealConnectResponse{}, err
	}
	liveKey, err := s.resolveExistingCredential(connectionCtx.upstreamSite, keys, req.UpstreamKeyID, req.UpstreamGroupID, connectionCtx.groupName, legacyRequest, req.UpstreamKey)
	if err != nil {
		return RealConnectResponse{}, err
	}
	if liveKey != key {
		return RealConnectResponse{}, requestError(ErrorRequest)
	}

	mode := ProvisioningModeExisting
	adminResourceID := strings.TrimSpace(req.AdminResourceID)
	adminResourceName := ""
	var ownGroupIDs, ownGroupNames []string
	if legacyRequest {
		if len(req.OwnGroupIDs) == 0 {
			return RealConnectResponse{}, requestError(ErrorRequest)
		}
		mode = ProvisioningModeLegacy
		ownGroupIDs, ownGroupNames, err = s.resolveAdminGroups(ctx, connectionCtx.state, req.OwnGroupIDs)
	} else {
		resource, resolvedIDs, resolvedNames, resolveErr := s.resolveExistingAdminResource(ctx, connectionCtx.state, req.AdminGroupID, req.AdminResourceID)
		if resolveErr != nil {
			return RealConnectResponse{}, resolveErr
		}
		adminResourceName = resource.Name
		ownGroupIDs, ownGroupNames = resolvedIDs, resolvedNames
	}
	if err != nil {
		return RealConnectResponse{}, err
	}

	connID, err := randomConnID()
	if err != nil {
		return RealConnectResponse{}, err
	}
	conn := RealConnection{
		ID: connID, UserID: userID, WorkspaceAdminAccountID: connectionCtx.adminAccountID,
		UpstreamSiteID: req.UpstreamSiteID, UpstreamGroupID: req.UpstreamGroupID,
		UpstreamGroupName: connectionCtx.groupName, UpstreamKeyID: strings.TrimSpace(req.UpstreamKeyID),
		UpstreamKey: key, AdminAccountID: adminResourceID, AdminAccountName: adminResourceName,
		OwnGroupIDs: ownGroupIDs, OwnGroupNames: ownGroupNames, GroupType: connectionCtx.groupType,
		ProvisioningMode: mode, Status: ConnectionStatusActive,
		UpstreamPlatform: string(connectionCtx.upstreamSession.Platform), AdminPlatform: string(connectionCtx.state.Session.Platform),
		PricingMappingEnabled: addToPricingMapping(req.AddToPricingMapping), OperationID: operationID,
		CanDeleteRemote: false, CreatedAt: time.Now().Format(time.RFC3339),
	}
	if err := s.persistConnection(ctx, conn); err != nil {
		return RealConnectResponse{}, err
	}
	return RealConnectResponse{Connection: publicRealConnection(conn)}, nil
}

func (s *Service) realDisconnectConnection(ctx context.Context, userID string, req RealDisconnectRequest) error {
	if req.ExpectedConnection != nil {
		return s.disconnectExpectedConnection(ctx, userID, req)
	}
	if strings.TrimSpace(req.ConnectionID) == "" || (req.Mode != "unlink" && req.Mode != "full") || s.connRepository == nil {
		return requestError(ErrorRequest)
	}
	adminAccountID, err := s.currentAdminAccountID(ctx, userID)
	if err != nil {
		return err
	}
	conn, err := s.connRepository.GetRealConnection(ctx, req.ConnectionID, userID, adminAccountID)
	if err != nil {
		return err
	}
	if conn == nil {
		return requestError(ErrorRequest)
	}
	releaseTarget, err := s.tryBeginConnectionCreation(userID, adminAccountID, conn.UpstreamSiteID, conn.UpstreamGroupID, "")
	if err != nil {
		return err
	}
	defer releaseTarget()
	if req.Mode == "full" {
		if conn.UpstreamKey != "" {
			releaseKey, err := s.tryBeginConnectionKeyUse(userID, conn.UpstreamKey)
			if err != nil {
				return err
			}
			defer releaseKey()
		}
		if conn.AdminAccountID != "" {
			releaseAdmin, err := s.tryBeginConnectionAdminUse(userID, adminAccountID, conn.AdminAccountID)
			if err != nil {
				return err
			}
			defer releaseAdmin()
		}
	}
	latest, err := s.connRepository.GetRealConnection(ctx, req.ConnectionID, userID, adminAccountID)
	if err != nil {
		return err
	}
	current, currentErr := s.currentAdminAccountID(ctx, userID)
	if currentErr != nil || current != adminAccountID || latest == nil || !sameCheckedConnection(*latest, *conn) || latest.UpstreamKey != conn.UpstreamKey {
		return checkedConnectionChanged()
	}
	conn = latest
	if req.Mode == "full" {
		if conn.Status == ConnectionStatusMissing {
			return requestError(ErrorManagedDeleteOnly)
		}
		legacyManaged := conn.ProvisioningMode == ProvisioningModeLegacy && strings.TrimSpace(conn.AdminAccountID) != ""
		if conn.ProvisioningMode != ProvisioningModeManaged && !legacyManaged {
			return requestError(ErrorManagedDeleteOnly)
		}
		state, err := s.authenticatedState(ctx, userID, adminAccountID)
		if err != nil {
			return err
		}
		upstreamSite, err := s.upstreamLookup.GetSite(ctx, conn.UpstreamSiteID)
		if err != nil || upstreamSite == nil || upstreamSite.Session == nil || upstreamSite.UserID != userID || upstreamSite.AdminAccountID != adminAccountID {
			return requestError(ErrorRequest)
		}
		if checker, ok := s.connRepository.(interface {
			ReadSharedCleanupKey(context.Context, RealConnection, *upstream.Site) (bool, error)
		}); ok {
			shared, readErr := checker.ReadSharedCleanupKey(ctx, *conn, upstreamSite)
			if readErr != nil || shared {
				return &scopedRequestError{Status: 409, Message: "无法确认这把 Key 仅供所选账号使用", Detail: "其他对接可能还在使用这把 Key，本次保留账号、Key 和本地对接。", Next: "请重新读取对接并选择仅解除本地对接。"}
			}
		}
		adminSession := state.Session
		if conn.AdminPlatform != "" && conn.AdminPlatform != string(adminSession.Platform) {
			return requestError(ErrorRequest)
		}
		upstreamSession := *upstreamSite.Session
		if conn.UpstreamPlatform != "" && conn.UpstreamPlatform != string(upstreamSession.Platform) {
			return requestError(ErrorRequest)
		}
		if err := s.safeDeleteAdminResource(ctx, userID, adminAccountID, adminSession, conn.AdminAccountID, "manual_delete"); err != nil {
			return &ManagedResourcePendingError{AdminResourceID: conn.AdminAccountID, UpstreamKeyID: conn.UpstreamKeyID, Cause: err}
		}
		if err := s.deleteUpstreamCredential(upstreamSession, conn.UpstreamKeyID); err != nil {
			return err
		}
	}

	removePricing := conn.PricingMappingEnabled
	if req.RemovePricingMapping != nil {
		removePricing = *req.RemovePricingMapping
	}
	if req.Mode == "unlink" {
		required, err := s.requiresDisconnectRuntimeCleanup(ctx, *conn)
		if err != nil {
			return err
		}
		if required {
			if s.runtimeCleaner == nil {
				return requestError(ErrorRequest)
			}
			if err := s.runtimeCleaner.CleanupRealConnectionRuntime(ctx, userID, adminAccountID, conn.ID); err != nil {
				return err
			}
		}
	}
	if r, ok := s.connRepository.(*Repository); ok {
		return r.deleteRealConnectionWithPricingMapping(ctx, *conn, removePricing, req.Mode == "unlink")
	}
	if repository, ok := s.connRepository.(ScopedRealDisconnectRepository); ok {
		return repository.DeleteRealConnectionWithPricingMapping(ctx, *conn, removePricing)
	}
	if removePricing {
		return s.removeUpstreamMappingAndDeleteConnection(ctx, userID, adminAccountID, req.ConnectionID, conn.UpstreamSiteID, conn.UpstreamGroupName)
	}
	return s.connRepository.DeleteRealConnection(ctx, req.ConnectionID, userID, adminAccountID)
}

func publicRealConnection(conn RealConnection) RealConnection {
	conn.UpstreamKey = ""
	conn.OperationID = ""
	conn.CanDeleteRemote = conn.ProvisioningMode == ProvisioningModeManaged ||
		(conn.ProvisioningMode == ProvisioningModeLegacy && conn.AdminAccountID != "")
	if conn.Status == ConnectionStatusMissing {
		conn.CanDeleteRemote = false
	}
	return conn
}
