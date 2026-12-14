package capability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

const deepSeekSearchQuery = "DeepSeek V4 模型 发布"

type deepSeekSearchResponse struct {
	Results []gateway.NativeSearchResult `json:"results"`
}

// DeepSeekSearch exercises the documented raw Search endpoint
// POST /v1/tools/search. It validates the JSON result structure rather than
// trusting a model's claim that it can search.
func DeepSeekSearch(ctx context.Context, c gateway.Client, timeout int) (Result, error) {
	return DeepSeekSearchWithQuery(ctx, c, timeout, deepSeekSearchQuery)
}
func DeepSeekSearchWithQuery(ctx context.Context, c gateway.Client, timeout int, query string) (Result, error) {
	endpoint, err := deepSeekSearchEndpoint(c.BaseURL)
	if err != nil {
		return Result{}, err
	}
	body, err := json.Marshal(map[string]any{
		"query":        query,
		"count":        3,
		"need_content": false,
	})
	if err != nil {
		return Result{}, err
	}
	limit := timeout
	if limit <= 0 || limit > 30 {
		limit = 30
	}
	ctx = gateway.WithLogicalRequest(ctx)
	result, requestErr := gateway.RetryRawRequest(ctx, true, func(ctx context.Context) (Result, int, error) {
		return deepSeekSearchOnce(ctx, c, endpoint, body, limit)
	}, func(result Result) string { return result.Reason })
	if gateway.UsesHubV14RetryPolicy(ctx) && requestErr != nil && result.Protocol != "" {
		result.Reason = requestErr.Error()
	}
	if result.Protocol == "" {
		if !errors.Is(requestErr, gateway.ErrLogicalAttempts) {
			return result, requestErr
		}
		result = Result{Status: "unknown", Protocol: "deepseek_search", Reason: requestErr.Error()}
		switch ctx.Err() {
		case context.Canceled:
			result.Reason = "检测已取消，未继续发送 Search 请求。"
		case context.DeadlineExceeded:
			result.Reason = "检测已达到时限，未继续发送 Search 请求。"
		}
	}
	if gateway.UsesLogicalRetryPolicy(ctx) {
		result.Attempts = gateway.LogicalRequestAttempts(ctx)
	}
	return result, nil
}

