package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func TestUpstream100OfficialBetaDocumentationAddresses(t *testing.T) {
	for _, tc := range []struct {
		address string
		pass    bool
	}{
		{"platform.claude.com/docs", true},
		{"docs.claude.com", true},
		{"docs.anthropic.com.", true},
		{"<https://platform.claude.com/docs>.", true},
		{"<https://platform.claude.com/docs>。", true},
		{"(\"https://platform.claude.com/docs?from=https://example.test\").", true},
		{"<https://platform.claude.com/docs/en/api?lang=en>", true},
		{"\"https://docs.claude.com/en/api\"", true},
		{"<(https://docs.anthropic.com/en/api)>", true},
		{"<https://docs.claude.com>", true},
		{"'platform.claude.com/docs/en/api'", true},
		{"<docs.anthropic.com>", true},
		{"\"docs.claude.com/en/api?from=https://example.test\"", true},
		{"<docs.anthropic.com/docs?from=https://example.test>", true},
		{"platform.claude.com/docs?from=https://example.test", true},
		{"example.net/help?next=https://docs.claude.com", false},
		{"https://platform.claude.com/docs-other", false},
		{"https://platform.claude.com/docs/..", false},
		{"https://platform.claude.com/docs/../", false},
		{"<https://platform.claude.com/docs/..>", false},
		{"<https://platform.claude.com/docs/../>.", false},
		{"<https://platform.claude.com/docs/..>。", false},
		{"(\"https://platform.claude.com/docs/..\").", false},
		{"\"https://platform.claude.com/docs/../\"", false},
		{"<https://platform.claude.com/docs.>", false},
		{"<https://platform.claude.com/docs/%2e%2e>", false},
		{"https://platform.claude.com/docs/../signin", false},
		{"https://docs.claude.com.example.test", false},
		{"https://fake-docs.claude.com", false},
		{"https://docs.anthropic.com@example.test", false},
		{"https://example.test@docs.claude.com", false},
		{"https://example.test/help/(docs.claude.com)", false},
		{"https://example.test/a?url=https://docs.claude.com", false},
		{"https://example.test/a?url=<https://docs.claude.com>", false},
		{"https://example.test/a?url=\"https://docs.claude.com\"", false},
		{"[redacted]", false},
		{"no documentation URL here", false},
	} {
		t.Run(tc.address, func(t *testing.T) {
			key := "fixture-redaction-secret"
			g := Client{BaseURL: "https://fixture.invalid", Key: key, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("anthropic-beta") != "invalid-beta-flag-9999" {
					t.Error("invalid beta was not sent")
				}
				body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": "See " + tc.address + " before retrying. " + key}})
				return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			})}}
			got := g.betaDocs(t.Context(), "claude-haiku-5-5", 10).check
			if got.Pass != tc.pass || got.Status != 400 || strings.Contains(got.Detail, key) || strings.Contains(got.Detail, "example.test") || strings.Contains(got.Detail, "example.net") {
				t.Errorf("unexpected documentation result: %+v", got)
			}
		})
	}
}

func TestRedactSecretRecognizesNestedJSONEscapes(t *testing.T) {
	const key = "fixture/route"
	for _, tc := range []struct {
		input, want string
	}{
		{`fixture/route`, "[密钥已隐藏]"},
		{`fixture\/route`, "[密钥已隐藏]"},
		{`\u0066ixture\u002Froute`, "[密钥已隐藏]"},
		{`fixture\\/route`, "[密钥已隐藏]"},
		{`fixture\\\\/route`, "[密钥已隐藏]"},
		{`path \/v1\/messages not found`, `path \/v1\/messages not found`},
	} {
		if got := RedactSecret(tc.input, key); got != tc.want {
			t.Error("diagnostic did not mask a synthetic credential or preserve unrelated escapes")
		}
	}
}

