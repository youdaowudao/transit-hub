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

func TestAccountGroupStatsParsesRowsAndUngrouped(t *testing.T) {
	var query map[string]string
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		query = map[string]string{}
		for key, values := range req.URL.Query() {
			query[key] = values[0]
		}
		if req.URL.Path != "/api/v1/admin/dashboard/groups" {
			t.Fatalf("unexpected path %s", req.URL.Path)
		}
		return stageAMutationResponse(req, 200, groupStatsPayload("2026-12-06", "2026-12-06",
			groupStatsRow(json.RawMessage(`7.0`), "分组七", 10.5, 20.25),
			groupStatsRow(json.RawMessage(`12e0`), "分组十二", 1, 2),
			groupStatsRow(0, "", 3, 4),
		))
	})
	stats, err := s.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), "141", "2026-12-06", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 3 || stats[0].GroupID != "7" || stats[0].ActualCost != 10.5 || stats[0].StandardCost != 20.25 ||
		stats[1].GroupID != "12" || stats[2].GroupID != "0" || stats[2].ActualCost != 3 {
		t.Fatalf("unexpected stats %+v", stats)
	}
	if query["timezone"] != "Asia/Singapore" || query["account_id"] != "141" || query["start_date"] != "2026-12-06" || query["end_date"] != "2026-12-06" {
		t.Fatalf("unexpected query %v", query)
	}
}

func TestAccountGroupStatsOptionalRequests(t *testing.T) {
	const day = "2026-12-06"
	zero, positive := int64(0), int64(27)
	cases := []struct {
		name string
		raw  json.RawMessage
		want *int64
	}{
		{name: "explicit zero", raw: json.RawMessage(`0`), want: &zero},
		{name: "positive", raw: json.RawMessage(`27`), want: &positive},
		{name: "old response without requests"},
		{name: "null", raw: json.RawMessage(`null`)},
		{name: "quoted zero", raw: json.RawMessage(`"0"`)},
		{name: "false", raw: json.RawMessage(`false`)},
		{name: "negative", raw: json.RawMessage(`-1`)},
		{name: "fraction", raw: json.RawMessage(`0.25`)},
		{name: "fraction rounded to zero by float64", raw: json.RawMessage(`1e-400`)},
		{name: "integer overflow", raw: json.RawMessage(`9223372036854775808`)},
		{name: "float overflow", raw: json.RawMessage(`1e400`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := groupStatsRow(7, "分组七", 10.5, 20.25)
			if tc.raw != nil {
				row["requests"] = tc.raw
			}
			calls := 0
			service := stageAMutationService(func(req *http.Request) (*http.Response, error) {
				calls++
				return stageAMutationResponse(req, 200, groupStatsPayload(day, day, row))
			})
			stats, err := service.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), "141", day, day)
			if err != nil || calls != 1 || len(stats) != 1 || stats[0].ActualCost != 10.5 || stats[0].StandardCost != 20.25 {
				t.Fatalf("stats=%+v err=%v calls=%d", stats, err, calls)
			}
			got := stats[0].Requests
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("requests=%v want %v", got, tc.want)
			}
		})
	}
}

func TestAccountGroupStatsOnlySelectedRequestFieldsMayOverflow(t *testing.T) {
	const day = "2026-12-06"
	const group = `{"group_id":7e0,"actual_cost":3,"cost":5,"requests":1e400}`
	cases := []struct {
		name    string
		body    string
		wantKey string
	}{
		{name: "nested groups", body: `{"data":{"groups":[` + group + `]}}`},
		{name: "data array", body: `{"data":[` + group + `]}`},
		{name: "top-level groups", body: `{"groups":[` + group + `]}`},
		{name: "business failure with optional overflow", body: `{"success":false,"message":"原业务原因","groups":[` + group + `]}`, wantKey: ErrorRequest},
		{name: "unselected groups", body: `{"groups":[` + group + `],"data":[]}`, wantKey: ErrorInvalidResponse},
		{name: "top-level requests", body: `{"requests":1e400,"groups":[` + group + `]}`, wantKey: ErrorInvalidResponse},
		{name: "nested requests outside group row", body: `{"groups":[{"group_id":7,"actual_cost":3,"cost":5,"meta":{"requests":1e400}}]}`, wantKey: ErrorInvalidResponse},
		{name: "overwritten ordinary number", body: `{"groups":[{"group_id":7,"actual_cost":1e400,"actual_cost":3,"cost":5,"requests":1e400}]}`, wantKey: ErrorInvalidResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := stageAMutationService(func(req *http.Request) (*http.Response, error) {
				return stageAMutationResponse(req, 200, json.RawMessage(tc.body))
			})
			stats, err := service.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), "141", day, day)
			if tc.wantKey == "" {
				if err != nil || len(stats) != 1 || stats[0].GroupID != "7" ||
					stats[0].ActualCost != 3 || stats[0].StandardCost != 5 || stats[0].Requests != nil {
					t.Fatalf("stats=%+v err=%v", stats, err)
				}
				return
			}
			var failure *RequestError
			if !errors.As(err, &failure) || failure.MessageKey != tc.wantKey || failure.StatusCode != http.StatusOK {
				t.Fatalf("want %s and status 200, got %+v", tc.wantKey, err)
			}
			if tc.wantKey == ErrorRequest && failure.UpstreamMessage != "原业务原因" {
				t.Fatalf("business message=%q", failure.UpstreamMessage)
			}
		})
	}
}

