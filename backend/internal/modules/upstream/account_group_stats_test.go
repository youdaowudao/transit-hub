package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func groupStatsSession() Session {
	return Session{Platform: PlatformSub2API, BaseURL: "http://synthetic.test", AccessToken: "fixture"}
}

func groupStatsPayload(start, end string, rows ...map[string]any) map[string]any {
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, row)
	}
	return map[string]any{"data": map[string]any{"groups": items, "start_date": start, "end_date": end}}
}

func groupStatsRow(id any, name string, actual, standard any) map[string]any {
	row := map[string]any{"group_id": id, "group_name": name}
	if actual != nil {
		row["actual_cost"] = actual
	}
	if standard != nil {
		row["cost"] = standard
	}
	return row
}

func TestGroupStatsRangeOmitsAccountID(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		if _, has := req.URL.Query()["account_id"]; has {
			t.Fatalf("range read must not carry account_id: %s", req.URL.RawQuery)
		}
		if req.URL.Query().Get("timezone") != "Asia/Singapore" {
			t.Fatalf("timezone missing: %s", req.URL.RawQuery)
		}
		return stageAMutationResponse(req, 200, groupStatsPayload("2026-11-29", "2026-12-05", groupStatsRow(1, "a", 1, 1)))
	})
	stats, err := s.FetchSub2APIGroupStatsRange(context.Background(), groupStatsSession(), "2026-11-29", "2026-12-05")
	if err != nil || len(stats) != 1 {
		t.Fatalf("stats=%v err=%v", stats, err)
	}
}

func TestAIAccountGroupMatrixRequiresSub2APISession(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		t.Fatal("must not send")
		return nil, nil
	})
	_, err := s.FetchSub2APIGroupStatsRange(context.Background(), Session{Platform: PlatformNewAPI, BaseURL: "http://synthetic.test", Cookie: "x", UserID: "1"}, "2026-12-06", "2026-12-06")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.MessageKey != ErrorAuth {
		t.Fatalf("want auth error, got %v", err)
	}
	_, err = s.FetchSub2APIGroupStatsRange(context.Background(), Session{Platform: PlatformSub2API, BaseURL: "http://synthetic.test"}, "2026-12-06", "2026-12-06")
	if !errors.As(err, &requestErr) || requestErr.MessageKey != ErrorAuth {
		t.Fatalf("want auth error for unauthenticated, got %v", err)
	}
}

func TestAIAccountGroupMatrixUnauthorizedResponse(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		return stageAMutationResponse(req, 401, map[string]any{"message": "unauthorized"})
	})
	_, err := s.FetchSub2APIAccountGroupMatrix(context.Background(), groupStatsSession(), "2026-12-06", "2026-12-06")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.MessageKey != ErrorAuth {
		t.Fatalf("want auth error, got %v", err)
	}
}

func TestAIAccountGroupMatrixHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		cancel()
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(2 * time.Second):
			t.Fatal("request context was not cancelled")
			return nil, nil
		}
	})
	_, err := s.FetchSub2APIAccountGroupMatrix(ctx, groupStatsSession(), "2026-12-06", "2026-12-06")
	if err == nil {
		t.Fatal("want error after cancellation")
	}
}