func TestUpstream100StrictErrorsDecodeAndRedactBeforeClipping(t *testing.T) {
	key := `fixture-"route\token`
	escaped, _ := json.Marshal(key)
	escapedKey := string(escaped[1 : len(escaped)-1])
	clientFor := func(status int, body string) Client {
		return Client{BaseURL: "https://fixture.invalid", Key: key, HTTP: &http.Client{Transport: aliasTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
	}
	assertSafe := func(detail, reason string) {
		t.Helper()
		if !strings.Contains(detail, reason) || strings.Contains(detail, key) || strings.Contains(detail, escapedKey) || strings.Contains(detail, `"debug"`) {
			t.Error("strict error lost its safe reason or exposed untrusted response fields")
		}
	}

	known, _ := json.Marshal(map[string]any{"error": map[string]string{"message": "upstream rejected this request " + key}, "debug": key})
	topLevel, _ := json.Marshal(map[string]string{"message": "上游明确拒绝 " + key + " " + escapedKey, "debug": key})
	noMessage, _ := json.Marshal(map[string]string{"debug": key})
	malformed := `{"debug":` + string(escaped)
	user := []any{map[string]any{"role": "user", "content": "reply OK"}}
	c := clientFor(401, string(known))
	assertSafe(c.zeroMaxTokens(t.Context(), "claude-haiku-5-5", user, 10).check.Detail, "upstream rejected this request")
	for _, response := range []string{string(noMessage), malformed} {
		c = clientFor(400, response)
		assertSafe(c.betaDocs(t.Context(), "claude-haiku-5-5", 10).check.Detail, "文档")
		c = clientFor(401, response)
		assertSafe(c.zeroMaxTokens(t.Context(), "claude-haiku-5-5", user, 10).check.Detail, "上游")
	}
	c = clientFor(400, string(topLevel))
	assertSafe(c.betaDocs(t.Context(), "claude-haiku-5-5", 10).check.Detail, "上游明确拒绝")
	assertSafe(errorLanguage([]string{string(topLevel)}, key).Detail, "上游明确拒绝")
	boundary, _ := json.Marshal(map[string]string{"message": "known reason " + strings.Repeat("x", 130) + " " + escapedKey})
	c = clientFor(400, string(boundary))
	detail := c.betaDocs(t.Context(), "claude-haiku-5-5", 10).check.Detail
	if !strings.Contains(detail, "known reason") || strings.Contains(detail, "fixture-") {
		t.Error("clipping broke the credential redaction boundary")
	}
	c = clientFor(400, "[redacted]")
	assertSafe(c.betaDocs(t.Context(), "claude-haiku-5-5", 10).check.Detail, "域名被打码")
	c = clientFor(400, `"<https://docs.claude.com>"`)
	if !c.betaDocs(t.Context(), "claude-haiku-5-5", 10).check.Pass {
		t.Error("quoted official address lost its legacy plain-message support")
	}
}

func TestUpstream100StrictErrorsPreserveReadablePlainReasons(t *testing.T) {
	const reason = "Upstream route policy rejected max output."
	quoted, _ := json.Marshal(reason)
	for _, raw := range []string{reason, string(quoted), `{"broken":"` + reason} {
		c := Client{BaseURL: "https://fixture.invalid", Key: "max", HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
			status := 401
			if r.Header.Get("anthropic-beta") != "" {
				status = 400
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(raw))}, nil
		})}}
		spec := strictSpec{name: "fixture", body: map[string]any{"model": "fixture"}}
		details := []string{
			c.betaDocs(t.Context(), "claude-haiku-5-5", 10).check.Detail,
			c.strictStatus(t.Context(), spec, 10).check.Detail,
		}
		for _, detail := range details {
			if strings.Contains(detail, "max") || strings.Contains(detail, `"broken"`) {
				t.Error("protocol detail exposed a key or malformed JSON")
			}
			if strings.HasPrefix(raw, "{") {
				if strings.Contains(detail, "Upstream route policy") || !strings.Contains(detail, "请核查") {
					t.Error("malformed JSON did not use the safe diagnostic")
				}
			} else if !strings.Contains(detail, "Upstream route policy rejected [密钥已隐藏] output.") {
				t.Error("readable plain-text cause was discarded")
			}
		}
	}
}

