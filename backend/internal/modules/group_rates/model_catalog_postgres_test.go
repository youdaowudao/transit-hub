package group_rates

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type modelCatalogQueryTrace struct {
	sql  string
	args []any
}

func (trace *modelCatalogQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.TrimSpace(query.SQL), "WITH enriched") {
		trace.sql = query.SQL
		trace.args = append([]any(nil), query.Args...)
	}
	return ctx
}

func (*modelCatalogQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestModelCatalogProjectionPostgres(t *testing.T) {
	pool := openPostgresTestPool(t)
	service := NewService(prepareGroupRatesRepository(t, pool))
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `ALTER TABLE upstream_sites ADD COLUMN platform text NOT NULL DEFAULT 'newapi',
		ADD COLUMN metrics jsonb NOT NULL DEFAULT '{}'`); err != nil {
		t.Fatal(err)
	}
	fixtures := []struct {
		workspace, groupID, sitePlatform, snapshotPlatform, metrics string
		categories                                                  []string
		availability                                                string
	}{
		{"workspace-a", "54", "newapi", "newapi", `{"groups":[{"id":"54","name":"old-name","detectedPlatforms":["anthropic"],"modelAvailability":"available"}]}`, []string{"anthropic"}, "available"},
		{"workspace-a", "54", "newapi", "newapi", `{"groups":null}`, nil, ""},
		{"workspace-a", "54", "newapi", "newapi", `{"groups":{"id":"54","modelAvailability":"unavailable"}}`, nil, ""},
		{"workspace-a", "54", "newapi", "newapi", `{"groups":[null,54,"54",{"id":"54","name":"current-name","detectedPlatforms":["openai",null],"modelAvailability":"unavailable"}]}`, nil, "unavailable"},
		{"workspace-a", "54", "newapi", "newapi", `{"groups":[{"id":54,"name":"current-name","detectedPlatforms":["openai"],"modelAvailability":"available"}]}`, nil, ""},
		{"workspace-a", "", "newapi", "newapi", `{"groups":[{"id":"54","name":"current-name","detectedPlatforms":["openai"],"modelAvailability":{"invalid":true}}]}`, []string{"openai"}, ""},
		{"workspace-a", "55", "newapi", "newapi", `{"groups":[{"id":"54","name":"current-name","modelAvailability":"unavailable"}]}`, nil, ""},
		{"workspace-a", "54", "newapi", "newapi", `{"groups":[{"id":"54","modelAvailability":"unavailable"},{"id":"54","modelAvailability":"available"}]}`, nil, ""},
		{"workspace-b", "54", "newapi", "newapi", `{"groups":[{"id":"54","modelAvailability":"unavailable"}]}`, nil, ""},
		{"workspace-a", "54", "sub2api", "newapi", `{"groups":[{"id":"54","modelAvailability":"unavailable"}]}`, nil, ""},
		{"workspace-a", "54", "newapi", "sub2api", `{"groups":[{"id":"54","modelAvailability":"unavailable"}]}`, nil, ""},
	}
	for i, fixture := range fixtures {
		site := fmt.Sprintf("site-%02d", i)
		if _, err := pool.Exec(ctx, `INSERT INTO upstream_sites(id,user_id,admin_account_id,base_url,recharge_rate,platform,metrics)
			VALUES($1,'user-a',$2,$1,2,$3,$4::jsonb)`, site, fixture.workspace, fixture.sitePlatform, fixture.metrics); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO group_rate_snapshots
			(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,type,multiplier,created_at,deleted)
			VALUES($1,'user-a','workspace-a',$1,$1,$2,'current-name',$3,'chat',0.015,now(),false)`, site, fixture.groupID, fixture.snapshotPlatform); err != nil {
			t.Fatal(err)
		}
	}
	query := ListQuery{Page: 1, PageSize: 30, Sort: "siteNameAsc", Type: "chat"}
	old, err := service.List(ctx, "user-a", "workspace-a", query)
	if err != nil {
		t.Fatal(err)
	}
	query.IncludeModelCatalog = true
	withCatalog, err := service.List(ctx, "user-a", "workspace-a", query)
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Items) != len(fixtures) || len(withCatalog.Items) != len(fixtures) {
		t.Fatalf("listing lost a row: original=%d projection=%d", len(old.Items), len(withCatalog.Items))
	}
	for i, row := range withCatalog.Items {
		fixture := fixtures[i]
		if row.SiteID != fmt.Sprintf("site-%02d", i) || !reflect.DeepEqual(row.DetectedPlatforms, fixture.categories) || row.ModelAvailability != fixture.availability {
			t.Errorf("unexpected page order or model information for row %d: %+v", i, row)
		}
		row.DetectedPlatforms = nil
		row.ModelAvailability = ""
		withCatalog.Items[i] = row
	}
	if !reflect.DeepEqual(old, withCatalog) {
		t.Fatal("model projection changed existing listing fields, pagination, or price")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO group_rate_snapshots
		(id,user_id,admin_account_id,site_id,site_name,group_id,group_name,platform,type,multiplier,created_at,deleted)
		SELECT 'history-'||history||'-'||id,user_id,admin_account_id,site_id,site_name,group_id,group_name,
			platform,type,multiplier,created_at-(history*interval '1 minute'),false
		FROM group_rate_snapshots CROSS JOIN generate_series(1, 120) AS history`); err != nil {
		t.Fatal(err)
	}
	trace := &modelCatalogQueryTrace{}
	config := pool.Config()
	config.ConnConfig.Tracer = trace
	tracedPool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer tracedPool.Close()
	query.PageSize = 1
	query.Page = 6
	page, err := NewService(NewRepository(tracedPool)).List(ctx, "user-a", "workspace-a", query)
	if err != nil || len(page.Items) != 1 || page.Items[0].SiteID != "site-05" || !reflect.DeepEqual(page.Items[0].DetectedPlatforms, []string{"openai"}) || page.Total != len(fixtures) {
		t.Fatalf("unexpected model projection on another page: %+v (%v)", page, err)
	}
	if trace.sql == "" {
		t.Fatal("did not capture the actual page query")
	}
	rows, err := pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+trace.sql, trace.args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
		if strings.Contains(line, "CTE page_sites") || strings.Contains(line, "Index Scan using upstream_sites_pkey") || strings.Contains(line, "CTE Scan on page_rows") {
			t.Log(line)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.String(), "CTE page_sites") || !strings.Contains(plan.String(), "CTE Scan on page_rows") {
		t.Fatal("expected the site projection to be driven by the bounded page")
	}
}
