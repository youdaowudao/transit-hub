package upstream

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ReadSub2APIAdminAccountExistenceContext validates only the success envelope
// and account identity. A 404 remains a request error, never deletion evidence.
func (s *PlatformService) ReadSub2APIAdminAccountExistenceContext(ctx context.Context, session Session, accountID string) (bool, error) {
	return s.readSub2APIAdminAccountExistence(ctx, session, accountID, nil)
}

// ReadSub2APIAdminAccountForCleanupContext also reports whether a direct 404
// carried the full-visibility proof. A 404 by itself is never enough.
func (s *PlatformService) ReadSub2APIAdminAccountForCleanupContext(ctx context.Context, session Session, accountID string) (found, visible bool, err error) {
	found, err = s.readSub2APIAdminAccountExistence(ctx, session, accountID, &visible)
	return found, visible, err
}

func (s *PlatformService) readSub2APIAdminAccountExistence(ctx context.Context, session Session, accountID string, visible *bool) (bool, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return false, newRequestError(ErrorAuth, PlatformSub2API)
	}
	if _, valid := strictSub2APIInventoryID(accountID); !valid {
		return false, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	options := adminAuthOptions(session)
	response, err := s.scopedAccountRequest(ctx, session.BaseURL+"/api/v1/admin/accounts/"+url.PathEscape(accountID), options, visible != nil)
	if err != nil {
		if visible != nil && response.StatusCode == http.StatusNotFound {
			*visible = accountVisibilityAll(response.Header)
		}
		return false, err
	}
	data, valid := strictImportSub2APIData(response.Payload)
	if !valid {
		return false, scopedAccountEnvelopeError(response, options, "账号详情没有返回有效的成功结果")
	}
	id, valid := strictSub2APIInventoryID(data["id"])
	if !valid || id != accountID {
		return false, scopedAccountEnvelopeError(response, options, "账号详情返回的ID与本次账号不一致")
	}
	return true, nil
}

func accountVisibilityAll(header http.Header) bool {
	values := header.Values("X-Sub2API-Account-Visibility")
	return len(values) == 1 && strings.TrimSpace(values[0]) == "all"
}

func (s *PlatformService) scopedAccountRequest(ctx context.Context, endpoint string, options requestOptions, proof bool) (jsonResponse, error) {
	options.NoRedirect = proof && options.AdminAPIKey != ""
	response, err := s.httpClient.requestJSONWithContext(ctx, endpoint, options)
	if options.NoRedirect && ctx.Err() != nil {
		return jsonResponse{}, ctx.Err()
	}
	if remote, ok := err.(*RequestError); options.NoRedirect && ok && remote.StatusCode >= 300 && remote.StatusCode < 400 {
		remote.UpstreamMessage = "主站账号接口返回跳转，本次未跟随。请检查主站地址和代理设置"
	}
	return response, err
}

func scopedAccountEnvelopeError(response jsonResponse, options requestOptions, reason string) error {
	err := newRequestErrorWithStatus(ErrorInvalidResponse, PlatformSub2API, response.StatusCode)
	if record, ok := response.Payload.(map[string]any); ok {
		if message, ok := record["message"].(string); ok && message != "" {
			reason += "：" + safeRequestMessage(message, options)
		}
	}
	err.UpstreamMessage = reason
	return err
}

// ListSub2APIAdminAccountIDsStrictContext is separate from the shared display
// inventory: deletion requires original IDs and every page's strict code=0.
func (s *PlatformService) ListSub2APIAdminAccountIDsStrictContext(ctx context.Context, session Session) (map[string]struct{}, error) {
	return s.listSub2APIAdminAccountIDsStrictContext(ctx, session, nil, nil)
}

// ListSub2APIAdminAccountsGroupObservationStrictContext reuses the strict
// existence check. Metadata ambiguity suppresses notification, not existence.
func (s *PlatformService) ListSub2APIAdminAccountsGroupObservationStrictContext(ctx context.Context, session Session) (map[string]struct{}, map[string]Sub2APIAccountGroupObservation, error) {
	return s.listScopedAccounts(ctx, session, true, nil)
}