func TestUpstream100StrictErrorMessageClassification(t *testing.T) {
	const cause = "Upstream policy rejected max output."
	const bom = " \t\uFEFF \n"
	const escapedKey = `fixture-"route\token`
	quoted, _ := json.Marshal(cause)
	quotedSecret, _ := json.Marshal(escapedKey)
	escaped := string(quotedSecret[1 : len(quotedSecret)-1])
	quotedWithKey, _ := json.Marshal(cause + " " + escaped)
	quotedMarker, _ := json.Marshal("[redacted] do not expose source metadata")
	for _, tc := range []struct{ name, body, want string }{
		{"plain", cause, cause},
		{"quoted", string(quoted), cause},
		{"quoted with reversible key", string(quotedWithKey), cause + " " + escaped},
		{"nested message", `{"error":{"message":"` + cause + `"}}`, cause},
		{"top-level message", `{"message":"` + cause + `"}`, cause},
		{"null", "null", ""},
		{"true", "true", ""},
		{"false", "false", ""},
		{"integer", "42", ""},
		{"negative integer", "-42", ""},
		{"decimal", "0.5", ""},
		{"exponent", "-1e9999", ""},
		{"object without message", `{"debug":"do not expose"}`, ""},
		{"array", `["do not expose"]`, ""},
		{"malformed object", `{"message":"do not expose"`, ""},
		{"malformed array", `["do not expose"`, ""},
		{"malformed quote", `"do not expose`, ""},
		{"not UTF-8", "\xff\xfe", ""},
		{"not UTF-8 in nested message", `{"error":{"message":"do not expose ` + "\xff" + `"}}`, ""},
		{"not UTF-8 in top-level message", `{"message":"do not expose ` + "\xfe" + `"}`, ""},
		{"BOM before object", bom + `{"debug":"do not expose"}`, ""},
		{"BOM before message", bom + `{"message":"` + cause + `"}`, cause},
		{"BOM before array", bom + `["do not expose"]`, ""},
		{"BOM before malformed object", bom + `{"debug":"do not expose"`, ""},
		{"BOM before malformed array", bom + `["do not expose"`, ""},
		{"BOM before broken quote", bom + `"do not expose`, ""},
		{"BOM before null", bom + "null", ""},
		{"BOM before plain", bom + cause, cause},
		{"BOM before quoted", bom + string(quoted), cause},
		{"redacted prefix", "[redacted] do not expose source metadata", "[redacted]"},
		{"redacted prefix after BOM", bom + "[REDACTED] do not expose source metadata", "[redacted]"},
		{"redacted prefix in quoted string", string(quotedMarker), "[redacted]"},
		{"redacted prefix in nested message", `{"error":{"message":"[redacted] do not expose"}}`, "[redacted]"},
		{"redacted prefix in top-level message", `{"message":" [REDACTED] do not expose"}`, "[redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: aliasTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}}
			probe, err := c.strictPost(t.Context(), map[string]any{"model": "fixture"}, "", 10)
			if err != nil {
				t.Fatal(err)
			}
			if got := probe.errorMessage(); got != tc.want {
				t.Errorf("error message classification = %q, want %q", got, tc.want)
			}
			detail := probe.errorDetail("max", 160)
			if tc.want == "" && !strings.Contains(detail, "上游未提供可读取的错误说明") {
				t.Error("unrecognized diagnostic did not use the safe fallback")
			}
			if strings.Contains(detail, "do not expose") || strings.Contains(detail, "max") {
				t.Error("diagnostic exposed an unrecognized body")
			}
			if detail := probe.errorDetail(escapedKey, 160); strings.Contains(detail, escapedKey) || strings.Contains(detail, escaped) {
				t.Error("diagnostic exposed reversible credential text")
			}
		})
	}
}

