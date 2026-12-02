package upstream

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// UpdateSub2APINewAPIGroupContext makes one conditional metadata-only write.
// Account identity, old group and URL are compared atomically by Sub2API.
// There is deliberately no fallback to the old enabled switch or generic extra.
func (s *PlatformService) UpdateSub2APINewAPIGroupContext(ctx context.Context, session Session, accountID, newGroup, expectedGroup, expectedBaseURL, expectedKeySHA256, keyForRedaction string) (bool, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return false, localMutationError(ErrorAuth)
	}
	_, idValid := strictSub2APIInventoryID(accountID)
	digest, digestErr := hex.DecodeString(expectedKeySHA256)
	if !idValid || !ValidNewAPIGroupValue(newGroup) || newGroup == "auto" ||
		!ValidNewAPIGroupValue(expectedGroup) || expectedGroup == "auto" || strings.TrimSpace(expectedBaseURL) == "" ||
		!validGroupObservationText(expectedBaseURL) || digestErr != nil || len(digest) != 32 ||
		expectedKeySHA256 != strings.ToLower(expectedKeySHA256) {
		return false, localMutationError(ErrorInvalidFields)
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	options := adminAuthOptions(session)
	options.Method = http.MethodPut
	options.standardAccountContract = true
	options.Body = map[string]any{
		"newapi_group_update": map[string]string{
			"group":                   newGroup,
			"expected_group":          expectedGroup,
			"expected_base_url":       expectedBaseURL,
			"expected_api_key_sha256": expectedKeySHA256,
		},
	}
	options.ImportDiagnostics = true
	// The associated Key is only an in-memory redaction input. It must be
	// masked before the HTTP layer truncates the remote diagnostic.
	options.errorRedactions = newAPIGroupUpdateRedactions(expectedBaseURL, expectedKeySHA256, keyForRedaction)
	// Retain only the receipt fields; ambiguous success never counts as applied.
	var receiptConfirmed, changed bool
	options.projectJSON = func(raw []byte) {
		payload, valid := strictGroupObservationJSON(raw)
		if !valid {
			return
		}
		data, valid := strictImportSub2APIData(payload)
		id, idValid := strictSub2APIInventoryID(data["account_id"])
		group, groupValid := data["upstream_newapi_group"].(string)
		value, changedValid := data["changed"].(bool)
		receiptConfirmed = valid && idValid && id == accountID && groupValid && group == newGroup && changedValid
		changed = value
	}
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/admin/accounts/"+accountID+"/upstream-billing-probe", options)
	if err != nil {
		err = classifySub2APIMutationError(err, "newapi-group")
		var remote *RequestError
		if errors.As(err, &remote) {
			detail := *remote
			detail.Platform = PlatformSub2API
			// Keep only an allowlisted code; unchecked response codes can echo
			// submitted comparison values and should never leave this client.
			if !safeRemoteReason(detail.UpstreamCode) {
				detail.UpstreamCode = ""
			}
			if detail.StatusCode == http.StatusConflict ||
				(detail.StatusCode == http.StatusBadRequest && detail.RemoteCode != nil && *detail.RemoteCode == http.StatusBadRequest &&
					(detail.RemoteMessage == "Invalid request" || detail.RemoteMessage == "Invalid account ID")) {
				detail.MutationOutcome = MutationConfirmedRejected
			}
			return false, &detail
		}
		return false, err
	}
	if !receiptConfirmed {
		err := newRequestErrorWithStatus(ErrorInvalidResponse, PlatformSub2API, response.StatusCode)
		err.MutationOutcome = MutationUncertain
		err.UpstreamMessage = "主站没有返回可确认的账号编号、分组和更新结果，请检查主站是否支持新合同，再刷新核对"
		if response.SafeImportMessage != "" {
			err.UpstreamMessage += "；主站提示：" + response.SafeImportMessage
		}
		return false, err
	}
	return changed, nil
}

// Redact exact and escaped forms before the shared safe-message truncation.
// Longest first ensures a replacement cannot expose the remainder of an address.
func newAPIGroupUpdateRedactions(baseURL, digest, keyForRedaction string) []string {
	unique := map[string]struct{}{}
	add := func(value string) {
		if value != "" {
			unique[value] = struct{}{}
		}
	}
	for _, value := range []string{baseURL, strings.TrimSpace(baseURL), digest, keyForRedaction, strings.TrimSpace(keyForRedaction)} {
		add(value)
		if quoted, err := json.Marshal(value); err == nil {
			encoded := string(quoted[1 : len(quoted)-1])
			add(encoded)
			add(strings.ReplaceAll(encoded, "/", "\\/"))
			add(strings.ReplaceAll(value, "/", "\\/"))
		}
		add(url.QueryEscape(value))
		add(url.PathEscape(value))
		// Percent escapes are case-insensitive; lower only their hex digits.
		escapedQuery := strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
		add(escapedQuery)
		for _, escaped := range []string{url.QueryEscape(value), url.PathEscape(value), escapedQuery} {
			var b strings.Builder
			for i := 0; i < len(escaped); i++ {
				if escaped[i] == '%' && i+2 < len(escaped) {
					b.WriteByte('%')
					b.WriteString(strings.ToLower(escaped[i+1 : i+3]))
					i += 2
				} else {
					b.WriteByte(escaped[i])
				}
			}
			add(b.String())
		}
	}
	result := make([]string, 0, len(unique))
	for value := range unique {
		result = append(result, value)
	}
	sort.Slice(result, func(i, j int) bool { return len(result[i]) > len(result[j]) })
	return result
}
