package my_sites

import (
	"errors"
	"net/http"
	"testing"
	"time"
	"transithub/backend/internal/shared/secretbox"
)

func TestConnectionFollowImportPostgres(t *testing.T) {
	for _, mode := range []string{"missing", "missingBind", "same", "sameNoOperation", "different", "rollback", "configuration", "keyOnly"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db, r := openMySitesCleanupPostgres(t)
			r.box, _ = secretbox.New([]byte("abcdefghijklmnopqrstuvwxyz012345"))
			if _, err := db.Exec(ctx, `CREATE TABLE upstream_sites(id text,user_id text,admin_account_id text,name text,base_url text,enabled boolean default true,last_synced_at bigint);
 INSERT INTO upstream_sites(id,user_id,admin_account_id,name,base_url) VALUES ('site-1','user-1','admin-1','fixture','https://c5-source.invalid')`); err != nil {
				t.Fatal(err)
			}
			if err := r.Save(ctx, State{UserID: "user-1", AdminAccountID: "admin-1", Mappings: []GroupMapping{}}); err != nil {
				t.Fatal(err)
			}
			remote := &c5RedTransport{platform: "openai", configurationMismatch: mode == "configuration" || mode == "keyOnly"}
			svc, _ := c5RedService(t, remote)
			svc.connRepository = r
			save := func() {
				row := RealConnection{ID: "winner", UserID: "user-1", WorkspaceAdminAccountID: "admin-1", AdminAccountID: "22", AdminAccountName: "fixture", AdminPlatform: "sub2api", UpstreamSiteID: "site-1", UpstreamKeyID: "11", UpstreamGroupID: "70", UpstreamGroupName: "upstream-only", Status: "active", ProvisioningMode: ProvisioningModeExisting, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
				if mode == "different" {
					row.UpstreamKeyID = "99"
				}
				if mode == "keyOnly" {
					row.AdminAccountID = "33"
				}
				if mode == "missing" || mode == "missingBind" {
					row.Status = ConnectionStatusMissing
				}
				if err := r.SaveRealConnection(ctx, row); err != nil {
					t.Fatal(err)
				}
				if mode == "missing" || mode == "missingBind" {
					return
				}
				if _, err := db.Exec(ctx, `INSERT INTO real_connection_changes(id,user_id,workspace_admin_account_id,connection_id,admin_account_id,upstream_site_id,kind,old_value,new_value,detected_at,source) VALUES('reg','user-1','admin-1','winner',$1,'site-1','auto_registered','{}','{}',now(),'key_verification')`, row.AdminAccountID); err != nil {
					t.Fatal(err)
				}
				if mode == "rollback" {
					if _, err := db.Exec(ctx, "ALTER TABLE real_connections ADD CONSTRAINT reject_mode CHECK(provisioning_mode='existing')"); err != nil {
						t.Fatal(err)
					}
				}
			}
			req := c5RedRequest(t, "")
			if mode == "sameNoOperation" {
				req.OperationID = ""
			}
			enabled := true
			req.AddToPricingMapping = &enabled
			if mode == "missing" || mode == "missingBind" {
				save()
				req = RealConnectRequest{UpstreamSiteID: "site-1", UpstreamGroupID: "70", UpstreamGroupName: "upstream-only", GroupType: "openai", AdminGroupID: "7", AdminResourceID: "22", UpstreamKeyID: "11", OperationID: "same-historical"}
				var err error
				if mode == "missingBind" {
					_, err = svc.RealBind(ctx, "user-1", RealBindRequest{UpstreamSiteID: req.UpstreamSiteID, UpstreamGroupID: req.UpstreamGroupID, UpstreamGroupName: req.UpstreamGroupName, GroupType: req.GroupType, AdminGroupID: req.AdminGroupID, AdminResourceID: req.AdminResourceID, UpstreamKeyID: req.UpstreamKeyID, OperationID: req.OperationID})
				} else {
					_, err = svc.RealConnect(ctx, "user-1", req)
				}
				var failure *ImportFailure
				if !errors.As(err, &failure) {
					t.Fatalf("legacy error type=%T", err)
				}
				if failure.Message != "admin.mySites.errors.connectionExists" || failure.Stage != "validation" {
					t.Fatal("manual import departed from fd298dd missing contract")
				}
				return
			}
			called := false
			c5UseOverride(svc, remote, func(req *http.Request) (*http.Response, error, bool) {
				if !called && req.Method == "GET" && req.URL.Path == "/api/v1/admin/accounts/22" {
					called = true
					save()
				}
				return nil, nil, false
			})
			result, err := svc.RealConnect(ctx, "user-1", req)
			if !called {
				t.Fatalf("did not reach readback err=%v", err)
			}
			if remote.protectedDeletes != 0 || remote.keyDeletes != 0 {
				t.Fatalf("deleted resources account=%d key=%d", remote.protectedDeletes, remote.keyDeletes)
			}
			var n int
			var provision string
			if e := db.QueryRow(ctx, "SELECT count(*),min(provisioning_mode) FROM real_connections").Scan(&n, &provision); e != nil || n != 1 {
				t.Fatal("lost single binding", e)
			}
			if mode == "same" || mode == "sameNoOperation" {
				var correct bool
				if e := db.QueryRow(ctx, `SELECT operation_id=$1 AND pricing_mapping_enabled AND own_group_ids='["7","8"]'::jsonb AND (SELECT jsonb_array_length(mappings)=2 FROM my_site_states WHERE user_id='user-1' AND admin_account_id='admin-1') FROM real_connections WHERE id='winner'`, req.OperationID).Scan(&correct); e != nil || !correct {
					t.Errorf("lost import fields or mapping, err=%v", e)
				}
				if err != nil || result.Connection.ID != "winner" || provision != ProvisioningModeManaged {
					t.Fatalf("winner not adopted mode=%s err=%v", provision, err)
				}
				if mode == "same" {
					again, err := svc.RealConnect(ctx, "user-1", req)
					if err != nil || again.Connection.ID != "winner" || remote.accountCreates != 1 || remote.keyCreates != 1 {
						t.Fatal("takeover was not idempotent", err)
					}
				}
			} else {
				var failure *ImportFailure
				if !errors.As(err, &failure) || len(failure.Diagnostics) == 0 || failure.Diagnostics[len(failure.Diagnostics)-1].Detail == "" {
					t.Fatal("retained resources lack reason")
				}
				if failure.RetryAllowed || failure.Cleanup != "retained" || provision != ProvisioningModeExisting {
					t.Fatal("conflict not retained")
				}
			}
		})
	}
}