func deepSeekSearchOnce(ctx context.Context, c gateway.Client, endpoint string, body []byte, limit int) (Result, int, error) {
	r := Result{Status: "unknown", Protocol: "deepseek_search", Attempts: 1}
	logical := gateway.UsesLogicalRetryPolicy(ctx)
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(limit)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{}, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	if c.UseV15ProbeRules && strings.TrimSpace(c.UA) != "" {
		req.Header.Set("User-Agent", c.UA)
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		r.Reason = "Search 接口暂时不可用（网络错误）。"
		if logical {
			r.Reason = "Search 请求未完成：" + gateway.UpstreamErrorDetail(err.Error(), c.Key) + "。请核对失败原因后补测。"
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && gateway.LogicalRequestAttempts(ctx) == 0 {
				r.Reason = "等待 Search 请求机会超时，未发起请求。请稍后补测。"
			}
		}
		if gateway.UsesHubV15RetryPolicy(ctx) {
			return r, 0, gateway.RedactRequestError(err, c.Key)
		}
		return r, 0, err
	}
	defer resp.Body.Close()
	if c.Usage != nil {
		c.Usage.Record(0, 0, 0, 0)
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if upstreamErr := gateway.ObserveResponseError(ctx, resp.StatusCode, raw, "search", c.Key); upstreamErr != nil && readErr == nil {
		r.Reason = "原生 Search 未取得结果。" + upstreamErr.Error()
		return r, resp.StatusCode, upstreamErr
	}
	if gateway.UsesHubV15RetryPolicy(ctx) {
		readErr = gateway.RedactRequestError(readErr, c.Key)
	}
	inspectRejection := resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode >= 400 && !gateway.PermanentRequestError(resp.StatusCode)
	if logical && readErr == nil && inspectRejection {
		if upstreamErr := gateway.UpstreamResponseError(resp.StatusCode, raw, c.Key, "search"); upstreamErr != nil {
			r.Reason = "原生 Search 未取得结果。" + upstreamErr.Error()
			return r, resp.StatusCode, upstreamErr
		}
	}
	if logical && resp.StatusCode != http.StatusOK {
		return deepSeekSearchHTTPFailure(r, resp.StatusCode, raw, c.Key), resp.StatusCode, readErr
	}
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		r.Status = "unsupported"
		r.Reason = "当前网关未提供 /v1/tools/search。"
		return r, resp.StatusCode, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		fail := false
		r.Status = "fail"
		r.Pass = &fail
		r.Reason = fmt.Sprintf("Search 接口鉴权失败（HTTP %d）。", resp.StatusCode)
		return r, resp.StatusCode, nil
	case http.StatusTooManyRequests:
		r.Reason = "Search 接口暂时受限（HTTP 429）。"
		return r, resp.StatusCode, nil
	}
	if resp.StatusCode >= 500 {
		r.Reason = fmt.Sprintf("Search 接口暂时不可用（HTTP %d）。", resp.StatusCode)
		return r, resp.StatusCode, nil
	}
	if resp.StatusCode != http.StatusOK {
		fail := false
		r.Status = "fail"
		r.Pass = &fail
		r.Reason = fmt.Sprintf("Search 接口返回 HTTP %d。", resp.StatusCode)
		return r, resp.StatusCode, nil
	}
	if readErr != nil {
		if logical {
			r.Reason = "Search 响应读取中断：" + gateway.UpstreamErrorDetail(readErr.Error(), c.Key) + "。请核对上游响应后补测。"
			return r, resp.StatusCode, readErr
		}
		fail := false
		r.Status = "fail"
		r.Pass = &fail
		r.Reason = "Search 接口响应读取失败。"
		return r, resp.StatusCode, nil
	}
	var parsed deepSeekSearchResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if logical && (!json.Valid(raw) || gateway.UsesHubV15RetryPolicy(ctx)) {
			r.Reason = "Search 返回的 JSON 无法完整解析：" + gateway.UpstreamErrorDetail(err.Error(), c.Key) + "。请核对上游响应后补测。"
			return r, resp.StatusCode, err
		}
		fail := false
		r.Status = "fail"
		r.Pass = &fail
		r.Reason = "Search 接口返回了无法解析的 JSON。"
		if logical {
			r.Reason = "Search 返回的搜索结果字段格式有误。请核对上游接口的响应格式后补测。"
		}
		return r, resp.StatusCode, nil
	}
	sources := make([]string, 0, 3)
	titles := make([]string, 0, 3)
	valid := 0
	topScore := 0.0
	for _, item := range parsed.Results {
		if item.RerankScore > topScore {
			topScore = item.RerankScore
		}
		if !item.Usable() {
			continue
		}
		valid++
		if len(sources) < 3 {
			sources = append(sources, item.URL)
			titles = append(titles, item.Title)
		}
	}
	pass := valid > 0
	r.Pass = &pass
	r.Evidence = map[string]any{
		"endpoint":     "/v1/tools/search",
		"query":        deepSeekSearchQuery,
		"result_count": len(parsed.Results),
		"valid_count":  valid,
		"top_score":    topScore,
		"sources":      sources,
		"titles":       titles,
	}
	if pass {
		r.Status = "pass"
		r.Reason = fmt.Sprintf("DeepSeek Search API 返回 %d 条有效结果，含标题、摘要和来源链接。", valid)
	} else {
		r.Status = "fail"
		r.Reason = "Search 接口返回 200，但没有有效的标题/摘要/来源结果。"
	}
	return r, resp.StatusCode, nil
}

func deepSeekSearchHTTPFailure(r Result, code int, raw []byte, key string) Result {
	var summary string
	switch code {
	case http.StatusNotFound:
		summary = "上游未找到已选用的原生 Search 接口 /v1/tools/search"
	case http.StatusMethodNotAllowed:
		r.Status = "unsupported"
		summary = "上游不接受原生 Search 接口的 POST 请求"
	case http.StatusUnauthorized:
		r.Status = "fail"
		summary = "上游拒绝了 Search 请求的鉴权，请核对 API 密钥"
	case http.StatusForbidden:
		r.Status = "fail"
		summary = "上游拒绝了 Search 请求"
	case http.StatusRequestTimeout:
		summary = "上游等待 Search 请求超时"
	case http.StatusConflict:
		summary = "上游报告 Search 请求冲突"
	case http.StatusTooEarly:
		summary = "上游暂时无法处理 Search 请求"
	case http.StatusTooManyRequests:
		summary = "Search 接口暂时受限"
	default:
		if code >= 500 {
			summary = "Search 上游服务暂时不可用"
		} else {
			r.Status = "fail"
			summary = "上游未提供有效的 Search 响应"
		}
	}
	if r.Status == "fail" {
		fail := false
		r.Pass = &fail
	}
	r.Reason = fmt.Sprintf("%s（HTTP %d）。%s", summary, code, gateway.UpstreamResponseDetail(raw, key))
	return r
}

func deepSeekSearchEndpoint(base string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid base url")
	}
	for _, suffix := range []string{"/chat/completions", "/messages", "/responses", "/models", "/tools/search", "/tools/fetch"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimRight(strings.TrimSuffix(base, suffix), "/")
			break
		}
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/tools/search", nil
	}
	return base + "/v1/tools/search", nil
}
