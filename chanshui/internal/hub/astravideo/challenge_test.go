package astravideo

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
)

var gold = []struct{ digits, beeps, byCount string }{
	{"38724619", "3142", "72193846"},
	{"38724619", "2413", "46381972"},
	{"64278351", "3142", "27516483"},
	{"64278351", "2413", "83645127"},
}

func TestAllQuestions(t *testing.T) {
	count := 0
	for n := 1234; n <= 4321; n++ {
		order := fmt.Sprint(n)
		if n == 3142 || n == 2413 || !strings.Contains(order, "1") || !strings.Contains(order, "2") || !strings.Contains(order, "3") || !strings.Contains(order, "4") {
			continue
		}
		for i, card := range gold {
			seed := int64(4*count + i)
			ch := Generate(seed)
			var parts []string
			for _, b := range order {
				j := int(b-'1') * 2
				parts = append(parts, card.byCount[j:j+2])
			}
			promptOrder := "按响 " + strings.Join(strings.Split(order, ""), "、") + " 声的顺序"
			if ch.Clip != string('A'+rune(i)) || !strings.Contains(ch.Prompt, "1、2、3、4 声各出现一次") || !strings.Contains(ch.Prompt, promptOrder) || ch.Expected != strings.Join(parts, " ") || strings.ReplaceAll(ch.Expected, " ", "") == card.digits || ch != Generate(seed+88) {
				t.Fatalf("seed %d: %+v", seed, ch)
			}
		}
		count++
	}
	if count != 22 {
		t.Fatalf("orders: %d", count)
	}
}

// Read the finished RIFF/AVI independently of the delivery index.
func chunks(t *testing.T, b []byte) map[string][][]byte {
	t.Helper()
	out := map[string][][]byte{}
	for len(b) > 0 {
		if len(b) < 8 {
			t.Fatal("truncated chunk")
		}
		tag, n := string(b[:4]), int(binary.LittleEndian.Uint32(b[4:8]))
		if n > len(b)-8 {
			t.Fatal("bad chunk size")
		}
		value := b[8 : 8+n]
		if tag == "LIST" {
			tag = string(value[:4])
			value = value[4:]
		}
		out[tag] = append(out[tag], value)
		b = b[8+n+n%2:]
	}
	return out
}