// 响应顶层写了日期、data 里没有：顶层日期与请求不一致也要按无效响应处理。
func TestParseGroupStatsRejectsTopLevelDateMismatch(t *testing.T) {
	build := func(date string) any {
		raw, err := json.Marshal(map[string]any{
			"start_date": date, "end_date": date,
			"data": map[string]any{"groups": []any{groupStatsRow(1, "甲", 1, 2)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var payload any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	if stats, err := parseSub2APIGroupStatItems(build("2026-12-06"), "2026-12-06", "2026-12-06"); err != nil || len(stats) != 1 {
		t.Fatalf("日期一致时应通过：%v %v", stats, err)
	}
	if _, err := parseSub2APIGroupStatItems(build("2026-12-05"), "2026-12-06", "2026-12-06"); err == nil {
		t.Fatal("顶层日期与请求不一致时应当报错")
	}
}

// 顶层日期写成数字等其他类型，不能当成“没写”而采用别的日期的金额。
func TestParseGroupStatsRejectsNonStringDateFields(t *testing.T) {
	raw := []byte(`{"start_date":20261205,"end_date":20261205,"data":{"groups":[{"group_id":1,"group_name":"甲","actual_cost":80,"cost":80}]}}`)
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if _, err := parseSub2APIGroupStatItems(payload, "2026-12-06", "2026-12-06"); err == nil {
		t.Fatal("日期字段不是字符串时应当报错")
	}
}

// HTTP 200 加非零 code 是业务失败，带的空分组清单不能当成“没有用量”。
func TestParseGroupStatsRejectsBusinessFailureCode(t *testing.T) {
	var payload any
	if err := json.Unmarshal([]byte(`{"code":500,"message":"分组统计失败","data":{"groups":[]}}`), &payload); err != nil {
		t.Fatal(err)
	}
	if _, err := parseSub2APIGroupStatItems(payload, "2026-12-06", "2026-12-06"); err == nil {
		t.Fatal("业务失败的响应应当报错")
	}
	if err := json.Unmarshal([]byte(`{"code":0,"message":"success","data":{"groups":[]}}`), &payload); err != nil {
		t.Fatal(err)
	}
	if stats, err := parseSub2APIGroupStatItems(payload, "2026-12-06", "2026-12-06"); err != nil || len(stats) != 0 {
		t.Fatalf("code 为 0 且没有分组是正常的空结果：%v %v", stats, err)
	}
}

// 字符串形式的业务失败码（"500"、空白）同样是失败，data 为空时也一样；主站给的原因要带出来，本次请求的凭据要遮盖。
func TestGroupStatsBusinessFailureCodesKeepMessageAndRedactRequestCredentials(t *testing.T) {
	parse := func(raw string) any {
		var payload any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	options := requestOptions{AdminAPIKey: "abc-def-42"}
	for _, raw := range []string{
		`{"code":"500","message":"分组统计维护中","data":{"groups":[]}}`,
		`{"code":"500","message":"分组统计维护中","data":null}`,
		`{"code":" ","message":"分组统计维护中","data":{"groups":[]}}`,
		`{"code":500,"message":"分组统计维护中"}`,
	} {
		failure := groupStatsBusinessFailure(parse(raw), options)
		if failure == nil || failure.MessageKey != ErrorRequest || failure.UpstreamMessage != "分组统计维护中" {
			t.Fatalf("%s → %+v", raw, failure)
		}
		if _, err := parseSub2APIGroupStatItems(parse(raw), "2026-12-06", "2026-12-06"); err == nil {
			t.Fatalf("解析兜底也应拒绝：%s", raw)
		}
	}
	// 原因写在 error.message 里（顶层没有 message，或是空的）：同样取到，并遮盖凭据。
	for _, raw := range []string{
		`{"code":403,"error":{"message":"分组统计正在维护，请稍后再读；password=fixture9"}}`,
		`{"code":403,"message":"","error":{"message":"分组统计正在维护，请稍后再读；password=fixture9"}}`,
	} {
		failure := groupStatsBusinessFailure(parse(raw), options)
		if failure == nil || !strings.Contains(failure.UpstreamMessage, "分组统计正在维护，请稍后再读") || strings.Contains(failure.UpstreamMessage, "fixture9") {
			t.Fatalf("%s → %+v", raw, failure)
		}
	}
	failure := groupStatsBusinessFailure(parse(`{"code":"500","message":"提交的 abc-def-42 已被停用","data":{"groups":[]}}`), options)
	if failure == nil || strings.Contains(failure.UpstreamMessage, "abc-def-42") {
		t.Fatalf("提示泄露了本次请求的凭据：%+v", failure)
	}
	for _, ok := range []string{`"0"`, `"success"`, `"OK"`, `0`} {
		if groupStatsBusinessFailure(parse(`{"code":`+ok+`,"data":{"groups":[]}}`), options) != nil {
			t.Fatalf("code=%s 不应判为失败", ok)
		}
	}
	if groupStatsBusinessFailure(parse(`{"data":{"groups":[]}}`), options) != nil {
		t.Fatal("没有 code 字段不应判为失败")
	}
}

type blockingBody struct{ ctx context.Context }

func (b blockingBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}
func (blockingBody) Close() error { return nil }

// 响应头已到、读正文时超时：分组用量读取要报“超时”，不能是“数据格式不正确”。
func TestAIAccountGroupMatrixBodyReadTimeoutReturnsContextError(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: blockingBody{ctx: req.Context()}, Request: req}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.FetchSub2APIAccountGroupMatrix(ctx, groupStatsSession(), "2026-12-06", "2026-12-06")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应当返回超时错误：%v", err)
	}
}

// 站点地址里写了用户名和密码：HTTP 200 加非零 code 的业务失败，原话里回显的密码不能出现在页面提示里。
func TestGroupStatsBusinessFailureHidesPasswordInSiteURL(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		return stageAMutationResponse(req, 200, map[string]any{"code": 429, "message": "入口认证失败，请检查 demo-pw72 后重试", "data": []any{}})
	})
	session := groupStatsSession()
	session.BaseURL = "http://fixture-user:demo-pw72@synthetic.test"
	_, err := s.FetchSub2APIAccountGroupMatrix(context.Background(), session, "2026-12-06", "2026-12-06")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("应返回 RequestError：%v", err)
	}
	if strings.Contains(requestErr.UpstreamMessage, "demo-pw72") || !strings.Contains(requestErr.UpstreamMessage, "入口认证失败") {
		t.Fatalf("站点地址里的密码泄露，或标记前的原话丢了：%q", requestErr.UpstreamMessage)
	}
}

func TestAIAccountGroupMatrixContract(t *testing.T) {
	const day = "2026-12-06"
	row := func(account, group, requests any) map[string]any {
		return map[string]any{"account_id": account, "group_id": group, "group_name": "分组", "requests": requests, "standard_cost": 2.5, "user_cost": 1.25}
	}
	valid := func(items ...any) map[string]any {
		if items == nil {
			items = []any{}
		}
		return map[string]any{"code": 0, "data": map[string]any{"rows": items, "stats_window": map[string]any{"start_date": day, "end_date": day, "group_id": 0}}}
	}
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    int
	}{
		{"empty", valid(), 0},
		{"ungrouped and distinct", valid(row(1, 0, 3), row(1, 2, 5), row(2, 2, 1)), 3},
		{"duplicate", valid(row(1, 2, 2), row(1, 2, 3)), -1},
		{"negative group", valid(row(1, -1, 0)), -1},
		{"invalid account", valid(row(0, 2, 1)), -1},
		{"fractional requests", valid(row(1, 2, 1.5)), -1},
		{"negative requests", valid(row(1, 2, -1)), -1},
		{"missing window", map[string]any{"data": map[string]any{"rows": []any{}}}, -1},
		{"wrong date", map[string]any{"data": map[string]any{"rows": []any{}, "stats_window": map[string]any{"start_date": "2026-12-05", "end_date": day, "group_id": 0}}}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
				calls++
				q := req.URL.Query()
				if req.URL.Path != "/api/v1/admin/usage/cache-hit-rate" || q.Get("dimension") != "account_group" || q.Get("include_window_stats") != "1" || q.Has("account_ids") || q.Has("group_id") || q.Get("timezone") != "Asia/Singapore" {
					t.Fatal("matrix request did not match the source contract")
				}
				return stageAMutationResponse(req, 200, tc.payload)
			})
			rows, err := s.FetchSub2APIAccountGroupMatrix(t.Context(), groupStatsSession(), day, day)
			if calls != 1 || (tc.want >= 0 && (err != nil || len(rows) != tc.want)) || (tc.want < 0 && err == nil) {
				t.Fatalf("calls=%d rows=%v err=%v", calls, rows, err)
			}
		})
	}
}
