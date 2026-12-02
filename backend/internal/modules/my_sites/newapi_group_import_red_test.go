package my_sites

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

// Primary-agent business RED: the original creation request must carry the
// exact fixed New API group and preserve the old request count and account options.
func TestNewAPIGroupImportFrozenContract(t *testing.T) {
	for _, tt := range []struct {
		name, group                         string
		probe, passthrough, missingReadback bool
		differentReadback                   bool
	}{
		{"fixed", "gpt-Discount", true, true, false, false},
		{"fixed-no-probe", "gpt-Discount", false, false, false, false},
		{"fixed-readback-unconfirmed", "gpt-Discount", true, true, true, false},
		{"fixed-readback-different", "gpt-Discount", true, true, false, true},
		{"auto-legacy", "auto", true, true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai"}
			s, repo := c5RedService(t, remote)
			site := s.upstreamLookup.(testUpstreamLookup).sites["site-1"]
			session := platformTestSession(upstream.PlatformNewAPI, site.BaseURL)
			site.Platform, site.Session = upstream.PlatformNewAPI, &session
			site.Metrics.Groups = []upstream.GroupInfo{{ID: tt.group, Name: tt.group, Platform: stringPointer("openai")}}
			var keyName string
			var createKey, listKey, getKey, reads, accountCreates, unexpected int
			c5UseOverride(s, remote, func(r *http.Request) (*http.Response, error, bool) {
				switch {
				case r.URL.Path == "/api/token/" && r.Method == http.MethodPost:
					createKey++
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body["group"] != tt.group {
						t.Fatal("upstream token group changed")
					}
					keyName = body["name"].(string)
					return c5SafeResponse(r, 200, map[string]any{"success": true}), nil, true
				case r.URL.Path == "/api/token/" && r.Method == http.MethodGet:
					listKey++
					return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"items": []map[string]any{{"id": 11, "name": keyName}}, "page": 1, "page_size": 100, "total": 1}}), nil, true
				case r.URL.Path == "/api/token/11/key" && r.Method == http.MethodPost:
					getKey++
					return c5SafeResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"key": "synthetic-c5-key"}}), nil, true
				case r.URL.Path == "/api/v1/admin/accounts" && r.Method == http.MethodPost:
					accountCreates++
					// Check the header only on the new contract path.
					if tt.group != "auto" && r.Header.Get("X-Admin-Account-Contract") != "standard" {
						t.Error("fixed group create missing standard account contract header")
					}
					return nil, nil, false
				case r.URL.Path == "/api/v1/admin/accounts/22" && r.Method == http.MethodGet:
					reads++
					data := map[string]any{}
					for k, v := range remote.created {
						data[k] = v
					}
					data["id"] = 22
					data["groups"] = []map[string]any{{"id": 7, "name": "readback-first"}, {"id": 8, "name": "readback-second"}}
					extra := map[string]any{}
					if requestExtra, ok := data["extra"].(map[string]any); ok {
						for k, v := range requestExtra {
							extra[k] = v
						}
					}
					extra["upstream_billing_probe_enabled"] = data["upstream_billing_probe_enabled"]
					extra["upstream_billing_rate_sync_enabled"] = false
					if tt.group != "auto" && !tt.missingReadback {
						extra["upstream_newapi_group"] = tt.group
						if tt.differentReadback {
							extra["upstream_newapi_group"] = "another-fixed-group"
						}
					}
					data["extra"] = extra
					return c5SafeResponse(r, 200, map[string]any{"code": 0, "data": data}), nil, true
				case r.Method == http.MethodPut || r.Method == http.MethodDelete:
					unexpected++
				}
				return nil, nil, false
			})
			req := c5RedRequest(t, "")
			req.UpstreamGroupID, req.UpstreamGroupName = tt.group, tt.group
			req.AccountSettings = &ImportAccountSettingsRequest{Passthrough: &tt.passthrough, UpstreamBillingProbeEnabled: &tt.probe}
			got, err := s.RealConnect(t.Context(), "user-1", req)
			if err != nil {
				t.Fatal(err)
			}
			value, present := remote.created["upstream_newapi_group"]
			if tt.group == "auto" {
				if present {
					t.Error("old auto create must omit new field")
				}
			} else if !present || value != tt.group {
				t.Error("create must send exact fixed New API group at top level")
			}
			extra, _ := remote.created["extra"].(map[string]any)
			if extra["openai_passthrough"] != tt.passthrough {
				t.Error("existing passthrough lost")
			}
			if _, ok := extra["upstream_newapi_group"]; ok {
				t.Error("group must not be sent through generic extra")
			}
			if remote.created["upstream_billing_probe_enabled"] != tt.probe {
				t.Error("existing probe choice changed")
			}
			if createKey != 1 || listKey != 1 || getKey != 1 || accountCreates != 1 || reads != 1 || repo.saveCalls != 1 || unexpected != 0 || remote.protectedDeletes != 0 {
				t.Error("original create/readback/association request count or compensation changed")
			}
			if got.ConfigurationStatus != "confirmed" || got.Connection.UpstreamKeyID != "11" {
				t.Error("normal account configuration/association not confirmed")
			}
			warn := false
			for _, d := range got.Diagnostics {
				if d.Message == "admin.mySites.errors.newAPIGroupRegistrationUnconfirmed" {
					warn = true
					if tt.missingReadback && !strings.Contains(d.Detail, "未取得可确认的分组") {
						t.Error("missing readback cause not reported")
					}
					if tt.differentReadback && !strings.Contains(d.Detail, "分组和创建所选分组不一致") {
						t.Error("different readback cause not reported")
					}
				}
			}
			if warn != (tt.missingReadback || tt.differentReadback) {
				t.Error("missing group readback must be reported independently without deleting resources")
			}
		})
	}
}