// ListSub2APIAdminAccountsForCleanupContext checks every page in the original
// strict read, including when registration metadata is collected alongside it.
func (s *PlatformService) ListSub2APIAdminAccountsForCleanupContext(ctx context.Context, session Session, observeGroups bool) (map[string]struct{}, map[string]Sub2APIAccountGroupObservation, bool, error) {
	visible := true
	ids, groups, err := s.listScopedAccounts(ctx, session, observeGroups, &visible)
	return ids, groups, visible && err == nil, err
}

func (s *PlatformService) listScopedAccounts(ctx context.Context, session Session, observeGroups bool, visible *bool) (map[string]struct{}, map[string]Sub2APIAccountGroupObservation, error) {
	var observation *accountGroupInventoryObservation
	if observeGroups {
		observation = newAccountGroupInventoryObservation()
	}
	ids, err := s.listSub2APIAdminAccountIDsStrictContext(ctx, session, observation, visible)
	if err != nil || observation == nil || !observation.finished {
		return ids, nil, err
	}
	return ids, observation.accounts, nil
}

func (s *PlatformService) listSub2APIAdminAccountIDsStrictContext(ctx context.Context, session Session, observation *accountGroupInventoryObservation, visible *bool) (map[string]struct{}, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	const pageSize = 100
	const maxPages = 100
	options := adminAuthOptions(session)
	ids := make(map[string]struct{})
	expectedTotal := -1
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if observation != nil {
			options.projectJSON = func(data []byte) {
				observation.project(page, pageSize, maxPages, data)
			}
		}
		response, err := s.scopedAccountRequest(ctx, fmt.Sprintf("%s/api/v1/admin/accounts?page=%d&page_size=%d", session.BaseURL, page, pageSize), options, visible != nil)
		if err != nil {
			return nil, err
		}
		if visible != nil && !accountVisibilityAll(response.Header) {
			*visible = false
		}
		root, valid := response.Payload.(map[string]any)
		if !valid {
			return nil, scopedAccountEnvelopeError(response, options, "完整账号列表返回格式不正确")
		}
		code, valid := strictInventoryNonnegative(root["code"])
		if !valid || code != 0 {
			return nil, scopedAccountEnvelopeError(response, options, "完整账号列表未返回成功结果")
		}
		if value, exists := root["success"]; exists {
			success, valid := value.(bool)
			if !valid || !success {
				return nil, scopedAccountEnvelopeError(response, options, "完整账号列表未返回成功结果")
			}
		}
		items, valid := sub2APIAccountPageItems(response.Payload)
		total, hasTotal, validTotal := sub2APIAccountPaginationTotal(response.Payload)
		metadata, validMetadata := sub2APIInventoryMetadata(response.Payload, page, pageSize)
		if !valid || !hasTotal || !validTotal || !validMetadata || !metadata.hasTotal || metadata.total != total || total > pageSize*maxPages || len(items) > pageSize {
			return nil, scopedAccountEnvelopeError(response, options, "完整账号列表的分页资料不完整或超出可确认范围")
		}
		if expectedTotal < 0 {
			expectedTotal = total
		} else if expectedTotal != total {
			return nil, scopedAccountEnvelopeError(response, options, "完整账号列表读取期间总数发生变化")
		}
		for _, item := range items {
			record, valid := item.(map[string]any)
			if !valid {
				return nil, scopedAccountEnvelopeError(response, options, "完整账号列表包含无法确认的账号资料")
			}
			id, valid := strictSub2APIInventoryID(record["id"])
			if !valid {
				return nil, scopedAccountEnvelopeError(response, options, "完整账号列表包含格式不正确的账号ID")
			}
			if _, duplicate := ids[id]; duplicate {
				return nil, scopedAccountEnvelopeError(response, options, "完整账号列表包含重复账号，无法确认删除")
			}
			ids[id] = struct{}{}
		}
		if len(ids) > expectedTotal {
			return nil, scopedAccountEnvelopeError(response, options, "完整账号列表条数超过返回总数")
		}
		finished, validPage := sub2APIInventoryPageFinished(response.Payload, page, pageSize, len(items), len(ids))
		if !validPage {
			return nil, scopedAccountEnvelopeError(response, options, "完整账号列表的页码、条数或继续分页说明互相矛盾，无法确认删除")
		}
		if observation != nil {
			observation.confirm(items, finished)
		}
		if finished {
			return ids, nil
		}
	}
	return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
}
