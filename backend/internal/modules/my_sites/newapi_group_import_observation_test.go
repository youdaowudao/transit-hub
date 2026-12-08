package my_sites

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

// A group-only readback failure must not consume or replace the existing model
// warning, and replay must not create resources a second time.
func TestNewAPIGroupImportWarningsCoexistAndReplayDoesNotCreate(t *testing.T) {
	remote := &c5RedTransport{platform: "openai", previewFailure: true}
	s, repo := c5RedService(t, remote)
	site := s.upstreamLookup.(testUpstreamLookup).sites["site-1"]
	session := platformTestSession(upstream.PlatformNewAPI, site.BaseURL)
	site.Platform, site.Session = upstream.PlatformNewAPI, &session
	site.Metrics.Groups = []upstream.GroupInfo{{ID: "fixed-group", Name: "Display Label", Platform: stringPointer("openai")}}
	var keyName string
	keyCreates, keyLists, keyReads := 0, 0, 0
	c5UseOverride(s, remote, func(r *http.Request) (*http.Response, error, bool) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/":
			keyCreates++
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["group"] != "fixed-group" {
				t.Fatal("Key creation used display name instead of fixed group")
			}
			keyName = body["name"].(string)
			return c5SafeResponse(r, 200, map[string]any{"success": true}), nil, true
		case r.Method == http.MethodGet && r.URL.Path == "/api/token/":
			keyLists++
			return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{
				"items": []map[string]any{{"id": 11, "name": keyName}},
				"page":  1, "page_size": 100, "total": 1,
			}}), nil, true
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/11/key":
			keyReads++
			return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"key": "synthetic-c5-key"}}), nil, true
		}
		return nil, nil, false
	})
	req := c5RedRequest(t, `{"passthrough":false,"upstreamBillingProbeEnabled":false}`)
	req.UpstreamGroupID, req.UpstreamGroupName = "fixed-group", "Display Label"
	result, err := s.RealConnect(t.Context(), "user-1", req)
	if err != nil || result.ConfigurationStatus != "confirmed" || result.Configuration == nil || result.Configuration.ModelState != "not_synced" {
		t.Fatal("independent metadata and model warnings must still preserve the original confirmed import")
	}
	if remote.created["upstream_newapi_group"] != "fixed-group" || len(result.Diagnostics) != 2 ||
		result.Diagnostics[0].Stage != "model_sync" ||
		result.Diagnostics[0].Message != "admin.mySites.errors.importModelSyncWarning" ||
		result.Diagnostics[1].Stage != "newapi_group_registration" ||
		result.Diagnostics[1].Target != "main" ||
		result.Diagnostics[1].Message != "admin.mySites.errors.newAPIGroupRegistrationUnconfirmed" ||
		!strings.Contains(result.Diagnostics[1].Detail, "不要重复创建账号") {
		t.Fatal("expected independent model and group warnings")
	}
	// The original fixture lacks the optional operation-ID lookup. Reuse the
	// existing idempotent test repository to exercise the real replay path.
	s.connRepository = &c5OutcomeRepository{testConnRepo: repo, replay: repo.connection}
	site.Metrics.Groups[0].ModelAvailability = "unavailable"
	replayed, err := s.RealConnect(t.Context(), "user-1", req)
	if err != nil || replayed.ConfigurationStatus != "confirmed" || replayed.Connection.ID != result.Connection.ID {
		t.Fatal("original replay behavior lost")
	}
	if keyCreates != 1 || keyLists != 1 || keyReads != 1 || remote.accountCreates != 1 || remote.previews != 1 ||
		remote.reads != 2 || repo.saveCalls != 1 || remote.keyDeletes != 0 || remote.protectedDeletes != 0 {
		t.Fatal("original resource creation/replay request counts or cleanup changed")
	}
}
