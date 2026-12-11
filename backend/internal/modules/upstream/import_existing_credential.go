package upstream

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// CompleteImportCredential is deliberately conservative about masked values.
// Raw credentials never leave the backend and must not enter error messages.
func CompleteImportCredential(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" || v != value || strings.ContainsAny(v, "*•…") || strings.Contains(v, "...") {
		return false
	}
	switch strings.ToLower(v) {
	case "[redacted]", "<redacted>", "redacted", "[masked]", "<masked>", "masked", "[已遮盖]", "[脱敏]", "已脱敏", "已遮盖":
		return false
	}
	return true
}

// ListImportUpstreamCredentialsContext reuses the existing directory readers,
// using the same effective import session and redirect constraints as submission.
func (s *PlatformService) ListImportUpstreamCredentialsContext(ctx context.Context, session Session, options ImportCredentialOptions) ([]Sub2APIKeyItem, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch session.Platform {
	case PlatformSub2API:
		return s.listSub2APIKeysContext(ctx, session, nil, options)
	case PlatformNewAPI:
		return s.listNewAPITokensContext(ctx, session, nil, options)
	default:
		return nil, localMutationError(ErrorAuth)
	}
}

// ReadImportSub2APIKeyContext reads the positive Key identity and actual group
// directly, rather than trusting a list cache or treating a missing item as proof.
func (s *PlatformService) ReadImportSub2APIKeyContext(ctx context.Context, session Session, id string, importOptions ...ImportCredentialOptions) (Sub2APIKeyItem, error) {
	if _, valid := strictSub2APIInventoryID(id); !valid || session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return Sub2APIKeyItem{}, localMutationError(ErrorAuth)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	opts := sub2APIUserAuthOptions(session)
	opts.NoRedirect = len(importOptions) > 0 && importOptions[0].DisableRedirects
	opts.ImportDiagnostics = true
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/keys/"+id, opts)
	if err != nil {
		return Sub2APIKeyItem{}, err
	}
	data, ok := strictImportSub2APIData(response.Payload)
	actualID, valid := strictSub2APIInventoryID(data["id"])
	key, keyOK := data["key"].(string)
	if !ok || !valid || actualID != id || !keyOK || !CompleteImportCredential(key) {
		return Sub2APIKeyItem{}, importResponseError(response, session.Platform, "上游 Key 详情未确认所选编号与完整内容，请到上游 Key 管理核对后重试", "")
	}
	item := sub2APIKeyItemFromRecord(data)
	item.ID, item.Key = actualID, key
	// Use the strict ID parser instead of the loose numeric conversion.
	item.GroupID = ""
	if groupID, gOK := strictSub2APIInventoryID(data["group_id"]); gOK {
		item.GroupID = groupID
	}
	return item, nil
}

// ReadImportUpstreamCredentialContext retrieves the full value of an exact ID.
// Absence, errors and masked responses are never positive identity evidence.
func (s *PlatformService) ReadImportUpstreamCredentialContext(ctx context.Context, session Session, id string, importOptions ...ImportCredentialOptions) (string, error) {
	if session.Platform == PlatformSub2API {
		item, err := s.ReadImportSub2APIKeyContext(ctx, session, id, importOptions...)
		return item.Key, err
	}
	if _, valid := strictSub2APIInventoryID(id); !valid || session.Platform != PlatformNewAPI || !session.IsAuthenticated() {
		return "", localMutationError(ErrorAuth)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	opts := newAPIAuthOptions(session)
	opts.Method = http.MethodPost
	opts.NoRedirect = len(importOptions) > 0 && importOptions[0].DisableRedirects
	opts.ImportDiagnostics = true
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/token/"+id+"/key", opts)
	if err != nil {
		return "", err
	}
	if !strictImportNewAPISuccess(response.Payload) {
		return "", importResponseError(response, session.Platform, "上游读取 Key 响应未确认成功，请核对上游 Key 管理", "")
	}
	root, _ := response.Payload.(map[string]any)
	data, ok := root["data"].(map[string]any)
	key, valid := data["key"].(string)
	if raw, present := data["id"]; present {
		actualID, exact := strictSub2APIInventoryID(raw)
		if !exact || actualID != id {
			return "", importResponseError(response, session.Platform, "上游读取 Key 返回的编号与所选编号不同，请核对 API 地址", "")
		}
	}
	if !ok || !valid || !CompleteImportCredential(key) {
		return "", importResponseError(response, session.Platform, "上游未返回完整 Key，请检查上游 Key 管理或 API 权限", "")
	}
	return key, nil
}