func TestUpstream100StrictZeroOutput(t *testing.T) {
	for _, tc := range []struct {
		name, body              string
		status                  int
		pass, skip, interrupted bool
	}{
		{"old rejection", `{"error":{"message":"invalid value"}}`, 400, true, false, false},
		{"canonical", `{"content":[],"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":0}}`, 200, true, false, false},
		{"nonempty max_tokens", `{"content":[{"type":"text","text":"fixture-redaction-secret"}],"stop_reason":"max_tokens"}`, 200, false, false, false},
		{"wrong reason", `{"content":[],"stop_reason":"end_turn"}`, 200, false, false, false},
		{"missing array", `{"stop_reason":"max_tokens"}`, 200, false, true, false},
		{"null array", `{"content":null,"stop_reason":"max_tokens"}`, 200, false, true, false},
		{"wrong array type", `{"content":{},"stop_reason":"max_tokens"}`, 200, false, true, false},
		{"missing reason", `{"content":[]}`, 200, false, true, false},
		{"error envelope", `{"type":"error","error":{"message":"reason from fixture-redaction-secret"},"content":[],"stop_reason":"max_tokens"}`, 200, false, true, false},
		{"escaped error type", `{"type":"\u0065rror","content":[],"stop_reason":"max_tokens"}`, 200, false, true, false},
		{"broken JSON", `{"content":[],"stop_reason":"max_tokens"`, 200, false, true, false},
		{"interrupted", `{"content":[],"stop_reason":"max_tokens"}`, 200, false, true, true},
		{"unavailable", `{"error":{"message":"busy"}}`, 503, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "fixture-redaction-secret"
			g := Client{BaseURL: "https://fixture.invalid", Key: key, HTTP: &http.Client{Transport: aliasTransport(func(r *http.Request) (*http.Response, error) {
				var request map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					return nil, err
				}
				if string(request["max_tokens"]) != "0" {
					return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"other probe"}}`))}, nil
				}
				var body io.Reader = strings.NewReader(tc.body)
				if tc.interrupted {
					body = io.MultiReader(body, iotest.ErrReader(errors.New(key)))
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(body)}, nil
			})}}
			for _, got := range g.ProbeStrictness(t.Context(), "claude-haiku-5-5", 10) {
				if got.Name != "zero_max_tokens" {
					continue
				}
				if got.Pass != tc.pass || got.Skipped != tc.skip || strings.Contains(got.Detail, key) {
					t.Errorf("unexpected zero-output result: %+v", got)
				}
				return
			}
			t.Fatal("zero-output probe omitted")
		})
	}
}

func TestUpstream100ZeroOutputChecksHTTPBodyEncoding(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		pass, skip bool
	}{
		{"invalid UTF-8 in type", `{"type":"` + "\xff" + `","content":[],"stop_reason":"max_tokens"}`, 200, false, true},
		{"invalid UTF-8 outside decision fields", `{"type":"message","id":"` + "\xfe" + `","content":[],"stop_reason":"max_tokens"}`, 200, false, true},
		{"valid UTF-8", `{"type":"message","id":"合成回包","content":[],"stop_reason":"max_tokens"}`, 200, true, false},
		{"old rejection with invalid UTF-8", `{"error":{"message":"invalid value ` + "\xff" + `"}}`, 400, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := aliasTransport(func(r *http.Request) (*http.Response, error) {
				var request struct {
					MaxTokens *int `json:"max_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.MaxTokens == nil || *request.MaxTokens != 0 {
					return nil, errors.New("zero-output probe did not send max_tokens=0")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			client := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: transport}}
			user := []any{map[string]any{"role": "user", "content": "reply OK"}}
			got := client.zeroMaxTokens(t.Context(), "claude-haiku-5-5", user, 10).check
			if got.Status != tc.status || got.Pass != tc.pass || got.Skipped != tc.skip {
				t.Fatalf("unexpected zero-output result: %+v", got)
			}
			if tc.skip && (!strings.Contains(got.Detail, "UTF-8") || strings.ContainsRune(got.Detail, '\uFFFD')) {
				t.Errorf("encoding failure did not use a safe diagnostic: %q", got.Detail)
			}
		})
	}
}

func TestUpstream100RawThinkingEvidenceUsesClosedVisibleBlocks(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"message_start","message":{"type":"message","usage":{"input_tokens":4}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"あ"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"想🙂"}}`,
		`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"missing index"}}`,
		`{"type":"content_block_delta","index":7,"delta":{"type":"thinking_delta","thinking":"wrong index"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"not counted"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"after close"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","thinking":"redacted"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"redacted delta"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"thinking_delta","thinking":"text delta"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"thinking","thinking":"no close"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"thinking_delta","thinking":"unclosed"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8}}`,
	}, "\n\ndata: ")
	stream = "data: " + stream + "\n\n"
	for _, tc := range []struct {
		name, contentType, body, answer string
		wantLen                         int
		wantError                       bool
	}{
		{"SSE", "text/event-stream", stream + "data: {\"type\":\"message_stop\"}\n\n", "想🙂missing indexwrong indexafter closeredacted deltatext deltaunclosed", 3, false},
		{"incomplete SSE", "text/event-stream", stream, "", 0, true},
		{"JSON", "application/json", `{"content":[{"type":"thinking","thinking":"あ想🙂"},{"type":"redacted_thinking","thinking":"ignored"},{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":8}}`, "ok", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := Client{BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: aliasTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.contentType}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}}
			got, err := g.PostMessagesRaw(t.Context(), map[string]any{"model": "claude-haiku-5-5"}, "", 10)
			if (err != nil) != tc.wantError || got.ThinkingLen != tc.wantLen || got.Answer != tc.answer {
				t.Fatalf("raw Messages length/answer changed: %+v, err=%v", got, err)
			}
		})
	}
}
