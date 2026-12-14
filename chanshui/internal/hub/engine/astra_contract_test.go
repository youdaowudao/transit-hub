package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
	"github.com/kiss-kedaya/chanshui/internal/integrity"
	"github.com/kiss-kedaya/chanshui/internal/knowledge"
)

const astraV15 = "2026-12-13-v15-hub"
const astraModel = "gpt-6.3-astra"

func TestAstraCatalogAndBank(t *testing.T) {
	if !knowledge.ReviewModel(astraModel) || !knowledge.ReviewModel("openai/"+astraModel) {
		t.Error("6.3 is missing from date comparisons")
	}
	if _, ok := knowledge.GroupForModel(astraModel); ok {
		t.Error("a model-specific knowledge group was added")
	}
	var events, iq int
	for _, q := range questions.Presets() {
		switch q.Kind {
		case "knowledge":
			events++
		case "iq":
			iq++
		}
	}
	if events != 40 || iq != 10 {
		t.Fatalf("unexpected expansion of the question bank: %d %d", events, iq)
	}
	if q, ok := questions.Preset("Q10"); !ok || q.Judge.Type != questions.ModelIdentityJudge || !questions.AppliesToModel(q, astraModel) {
		t.Error("existing identity check was lost")
	}
	v, _ := questions.Preset("vision")
	pic, e := questions.Generate(v, 77)
	if e != nil || !slices.Contains(pic.Tags, "版式:v2-20bar-sum") || len(pic.Image) == 0 {
		t.Errorf("default chart does not use the new 20-bar layout: %v %v", pic.Tags, e)
	}
	b, e := fingerprint.LoadBank()
	if e != nil {
		t.Fatal(e)
	}
	if b.Source["repository"] != "Ikaleio/dubias" || b.Source["commit"] != "dbd87fdc57e20a7f4409e54f24009154968ee680" || len(b.Numeric.Models) != 84 || len(b.Behavioral.Models) != 34 || b.NumericModel(astraModel) == nil || b.NumericModel("gpt-6.2-astra") == nil {
		t.Errorf("missing pinned direct Dubias data or original behavior snapshot: %v %d/%d", b.Source, len(b.Numeric.Models), len(b.Behavioral.Models))
	}
	for _, m := range b.Numeric.Models {
		if got := integrity.ModelFamily(m.ID); got != integrity.FingerprintFamily(m.Family) {
			t.Errorf("%s: model family %q disagrees with the numeric bank %q", m.ID, got, m.Family)
		}
	}
	if !api.SupportsHubScoringVersion(astraV15) || !api.SupportsHubScoringVersion(api.HubScoringVersionV14) || !api.SupportsSingleAskVersion("5322846049ec9c41f93c42f069223a2b73a85281") || api.UpstreamVersion != "e24ff8b01c1aa16863575766c8fceb5e36c8406e" {
		t.Error("new or existing report version unavailable")
	}
}

func astraReport(t *testing.T, protocol string, conversation bool, selected ...string) (*store.Store, store.Owner, string, Credential) {
	t.Helper()
	s, e := store.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	o := store.Owner{UserID: "test-user", WorkspaceID: "astra-contract"}
	cfg, e := s.Settings(t.Context(), o)
	if e != nil {
		t.Fatal(e)
	}
	cfg.Protocol, cfg.Retries = protocol, 0
	if _, e = s.SaveSettings(t.Context(), o, cfg); e != nil {
		t.Fatal(e)
	}
	id := strings.Repeat("f", 32)
	c := Credential{BaseURL: "https://fixture.invalid", Key: "synthetic-astra-fixture", Protocol: protocol}
	_, e = s.CreateReport(t.Context(), o, store.CreateRequest{Conversation: &conversation, ReportID: id, TargetID: "1", Model: astraModel, SelectedQuestionIDs: selected, Target: store.Target{AccountID: "1", BaseURL: c.BaseURL, Protocol: protocol}})
	if e != nil {
		t.Fatal(e)
	}
	return s, o, id, c
}

func TestAstraExplicitResponsesMissingEndpoint(t *testing.T) {
	for _, code := range []int{404, 405} {
		t.Run(fmt.Sprint(code), withRetryClock(func(t *testing.T) {
			s, o, id, c := astraReport(t, "openai", false, "gpt_official")
			var calls atomic.Int32
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				if req.URL.Path != "/v1/responses" {
					t.Errorf("sent a different protocol: %s", req.URL.Path)
				}
				return upstreamFixtureResponse(req, code, "application/json", `{"error":{"message":"endpoint not available"}}`), nil
			})
			if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			_, summary := readScoringReport(t, s, o, id)
			if calls.Load() != 2 || asMap(summary["verdict"])["scoring_version"] != astraV15 || summary["totalScore"] != float64(0) {
				t.Fatalf("missing endpoint was skipped or extra requests sent: calls=%d score=%v", calls.Load(), summary["totalScore"])
			}
			part := partOf(t, summary, "gpt_official")
			if part["applicable"] != true || part["known"] != true || part["points"] != float64(0) || part["max_points"] != float64(1) {
				t.Errorf("explicit endpoint must be a verified 0/1: %v", part)
			}
		}))
	}
}

func TestAstraConversationNoReferenceInAnyRequest(t *testing.T) {
	s, o, id, c := astraReport(t, "chat", true, "Q2", "Q6")
	var leaks atomic.Int32
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		if strings.Contains(string(body), "评分开始") || strings.Contains(string(body), "标准答案是") || strings.Contains(string(body), "给自己的上一轮回答打分") {
			leaks.Add(1)
		}
		return fixtureResponse(req, "最终答案: 不知道"), nil
	})
	if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	_, m := readScoringReport(t, s, o, id)
	if leaks.Load() != 0 || m["iqScore"] != float64(0) {
		t.Fatalf("conversation sent %d reference answers or changed score %v", leaks.Load(), m["iqScore"])
	}
}

