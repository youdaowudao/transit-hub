package connection_health

import "testing"

func TestSiteRemovalRejectsLateHealthStatePostgres(t *testing.T) {
	pool := openQuestionAnswerPostgresPool(t)
	repository := NewRepository(pool)
	ctx := t.Context()
	if err := repository.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE upstream_sites(id text primary key,user_id text,admin_account_id text);
	INSERT INTO upstream_sites VALUES('site-a','user-1','workspace-1'),('site-b','user-1','workspace-1')`); err != nil {
		t.Fatal(err)
	}
	state := ConnectionHealthState{ConnectionID: "old-binding", ModelName: "model", UserID: "user-1", AdminAccountID: "workspace-1", UpstreamSiteID: "site-a", State: "healthy", CurrentWeight: 100}
	if err := repository.UpsertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	count := func(id string, want int) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM connection_health_states WHERE connection_id=$1`, id).Scan(&count); err != nil || count != want {
			t.Fatalf("state %s got %d want %d err=%v", id, count, want, err)
		}
	}
	count(state.ConnectionID, 1)
	if _, err := pool.Exec(ctx, `DELETE FROM connection_health_states WHERE upstream_site_id='site-a'; DELETE FROM upstream_sites WHERE id='site-a'`); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	count(state.ConnectionID, 0)
	state.ConnectionID = "other-binding"
	state.UpstreamSiteID = "site-b"
	if err := repository.UpsertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	count(state.ConnectionID, 1)
	state.ConnectionID = "independent"
	state.UpstreamSiteID = ""
	if err := repository.UpsertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	count(state.ConnectionID, 1)
	state.ConnectionID = "foreign"
	state.UpstreamSiteID = "site-b"
	state.AdminAccountID = "other-workspace"
	if err := repository.UpsertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	count(state.ConnectionID, 0)
}
