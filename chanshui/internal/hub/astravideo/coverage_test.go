package astravideo

import (
	"bytes"
	"image/jpeg"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func metadata(id string) obj {
	return obj{"type": "video_metadata_call", "video_id": id, "call_id": "call_meta", "execution": "client"}
}
func audio(id, name string, start, end float64) obj {
	return obj{"type": "video_read_call", "video_id": id, "call_id": name, "status": "completed", "start_seconds": start, "end_seconds": end, "modalities": []string{"audio"}}
}
func visual(id string, crop obj) obj {
	f := full(id, "call_frames")
	f["frames"] = obj{"fps": 0.5, "crop": crop, "size": obj{"width": 480, "height": 120}}
	f["modalities"] = []string{"frames"}
	return f
}

func TestMixedCallsAndThreeSoundSegments(t *testing.T) {
	for skip := range 4 {
		ch := Generate(int64(skip))
		round := 0
		g := client(t, func(id string, input []obj, raw []byte) *http.Response {
			round++
			switch round {
			case 1:
				return reply(false, metadata(id))
			case 2:
				if len(input) != 3 || input[2]["type"] != "video_metadata_call_output" || input[2]["execution"] != "client" || input[2]["call_id"] != "call_meta" || input[2]["status"] != nil || bytes.Contains(raw, []byte("base64,")) {
					t.Fatal("invalid metadata result")
				}
				meta := input[2]["output"].(obj)
				if len(meta) != 5 || meta["width"] != 640.0 || meta["height"] != 360.0 || meta["duration_seconds"] != 8.0 || meta["source_fps"] != 1.0 || meta["has_audio"] != true {
					t.Fatal("incorrect metadata")
				}
				return reply(true, message("00 00 00 00"), visual(id, obj{"x": 160, "y": 60, "width": 320, "height": 240}))
			case 3:
				if len(input) != 6 || input[3]["type"] != "message" || input[4]["type"] != "video_read_call" || bytes.Contains(raw, []byte("audio/wav")) {
					t.Fatal("unexpected replay after frame-only call")
				}
				frames := input[5]["output"].(obj)["frames"].([]any)
				if len(frames) != 4 {
					t.Fatal("wrong timestamps")
				}
				for i, item := range frames {
					f := item.(obj)
					im, err := jpeg.Decode(bytes.NewReader(decodeURL(t, f["image_url"], "image/jpeg")))
					if err != nil || im.Bounds().Dx() != 480 || im.Bounds().Dy() != 120 || f["timestamp_seconds"] != float64(2*i) {
						t.Fatal("bad resize")
					}
					// Cropping first leaves an illuminated digit at the frame edge.
					edge := false
					for y := range 120 {
						v, _, _, _ := im.At(1, y).RGBA()
						edge = edge || v > 32767
					}
					if !edge {
						t.Fatal("source crop was ignored")
					}
				}
				var pieces []obj
				for k := 3; k >= 0; k-- {
					if k == skip {
						continue
					}
					b := float64(2 * k)
					pieces = append(pieces, audio(id, "next-"+strconv.Itoa(k), b+1, b+1.6), audio(id, "prev-"+strconv.Itoa(k), b+0.4, b+1))
				}
				return reply(false, pieces...)
			case 4:
				if len(input) != 18 || bytes.Count(raw, []byte("audio/wav")) != 6 {
					t.Fatal("missing media")
				}
				for i := range 6 {
					c, result := input[6+i], input[12+i]
					out := result["output"].(obj)
					if c["call_id"] != result["call_id"] || out["frames"] != nil || c["start_seconds"] != out["audio"].(obj)["start_seconds"] || len(decodeURL(t, out["audio"].(obj)["audio_url"], "audio/wav")) != 28844 {
						t.Fatal("wrong sound pairing")
					}
				}
				return reply(true, message(ch.Expected[:6]), message(ch.Expected[6:]))
			default:
				t.Fatal("asked again despite final answer")
				return nil
			}
		})
		answer, e, err := run(t.Context(), g, ch)
		if err != nil || answer != ch.Expected || e.Read != "pass" || e.Joint != "pass" || e.VisualSegments != 4 || e.AudioSegments != 3 || len(e.Reads) != 8 || e.Reads[1].Round != 2 || !slices.Equal(e.Reads[1].Crop, []int{160, 60, 320, 240}) {
			t.Fatalf("skipping sound %d: %+v %v", skip, e, err)
		}
	}
}

func TestCoverageNeedsActualRoundTrips(t *testing.T) {
	for _, tc := range []struct {
		name, read    string
		visual, audio int
	}{
		{"metadata", "unknown", 0, 0}, {"sound only", "unknown", 0, 4}, {"muted", "pass", 4, 0},
		{"whitespace", "pass", 0, 4}, {"missing card", "pass", 3, 3}, {"silence", "pass", 4, 0},
		{"two windows repeated", "pass", 4, 2}, {"one sample short", "pass", 4, 2}, {"one sample gap", "pass", 4, 2},
		{"one pixel overlap", "pass", 4, 4}, {"adjacent or overlapping", "pass", 4, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := Generate(0)
			round := 0
			g := client(t, func(id string, input []obj, raw []byte) *http.Response {
				round++
				if round == 2 {
					return reply(false, message(ch.Expected))
				}
				f := full(id, "requested-frames")
				switch tc.name {
				case "metadata":
					return reply(false, metadata(id))
				case "sound only":
					return reply(true, audio(id, "sound", 0, 8))
				case "muted":
					return reply(false, visual(id, nil))
				case "whitespace", "one pixel overlap":
					x := 480
					if tc.name == "one pixel overlap" {
						x--
					}
					f["frames"] = obj{"fps": 1, "crop": obj{"x": x, "y": 299, "width": 30, "height": 40}}
					return reply(true, f)
				case "missing card":
					f["end_seconds"] = 6
					return reply(false, f)
				case "silence":
					return reply(true, visual(id, nil), audio(id, "silent", 0, 0.4))
				case "two windows repeated":
					return reply(false, visual(id, nil), audio(id, "clip1", 0, 4), audio(id, "clip2", 0, 4))
				case "one sample short":
					return reply(false, visual(id, nil), audio(id, "short", 0, float64(134399)/24000))
				case "one sample gap":
					return reply(false, visual(id, nil), audio(id, "early", 0, 5), audio(id, "late", float64(120001)/24000, 6))
				default:
					return reply(false, visual(id, nil), audio(id, "overlap", 4.7, 5.6), audio(id, "first", 0, 5))
				}
			})
			answer, e, err := run(t.Context(), g, ch)
			wantPass := tc.visual == 4 && tc.audio >= 3
			if round != 2 || answer != ch.Expected || e.Read != tc.read || e.VisualSegments != tc.visual || e.AudioSegments != tc.audio || (err == nil) != wantPass || (e.Joint == "pass") != wantPass || e.Joint == "fail" {
				t.Fatalf("%+v, %v", e, err)
			}
		})
	}
}