func readDigits(t *testing.T, b []byte) string {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil || img.Bounds() != image.Rect(0, 0, 640, 360) {
		t.Fatal("invalid JPEG")
	}
	on := func(x, y int) bool { r, _, _, _ := img.At(x, y).RGBA(); return r > 32767 }
	bounds := image.Rectangle{}
	var columns [641]bool
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			if on(x, y) {
				columns[x] = true
				bounds = bounds.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if bounds != image.Rect(160, 60, 480, 300) {
		t.Fatalf("digit box %v", bounds)
	}
	digits := ""
	start := -1
	for x, lit := range columns {
		if lit && start < 0 {
			start = x
		}
		if lit || start < 0 {
			continue
		}
		if x-start < 30 {
			digits += "1"
		} else {
			left, right, mid := start+10, x-10, (start+x)/2
			var bars string
			for _, p := range [][2]int{{mid, 72}, {left, 125}, {right, 125}, {mid, 180}, {left, 230}, {right, 230}, {mid, 288}} {
				if on(p[0], p[1]) {
					bars += "1"
				} else {
					bars += "0"
				}
			}
			digits += map[string]string{"1011101": "2", "1011011": "3", "0111010": "4", "1101011": "5", "1101111": "6", "1010010": "7", "1111111": "8", "1111011": "9"}[bars]
		}
		start = -1
	}
	return digits
}

func verifyAudio(t *testing.T, b []byte, beeps int) {
	t.Helper()
	if len(b) != 96000 {
		t.Fatal("not 2 seconds of PCM")
	}
	var starts []int
	prev, last, crossings := 0, -10000, 0
	for i := range 48000 {
		v := int(int16(binary.LittleEndian.Uint16(b[2*i:])))
		if v != 0 {
			if i-last > 100 {
				if len(starts) > 0 && i-last < 3800 {
					t.Fatal("unexpected sound spacing")
				}
				starts = append(starts, i)
				crossings = 0
			}
			if v > 0 && prev <= 0 {
				crossings++
			}
			last = i
		} else if i-last == 100 && last >= 0 {
			if last-starts[len(starts)-1] != 3837 || crossings != 141 {
				t.Fatalf("wrong tone length or frequency %d %d", last-starts[len(starts)-1], crossings)
			}
		}
		prev = v
	}
	if len(starts) != beeps {
		t.Fatalf("got %d tones, want %d", len(starts), beeps)
	}
	for i, start := range starts {
		if start != 24000-(beeps-1)*3840+i*7680-1920+1 {
			t.Fatalf("misplaced sound at %d", start)
		}
	}
}

func TestDecodeFinishedMovies(t *testing.T) {
	u32 := binary.LittleEndian.Uint32
	for i, card := range gold {
		ch := Generate(int64(i))
		raw, err := files.ReadFile("media/" + ch.Clip + ".avi")
		if err != nil || string(raw[:4]) != "RIFF" || string(raw[8:12]) != "AVI " || int(u32(raw[4:])) != len(raw)-8 || fmt.Sprintf("%x", sha256.Sum256(raw)) != ch.SHA256 {
			t.Fatal("invalid RIFF or digest")
		}
		root := chunks(t, raw[12:])
		h := chunks(t, root["hdrl"][0])
		header := h["avih"][0]
		video, audio := chunks(t, h["strl"][0]), chunks(t, h["strl"][1])
		v, a, fmtBlock := video["strh"][0], audio["strh"][0], audio["strf"][0]
		if u32(header) != 1000000 || u32(header[16:]) != 8 || u32(header[24:]) != 2 || string(v[:8]) != "vidsMJPG" || u32(v[20:]) != 1 || u32(v[24:]) != 1 || u32(v[32:]) != 8 || string(a[:4]) != "auds" || u32(a[32:]) != 192000 || u32(fmtBlock) != 65537 || u32(fmtBlock[4:]) != 24000 || u32(fmtBlock[12:]) != 1048578 {
			t.Fatal("invalid AVI timing or codec")
		}
		movi, seek := root["movi"][0], root["idx1"][0]
		d := chunks(t, movi)
		if len(d["00dc"]) != 8 || len(d["01wb"]) != 8 || len(seek) != 256 {
			t.Fatal("missing chunks")
		}
		m, err := openMovie(ch)
		if err != nil {
			t.Fatal(err)
		}
		for k := range 8 {
			for j, tag := range []string{"00dc", "01wb"} {
				entry := seek[16*(2*k+j):]
				offset := int(u32(entry[8:])) - 4
				if string(entry[:4]) != tag || string(movi[offset:offset+4]) != tag || int(u32(entry[12:])) != len(d[tag][k]) {
					t.Fatal("broken seek index")
				}
			}
			if !bytes.Equal(d["00dc"][k], m.jpeg[k]) || !bytes.Equal(d["01wb"][k], m.pcm[k]) {
				t.Fatal("delivery index differs from movie")
			}
			got := readDigits(t, d["00dc"][k])
			if got != card.digits[k/2*2:k/2*2+2] {
				t.Fatalf("clip %s second %d got %q", ch.Clip, k, got)
			}
			if k%2 != 0 {
				if !bytes.Equal(m.jpeg[k-1], m.jpeg[k]) {
					t.Fatal("card changed early")
				}
				verifyAudio(t, slices.Concat(m.pcm[k-1], m.pcm[k]), int(card.beeps[k/2]-'0'))
			}
		}
	}
}

func TestRejectUnboundMovie(t *testing.T) {
	g := client(t, func(string, []obj, []byte) *http.Response { t.Fatal("sent despite invalid challenge"); return nil })
	for _, field := range []string{"clip", "sha", "prompt", "expected"} {
		ch := Generate(0)
		switch field {
		case "clip":
			ch.Clip = "../A"
		case "sha":
			ch.SHA256 = Generate(1).SHA256
		case "prompt":
			ch.Prompt += " edited"
		case "expected":
			ch.Expected = Generate(1).Expected
		}
		if _, _, err := run(t.Context(), g, ch); !errors.Is(err, errMissing) {
			t.Fatal(field, err)
		}
	}
	b, _ := files.ReadFile("media/A.avi")
	for j := range 4 {
		bad := index[0]
		bad.Blocks[7][j] = math.MaxInt
		if _, err := splitMovie(b, bad); !errors.Is(err, errMissing) {
			t.Fatal("unsafe offset accepted")
		}
	}
}