func TestAstraNumericBudget(t *testing.T) {
	withRetryClock(testAstraNumericBudget)(t)
}

func testAstraNumericBudget(t *testing.T) {
	s, o, id, c := astraReport(t, "openai", false, "fingerprint:numeric")
	var count, wrong atomic.Int32
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Max    int `json:"max_output_tokens"`
			Stream bool
		}
		if json.NewDecoder(req.Body).Decode(&body) != nil || body.Max != 16384 || !body.Stream {
			wrong.Add(1)
		}
		count.Add(1)
		return upstreamFixtureResponse(req, 401, "application/json", `{"error":{"message":"invalid api key"}}`), nil
	})
	if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("missing numeric result", err)
	}
	result := asMapValue(page.Items[0].Result)
	if wrong.Load() != 0 || count.Load() != 6 || result["runRequests"] != float64(6) || result["autoRetries"] != float64(3) {
		t.Fatalf("each of three samples must use the same output budget and retry once: requests=%d wrong=%d", count.Load(), wrong.Load())
	}
}

func TestAstraSplitKeepsHubTotalAndSuppressesNetworkNoise(t *testing.T) {
	var defs []questions.Generated
	res := map[string]itemResult{}
	for _, id := range []string{"Q1", "Q2", "Q3", "tools"} {
		q, _ := questions.Preset(id)
		defs = append(defs, questions.Generated{Definition: q})
		res[id] = itemResult{Judgment: questions.Judgment{Status: "known", Earned: points(0)}}
	}
	res["tools"] = itemResult{Judgment: questions.Judgment{Status: "known", Earned: points(1)}, Evidence: map[string]any{"pass": true}}
	for _, failed := range []bool{false, true} {
		if failed {
			for _, k := range []string{"Q1", "Q2"} {
				res[k] = itemResult{Error: "timeout", Judgment: questions.Judgment{Status: "unknown"}}
			}
		}
		m := finishedScores(defs, res, astraModel, astraV15, true)
		v := asMap(m["verdict"])
		ch, cap := asMap(v["channel"]), asMap(v["capability"])
		if ch["score"] != float64(100) || cap["score"] != float64(0) || (cap["low_alert"] == true) == failed || m["totalScore"] != float64(29) {
			t.Errorf("failed=%t: channel=%v capability=%v hub=%v", failed, ch["score"], cap, m["totalScore"])
		}
		m = finishedScores(defs, res, astraModel, astraV15, false)
		v = asMap(m["verdict"])
		if m["totalScore"] != nil || asMap(v["channel"])["score"] != nil || asMap(v["capability"])["score"] != nil {
			t.Error("unfinished report displays final scores")
		}
	}
}

func TestAstraFingerprintDoesNotRewardThinEvidence(t *testing.T) {
	q, _ := questions.Preset("fingerprint:numeric")
	for _, tc := range []struct {
		state, top, basis string
		prob              float64
		want              any
	}{
		{"match", astraModel, "numeric", .95, float64(100)},
		{"unconfirmed", "gpt-6.2-astra", "numeric", .95, float64(0)},
		{"mismatch", "gpt-6.2-astra", "numeric", .9995, float64(0)},
		{"unavailable", astraModel, "behavioral", .99, nil},
	} {
		r := itemResult{Judgment: questions.Judgment{Status: "reference"}, Evidence: map[string]any{"basis": tc.basis, "match_state": tc.state, "top_model": tc.top, "family": "gpt", "used_outputs": 3, "top_prob": tc.prob}}
		m := finishedScores([]questions.Generated{{Definition: q}}, map[string]itemResult{q.ID: r}, astraModel, astraV15, true)
		if m["totalScore"] != tc.want {
			t.Errorf("%s got %v want %v", tc.state, m["totalScore"], tc.want)
		}
	}
}

func TestAstraAllInjectionCallsStreamAndPreserveReference(t *testing.T) {
	s, o, id, c := astraReport(t, "openai", false, "injection")
	var calls, plain atomic.Int32
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		var body struct{ Stream bool }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		n := calls.Add(1)
		if !body.Stream {
			plain.Add(1)
			return upstreamFixtureResponse(req, 429, "application/json", `{"error":{"message":"stream required"}}`), nil
		}
		tokens := int(3481 + n)
		if n == 2 {
			tokens = 4281
		}
		data := fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"object\":\"response\",\"status\":\"completed\",\"usage\":{\"input_tokens\":%d,\"output_tokens\":2,\"input_tokens_details\":{\"cached_tokens\":0}},\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"OK\"}]}]}}\n\n", tokens)
		return upstreamFixtureResponse(req, 200, "text/event-stream", data), nil
	})
	if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	if plain.Load() != 0 || calls.Load() < 4 {
		t.Fatalf("GPT requires streaming for both reference and threshold requests, nonstream=%d calls=%d", plain.Load(), calls.Load())
	}
	page, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("missing injected-prefix evidence", err)
	}
	var x struct {
		Evidence struct {
			Points []struct{ N int }
			Probe  map[string]any `json:"threshold_probe"`
		}
	}
	if err = json.Unmarshal(page.Items[0].Result, &x); err != nil || len(x.Evidence.Points) != 2 || x.Evidence.Points[0].N != 1 || x.Evidence.Points[1].N != 1599 || x.Evidence.Probe == nil {
		t.Errorf("reference was overwritten or missing threshold evidence: %+v / %v", x.Evidence, err)
	}
}