func TestGradeWholeAnswer(t *testing.T) {
	for _, tc := range []struct{ answer, want string }{
		{"７2 １9、38 46", "unknown"}, {" ７２，１９ \n 38 , ４６ ", "pass"}, {"72\t19 \n38 46", "pass"},
		{"00 00 00 00", "fail"}, {"19 72 38 46", "fail"}, {"72 19 38 06", "fail"},
		{"72 19 38 46\n72 19 38 46", "unknown"}, {"72,19,38,,46", "unknown"}, {"72 19 38 46。", "unknown"},
		{"答案 72 19 38 46", "unknown"}, {"72 19 38", "unknown"}, {"", "unknown"}, {"72193846", "unknown"},
		{strings.Repeat(" ", 300) + "72 19 38 46", "pass"}, {"72 19 38 46" + strings.Repeat(" ", 300) + "不确定", "unknown"},
	} {
		e := Evidence{Joint: "unknown", Read: "pass", VisualSegments: 4, AudioSegments: 3}
		err := e.grade(tc.answer, "72 19 38 46")
		if e.Joint != tc.want || (err != nil) != (tc.want == "unknown") {
			t.Errorf("expected %s, got %s for %q", tc.want, e.Joint, tc.answer)
		}
	}
}

func TestFrameAndSampleBoundaries(t *testing.T) {
	m, err := openMovie(Generate(0))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 192001 {
		if sample(float64(i)/24000) != i {
			t.Fatalf("sample %d rounded incorrectly", i)
		}
	}
	a, z := 1.9, 2.11
	c := call{Start: &a, End: &z, Frames: &frameOptions{FPS: 10}, Modalities: []string{"frames", "audio"}}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	var r ReadRecord
	data, err := m.read(t.Context(), &budget{limit: 128 << 20}, &c, &r)
	if err != nil || !slices.Equal(r.Frames, []float64{1.9, 2, 2.1}) || !bytes.Equal(decodeURL(t, data.Frames[0].URL, "image/jpeg"), m.jpeg[1]) || !bytes.Equal(decodeURL(t, data.Frames[1].URL, "image/jpeg"), m.jpeg[2]) {
		t.Fatal("wrong frame at boundary", r, err)
	}
	sound := decodeURL(t, data.Audio["audio_url"], "audio/wav")
	want := slices.Concat(m.pcm[1][43200:], m.pcm[2][:5280])
	if !bytes.Equal(sound[44:], want) {
		t.Fatal("wrong audio across block boundary")
	}
	a, z = 7.9875, 20
	c = call{Start: &a, End: &z, Modalities: []string{"audio"}}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	data, err = m.read(t.Context(), &budget{limit: 128 << 20}, &c, &r)
	if err != nil || len(decodeURL(t, data.Audio["audio_url"], "audio/wav")) != 44+600 || *r.AudioEnd != 8 {
		t.Fatal("clamped sample count", err)
	}
}