func TestAccountGroupStatsOptionalRequestsUsesLastDuplicateValue(t *testing.T) {
	const day = "2026-12-06"
	service := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		return stageAMutationResponse(req, 200, json.RawMessage(`{
			"groups": [{"group_id": 7, "actual_cost": 3, "cost": 5, "requests": 1e400, "requests": null}]
		}`))
	})
	stats, err := service.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), "141", day, day)
	if err != nil || len(stats) != 1 || stats[0].ActualCost != 3 || stats[0].StandardCost != 5 || stats[0].Requests != nil {
		t.Fatalf("want preserved amounts and unknown request count, got %+v, %v", stats, err)
	}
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

func TestAccountGroupStatsRejectsInvalidResponses(t *testing.T) {
	overflow := groupStatsRow(1, "分组一", json.RawMessage(`1e400`), 5)
	overflow["actualCost"] = 3
	overflow["requests"] = 0
	cases := map[string]map[string]any{
		"缺少 cost":        groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(1, "a", 1, nil)),
		"缺少 actual_cost": groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(1, "a", nil, 1)),
		"负数":             groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(1, "a", -1, 1)),
		"不是数字":           groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(1, "a", "abc", 1)),
		"首个金额溢出且备用字段有效": groupStatsPayload("2026-12-06", "2026-12-06", overflow),
		"group_id 重复":   groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(1, "a", 1, 1), groupStatsRow(1, "b", 1, 1)),
		"group_id 缺失":   groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(nil, "a", 1, 1)),
		"group_id 为负":   groupStatsPayload("2026-12-06", "2026-12-06", groupStatsRow(-3, "a", 1, 1)),
		"开始日期不一致":       groupStatsPayload("2026-12-05", "2026-12-06", groupStatsRow(1, "a", 1, 1)),
		"结束日期不一致":       groupStatsPayload("2026-12-06", "2026-12-07", groupStatsRow(1, "a", 1, 1)),
		"没有 groups":     {"data": map[string]any{"start_date": "2026-12-06"}},
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
				return stageAMutationResponse(req, 200, payload)
			})
			_, err := s.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), "141", "2026-12-06", "2026-12-06")
			var requestErr *RequestError
			if !errors.As(err, &requestErr) || requestErr.MessageKey != ErrorInvalidResponse {
				t.Fatalf("want invalid response, got %v", err)
			}
		})
	}
}

func TestAccountGroupStatsInvalidAccountIDNeverSends(t *testing.T) {
	for _, id := range []string{"0", "-1", "abc", "", " ", "1.5"} {
		t.Run("id="+id, func(t *testing.T) {
			calls := 0
			s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected transport")
			})
			_, err := s.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), id, "2026-12-06", "2026-12-06")
			var requestErr *RequestError
			if !errors.As(err, &requestErr) || requestErr.MessageKey != ErrorRequest || calls != 0 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestAccountGroupStatsRequiresSub2APISession(t *testing.T) {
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

func TestAccountGroupStatsUnauthorizedResponse(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		return stageAMutationResponse(req, 401, map[string]any{"message": "unauthorized"})
	})
	_, err := s.FetchSub2APIAccountGroupStats(context.Background(), groupStatsSession(), "141", "2026-12-06", "2026-12-06")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.MessageKey != ErrorAuth {
		t.Fatalf("want auth error, got %v", err)
	}
}

func TestAccountGroupStatsHonorsCancellation(t *testing.T) {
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
	_, err := s.FetchSub2APIAccountGroupStats(ctx, groupStatsSession(), "141", "2026-12-06", "2026-12-06")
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
func TestAccountGroupStatsBodyReadTimeoutReturnsContextError(t *testing.T) {
	s := stageAMutationService(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: blockingBody{ctx: req.Context()}, Request: req}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.FetchSub2APIAccountGroupStats(ctx, groupStatsSession(), "141", "2026-12-06", "2026-12-06")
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
	_, err := s.FetchSub2APIAccountGroupStats(context.Background(), session, "141", "2026-12-06", "2026-12-06")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("应返回 RequestError：%v", err)
	}
	if strings.Contains(requestErr.UpstreamMessage, "demo-pw72") || !strings.Contains(requestErr.UpstreamMessage, "入口认证失败") {
		t.Fatalf("站点地址里的密码泄露，或标记前的原话丢了：%q", requestErr.UpstreamMessage)
	}
}
