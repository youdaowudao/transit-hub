package my_sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/secretbox"
)

func TestConnectionFollowUnsafeRoundsDoNotWritePostgres(t *testing.T) {
	db, r := openMySitesCleanupPostgres(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
 INSERT INTO admin_accounts VALUES('u','w',now(),'sub2api');
 CREATE TABLE upstream_sites(id text,user_id text,admin_account_id text,name text,base_url text,enabled boolean DEFAULT true,last_synced_at bigint);
 INSERT INTO upstream_sites(id,user_id,admin_account_id,name,base_url) VALUES ('site','u','w','fixture','https://site.invalid');`)
	if err != nil {
		t.Fatal(err)
	}
	session := platformTestSession(upstream.PlatformSub2API, "https://main.invalid")
	if err = r.Save(ctx, State{UserID: "u", AdminAccountID: "w", Session: session, BaseURL: session.BaseURL}); err != nil {
		t.Fatal(err)
	}
	if err = r.SaveRealConnection(ctx, RealConnection{ID: "c", UserID: "u", WorkspaceAdminAccountID: "w", AdminAccountID: "1", AdminAccountName: "old", AdminPlatform: "sub2api", UpstreamSiteID: "site", UpstreamKeyID: "7", Status: "active", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	const synthetic = "sk-testcanary0123456789-ABCDEFG"
	const acct = `{"id":1,"name":"new","group_ids":[1],"type":"apikey","status":"active","schedulable":true,"last_used_at":null,"credentials":{"api_key":"` + synthetic + `"}}`
	const groups = `{"code":0,"data":{"total":1,"items":[{"id":1,"name":"own","platform":"openai","status":"active"}]}}`
	for _, path := range []string{"accounts", "groups", "usage"} {
		t.Run("redirect-"+path, func(t *testing.T) {
			redirected := false
			platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "main.invalid" {
					redirected = true
					return scopedResponse("{}", 403), nil
				}
				res := scopedResponse("{}", 302)
				res.Header.Set("Location", "https://other.invalid/landing")
				return res, nil
			})}))
			admin := session
			admin.AdminAPIKey = "synthetic-admin"
			switch path {
			case "accounts":
				_, err = platform.ListSub2APIAdminAccountsForStatusCheck(ctx, admin)
			case "groups":
				_, err = platform.FetchAdminAllGroupsContext(ctx, admin)
			case "usage":
				_, err = platform.LatestMainUsageReference(ctx, admin, "1")
			}
			if err == nil || redirected {
				t.Fatal("followed main inventory redirect")
			}
		})
	}
	for _, tc := range []struct {
		caseID        string
		status, total int
		rows, groups  string
	}{
		{"server", 500, 1, acct, groups}, {"unauthorized", 401, 1, acct, groups}, {"partial", 200, 2, acct, groups}, {"overrun", 200, 0, acct, groups}, {"duplicate", 200, 2, acct + "," + acct, groups}, {"incomplete-groups", 200, 1, acct, `{"code":0,"data":{"total":2,"items":[]}}`}, {"timeout", 0, 1, acct, groups},
	} {
		t.Run(tc.caseID, func(t *testing.T) {
			platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Method != "GET" || req.URL.Host != "main.invalid" {
					t.Error("non-inventory write")
					return scopedResponse("{}", 403), nil
				}
				switch req.URL.Path {
				case "/api/v1/auth/me":
					return scopedResponse(`{"code":0,"data":{"role":"admin"}}`, 200), nil
				case "/api/v1/admin/accounts":
					if tc.status == 0 {
						return nil, context.DeadlineExceeded
					}
					return scopedResponse(fmt.Sprintf(`{"code":0,"message":"%s","data":{"items":[%s],"total":%d}}`, synthetic, tc.rows, tc.total), tc.status), nil
				case "/api/v1/admin/groups":
					return scopedResponse(tc.groups, 200), nil
				default:
					t.Error("unexpected main path")
					return scopedResponse("{}", 404), nil
				}
			})}))
			svc := NewService(r, platform, nil)
			svc.SetAdminAccountResolver(testAdminResolver{currentID: "w"})
			before, err := r.followRows(ctx, "u", "w", "")
			if err != nil || len(before) != 1 {
				t.Fatal("setup")
			}
			_, err = svc.SyncMainAccounts(ctx, "u", "w")
			if err == nil {
				t.Error("invalid read accepted")
			}
			if err != nil {
				for i := 0; i+8 <= len(synthetic); i++ {
					if strings.Contains(err.Error(), synthetic[i:i+8]) {
						t.Fatal("error contains canary")
					}
				}
			}
			after, err := r.followRows(ctx, "u", "w", "")
			if err != nil || len(after) != 1 || before[0].version != after[0].version {
				t.Fatal("incomplete reads changed the registration")
			}
		})
	}
	for _, bad := range []string{"null", "[1,-2]", "[1,null]", "[999]", "[1.00000000000000001]", "[0.99999999999999999999]", "[1e-0]", "missing"} {
		t.Run("partial-groups-"+bad, func(t *testing.T) {
			row := strings.Replace(acct, "[1]", bad, 1)
			if bad == "missing" {
				row = strings.Replace(acct, `"group_ids":[1],`, "", 1)
			}
			if err := r.SaveRealConnection(ctx, RealConnection{ID: "other", UserID: "u", WorkspaceAdminAccountID: "w", AdminAccountID: "2", AdminAccountName: "unchanged", AdminPlatform: "sub2api", UpstreamSiteID: "site", UpstreamKeyID: "8", Status: "active", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
				t.Fatal(err)
			}
			other := strings.Replace(acct, `"id":1`, `"id":2`, 1)
			platform := upstream.NewPlatformService(upstream.NewHTTPClient(&http.Client{Transport: scopedRoundTripper(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/groups") {
					return scopedResponse(groups, 200), nil
				}
				return scopedResponse(fmt.Sprintf(`{"code":0,"data":{"items":[%s,%s],"total":2}}`, row, other), 200), nil
			})}))
			svc := NewService(r, platform, nil)
			svc.SetAdminAccountResolver(testAdminResolver{currentID: "w"})
			p := followProgress{reasons: map[string]string{}}
			_, err := svc.syncMainAccounts(ctx, "u", "w", p)
			rows, readErr := r.followRows(ctx, "u", "w", "")
			if err != nil || readErr != nil || len(rows) != 2 || rows[0].AdminAccountName != "old" || rows[1].AdminAccountName != "new" || p.reasons["1"] == "" {
				t.Errorf("invalid groups must isolate account and record reason, err=%v read=%v reason=%v", err, readErr, p.reasons["1"] != "")
			}
			if _, err = db.Exec(ctx, "DELETE FROM real_connections WHERE id='other'; UPDATE real_connections SET admin_account_name='old' WHERE id='c'"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConnectionFollowReviewPrimaryPostgres(t *testing.T) {
	db, r := openMySitesCleanupPostgres(t)
	ctx := t.Context()
	a := UpstreamGroupRef{SiteID: "site", GroupName: "A"}
	if err := r.Save(ctx, State{UserID: "u", AdminAccountID: "w", Mappings: []GroupMapping{{OwnGroup: "G", UpstreamTargets: []UpstreamGroupRef{a}, EnableAutoPricing: true, PrimaryUpstreamSiteID: "site", PrimaryUpstreamGroupName: "A"}}}); err != nil {
		t.Fatal(err)
	}
	old := followRow{RealConnection: RealConnection{ID: "c", UserID: "u", WorkspaceAdminAccountID: "w", OwnGroupNames: []string{"G"}, PricingMappingEnabled: true, UpstreamSiteID: "site", UpstreamGroupName: "A"}}
	next := old
	next.UpstreamGroupName = "B"
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = updateFollowMappings(ctx, tx, old, next); err != nil {
		t.Fatal(err)
	}
	var mappings []GroupMapping
	if err = tx.QueryRow(ctx, "SELECT mappings FROM my_site_states").Scan(&mappings); err != nil || len(mappings) != 1 || mappings[0].PrimaryUpstreamGroupName != "B" || !mappings[0].EnableAutoPricing {
		t.Fatalf("primary was not moved, err=%v", err)
	}
}
func TestConnectionFollowGuardAndEncryptedRegistrationPostgres(t *testing.T) {
	db, r := openMySitesCleanupPostgres(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `CREATE TABLE admin_accounts(user_id text,id text primary key,created_at timestamptz,platform text);
 INSERT INTO admin_accounts VALUES('u','w',now(),'sub2api');
 CREATE TABLE upstream_sites(id text,user_id text,admin_account_id text,name text,base_url text,enabled boolean DEFAULT true,last_synced_at bigint,status text,platform text,api_url text DEFAULT '');
 INSERT INTO upstream_sites VALUES('site','u','w','Fixture','https://fixture.invalid',true,1,'connected','sub2api','');`); err != nil {
		t.Fatal(err)
	}
	var err error
	r.box, err = secretbox.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal("synthetic box")
	}
	service := NewService(r, nil, nil)
	now := time.Now().UTC()
	start := followRow{RealConnection: RealConnection{UserID: "u", WorkspaceAdminAccountID: "w", AdminAccountID: "1", AdminPlatform: "sub2api"}}
	const fake = "sk-synth9876543210-abcdONLY0000"
	makeNew := func(id string) followRow {
		next := start
		next.ID = id
		next.UpstreamKeyID = "17"
		next.UpstreamGroupID = "2"
		next.UpstreamSiteID = "site"
		next.UpstreamGroupName = "A"
		next.Status = ConnectionStatusActive
		next.ProvisioningMode = ProvisioningModeExisting
		next.UpstreamPlatform = "sub2api"
		next.CreatedAt = now.Format(time.RFC3339Nano)
		stamp := int64(1)
		next.proof = &followProof{lastSync: &stamp, baseURL: "https://fixture.invalid", item: &upstream.Sub2APIKeyItem{ID: "17", Key: fake}}
		next.synced = &now
		return next
	}
	var wg sync.WaitGroup
	failures := make(chan error, 6)
	for i := range 6 {
		wg.Go(func() {
			next := makeNew(fmt.Sprint(i))
			failures <- service.writeFollow(ctx, r, start, next, "key_verification", now, []followChange{{kind: "auto_registered", after: next.upstreamValue()}})
		})
	}
	wg.Wait()
	close(failures)
	wins := 0
	for err := range failures {
		if err == nil {
			wins++
		} else if !errors.Is(err, errFollowStale) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent registrations won=%d want 1", wins)
	}
	// A managed import can finish provisioning just after the follower registered
	// this same account on a different group. It must also roll back the mapping.
	if err := r.Save(ctx, State{UserID: "u", AdminAccountID: "w", Mappings: []GroupMapping{}}); err != nil {
		t.Fatal(err)
	}
	manual := makeNew("manual").RealConnection
	manual.UpstreamKeyID = "999"
	manual.UpstreamGroupID = "3"
	manual.UpstreamGroupName = "Other"
	manual.OwnGroupIDs = []string{"2"}
	manual.OwnGroupNames = []string{"main"}
	manual.PricingMappingEnabled = true
	if err := r.SaveRealConnectionWithPricingMapping(ctx, manual); !errors.Is(err, requestError(ErrorConnectionExists)) || connectionCommitOutcome(err) != CommitConfirmedNotCommitted {
		t.Fatalf("manual collision did not roll back: %v", err)
	}
	var noMappings bool
	if err := db.QueryRow(ctx, "SELECT jsonb_array_length(mappings)=0 FROM my_site_states WHERE user_id='u' AND admin_account_id='w'").Scan(&noMappings); err != nil || !noMappings {
		t.Fatal("losing import changed mapping", err)
	}
	read := func() followRow {
		t.Helper()
		v, err := r.followRows(ctx, "u", "w", "")
		if err != nil || len(v) != 1 {
			t.Fatal("registration count")
		}
		return v[0]
	}
	old := read()
	next := old
	next.UpstreamKeyID = "19"
	stamp := int64(1)
	next.proof = &followProof{lastSync: &stamp, baseURL: "https://fixture.invalid", item: &upstream.Sub2APIKeyItem{ID: "19", Key: fake + "switch"}}
	if err = service.writeFollow(ctx, r, old, next, "key_verification", now.Add(time.Minute), []followChange{{kind: "key_switched", before: old.upstreamValue(), after: next.upstreamValue()}}); err != nil {
		t.Fatal(err)
	}
	if err = service.writeFollow(ctx, r, old, old, "main_sync", now, nil); !errors.Is(err, errFollowStale) {
		t.Fatal("stale main writer")
	}
	if fmt.Sprint(r.deleteRealConnectionChecked(ctx, old.RealConnection, false, nil, nil)) != checkedConnectionChanged().Error() {
		t.Error("stale checked disconnect did not stop")
	}
	current := read()
	if current.UpstreamKeyID != "19" || current.ProvisioningMode != ProvisioningModeExisting {
		t.Fatal("concurrent operation lost key switch")
	}
	for _, query := range []string{"SELECT jsonb_agg(to_jsonb(t)) FROM real_connections t", "SELECT jsonb_agg(to_jsonb(t)) FROM real_connection_changes t"} {
		var payload []byte
		if err = db.QueryRow(ctx, query).Scan(&payload); err != nil || !json.Valid(payload) {
			t.Fatal("storage evidence unreadable")
		}
		for i := 0; i+8 <= len(fake); i++ {
			if strings.Contains(string(payload), fake[i:i+8]) {
				t.Fatal("synthetic credential in storage")
			}
		}
	}
}
func TestConnectionFollowSyntheticShape(t *testing.T) {
	for _, pair := range []struct {
		p      upstream.Platform
		groups []upstream.GroupInfo
		stat   upstream.KeyUsageTodayStat
		kind   string
	}{
		{upstream.PlatformSub2API, []upstream.GroupInfo{{ID: "1", Name: " A "}}, upstream.KeyUsageTodayStat{KeyID: "2", GroupName: "A"}, "upstream_group_renamed"},
		{upstream.PlatformSub2API, []upstream.GroupInfo{{ID: "1", Name: "X"}, {ID: "2", Name: "X"}}, upstream.KeyUsageTodayStat{KeyID: "2", GroupID: "2", GroupName: "X"}, "upstream_group_changed"},
		{upstream.PlatformSub2API, []upstream.GroupInfo{{ID: "1", Name: "X"}, {ID: "2", Name: " X "}}, upstream.KeyUsageTodayStat{KeyID: "2", GroupName: "X"}, ""},
		{upstream.PlatformNewAPI, []upstream.GroupInfo{{Name: "normal"}}, upstream.KeyUsageTodayStat{KeyIDs: []string{"1", "2"}, Merged: true, GroupName: "Ungrouped"}, ""},
		{upstream.PlatformNewAPI, []upstream.GroupInfo{{Name: "normal"}}, upstream.KeyUsageTodayStat{KeyID: "2", GroupName: "normal"}, "upstream_group_changed"},
		{upstream.PlatformSub2API, []upstream.GroupInfo{{ID: "3", Name: "B"}}, upstream.KeyUsageTodayStat{KeyID: "2", GroupID: "1", GroupName: "A"}, "upstream_group_unavailable"},
	} {
		dir, ok := newFollowDirectory(pair.p, pair.groups, []upstream.KeyUsageTodayStat{pair.stat})
		if !ok {
			t.Fatal("directory")
		}
		old := followRow{RealConnection: RealConnection{UpstreamKeyID: "2", UpstreamGroupID: "1", UpstreamGroupName: "before"}}
		got, kind := dir.observe(old)
		if kind != pair.kind || kind == "" && got.state != "" {
			t.Errorf("classification=%q want=%q", kind, pair.kind)
		}
	}
}

func TestConnectionFollowDisconnectAndCleanupGuardPostgres(t *testing.T) {
	pool, repo := openMySitesCleanupPostgres(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `CREATE TABLE upstream_sites(id text,user_id text,admin_account_id text,enabled boolean,last_synced_at bigint,status text)`); err != nil {
		t.Fatal(err)
	}
	svc := NewService(repo, nil, nil)
	original := RealConnection{ID: "a", UserID: "u", WorkspaceAdminAccountID: "w", AdminAccountID: "1", AdminPlatform: "sub2api", UpstreamSiteID: "site", UpstreamGroupID: "1", UpstreamGroupName: "Old", UpstreamKeyID: "8", Status: ConnectionStatusActive, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), OwnGroupIDs: []string{}, OwnGroupNames: []string{}}
	if err := repo.SaveRealConnection(ctx, original); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.followRows(ctx, "u", "w", "site")
	if err != nil || len(rows) != 1 {
		t.Fatal("missing fixture")
	}
	old := rows[0]
	// A group change holds a newer row version. Both cleanup operations must
	// recheck their input, and may never unlink the newly verified identity.
	at := time.Now()
	next := old
	next.UpstreamGroupID = "3"
	next.UpstreamGroupName = "New"
	if err = svc.writeFollow(ctx, repo, old, next, "upstream_sync", at, nil); err != nil {
		t.Fatal(err)
	}
	if err = repo.deleteRealConnectionChecked(ctx, old.RealConnection, false, nil, nil); err == nil || err.Error() != checkedConnectionChanged().Error() {
		t.Fatalf("stale unlink: %v", err)
	}
	if _, err = pool.Exec(ctx, `UPDATE real_connections SET status='missing' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if err = svc.writeFollow(ctx, repo, old, old, "main_sync", at.Add(time.Minute), nil); !errors.Is(err, errFollowStale) {
		t.Fatal("stale group overwritten")
	}
	rows, err = repo.followRows(ctx, "u", "w", "site")
	if err != nil || len(rows) != 1 || rows[0].UpstreamGroupID != "3" || rows[0].Status != ConnectionStatusMissing {
		t.Fatal("lost confirmed missing state")
	}
	// A confirmed unlink is terminal. A delayed writer must not resurrect it.
	if err = repo.deleteRealConnectionChecked(ctx, rows[0].RealConnection, false, func(context.Context, RealConnection) error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if err = svc.writeFollow(ctx, repo, rows[0], next, "main_sync", at, nil); !errors.Is(err, errFollowStale) {
		t.Fatal("removed row was resurrected")
	}
	var n int
	if err = pool.QueryRow(ctx, "select count(*) from real_connections").Scan(&n); err != nil || n != 0 {
		t.Fatal("binding returned after explicit unlink")
	}
}
