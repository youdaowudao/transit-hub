package astravideo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type mockTransport func(*http.Request) (*http.Response, error)

func (f mockTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type obj = map[string]any

func client(t *testing.T, handler func(string, []obj, []byte) *http.Response) gateway.Client {
	t.Helper()
	tr := mockTransport(func(req *http.Request) (*http.Response, error) {
		gateway.RecordLogicalAttempt(req.Context())
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var q struct {
			Input    []obj
			Model    string
			Stream   bool
			Store    *bool
			Parallel *bool `json:"parallel_tool_calls"`
			Include  []string
			Tools    []obj
		}
		if err := json.Unmarshal(raw, &q); err != nil {
			t.Fatal(err)
		}
		if req.URL.Path != "/v1/responses" || q.Model != "gpt-6.3-astra" || !q.Stream ||
			q.Store == nil || *q.Store || q.Parallel == nil || *q.Parallel || bytes.Contains(raw, []byte(`"previous_response_id"`)) ||
			len(q.Include) != 1 || q.Include[0] != "reasoning.encrypted_content" ||
			len(q.Tools) != 1 || q.Tools[0]["type"] != "video_read" || q.Tools[0]["execution"] != "client" {
			t.Fatal("unexpected protocol or settings")
		}
		content := q.Input[0]["content"].([]any)
		ref := content[1].(obj)
		id := ref["video_id"].(string)
		if len(content) != 2 || q.Input[0]["role"] != "user" || len(id) != 32 || ref["type"] != "input_video_reference" || ref["execution"] != "client" || content[0].(obj)["type"] != "input_text" {
			t.Fatal("unexpected video reference")
		}
		return handler(id, q.Input, raw), nil
	})
	return gateway.Client{Mode: "openai", Key: "synthetic-key", BaseURL: "https://fixture.invalid", HTTP: &http.Client{Transport: tr}, Usage: &gateway.UsageTracker{}, UseV15ProbeRules: true}
}

func responseBody(code int, typ, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {typ}}, Body: io.NopCloser(strings.NewReader(body))}
}

func reply(stream bool, items ...obj) *http.Response {
	body, _ := json.Marshal(obj{"status": "completed", "output": items, "usage": obj{"input_tokens": 20, "output_tokens": 5}})
	if stream {
		return responseBody(200, "text/event-stream", "event: response.completed\ndata: {\"response\":"+string(body)+"}\n\n")
	}
	return responseBody(200, "application/json", string(body))
}

func message(text string) obj {
	return obj{"type": "message", "role": "assistant", "status": "completed", "content": []obj{{"type": "output_text", "text": text}}}
}
func full(id, callID string) obj {
	return obj{"type": "video_read_call", "video_id": id, "call_id": callID, "status": "completed", "start_seconds": 0, "end_seconds": 8, "frames": obj{"fps": 1}, "modalities": []string{"frames", "audio"}, "compression": 0.05}
}
func decodeURL(t *testing.T, v any, typ string) []byte {
	t.Helper()
	raw, ok := strings.CutPrefix(v.(string), "data:"+typ+";base64,")
	if !ok {
		t.Fatal("unexpected inline media")
	}
	p, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func run(ctx context.Context, g gateway.Client, ch Challenge) (string, Evidence, error) {
	return Run(gateway.WithHubV14RetryPolicy(ctx, 0), g, "gpt-6.3-astra", ch, 30, 8192, 128)
}

func TestSingleMovieRoundTrip(t *testing.T) {
	ch := Generate(0)
	const correct = "72 19 38 46"
	round := 0
	var first string
	g := client(t, func(id string, input []obj, raw []byte) *http.Response {
		round++
		if bytes.Contains(raw, []byte(correct)) || bytes.Contains(raw, []byte(ch.SHA256)) || !bytes.Contains(raw, []byte(ch.Prompt)) || !bytes.Contains(raw, []byte(`"max_output_tokens":8192`)) {
			t.Fatal("question, privacy or budget")
		}
		if round == 1 {
			first = id
			if len(input) != 1 || bytes.Contains(raw, []byte("base64,")) {
				t.Fatal("media sent before requested")
			}
			return reply(true, obj{"type": "reasoning", "encrypted_content": "temporary-ciphertext"}, full(id, "read-all"))
		}
		if round != 2 || id != first || len(input) != 4 || input[1]["encrypted_content"] != "temporary-ciphertext" || input[2]["compression"] != 0.05 || input[2]["execution"] != "client" || input[3]["call_id"] != "read-all" || input[3]["type"] != "video_read_call_output" || input[3]["status"] != "completed" || input[3]["execution"] != "client" {
			t.Fatal("wrong replay")
		}
		out := input[3]["output"].(obj)
		frames := out["frames"].([]any)
		if len(frames) != 8 {
			t.Fatal("wrong frame count")
		}
		for i, item := range frames {
			f := item.(obj)
			config, err := jpeg.DecodeConfig(bytes.NewReader(decodeURL(t, f["image_url"], "image/jpeg")))
			if err != nil || config.Width != 640 || config.Height != 360 || f["timestamp_seconds"] != float64(i) {
				t.Fatal("wrong frame or timestamp")
			}
		}
		wav := decodeURL(t, out["audio"].(obj)["audio_url"], "audio/wav")
		if len(wav) != 44+384000 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || binary.LittleEndian.Uint32(wav[24:]) != 24000 || binary.LittleEndian.Uint32(wav[40:]) != 384000 {
			t.Fatal("wrong audio")
		}
		return reply(false, message(correct))
	})
	answer, e, err := run(t.Context(), g, ch)
	if err != nil || round != 2 || answer != correct || e.Read != "pass" || e.Joint != "pass" || e.VisualSegments != 4 || e.AudioSegments != 4 || len(e.Reads) != 1 || e.Reads[0].State != "confirmed" || g.Usage.Snapshot().TotalTokens != 50 || g.Usage.Snapshot().KnownRequests != 2 {
		t.Fatalf("answer=%q evidence=%+v usage=%+v err=%v", answer, e, g.Usage.Snapshot(), err)
	}
}
