package iq

import (
	"bytes"
	"image/png"
	"math/rand"
	"strconv"
	"testing"
)

func TestGenChartMeta(t *testing.T) {
	q := legacyChartFromSeed(rand.New(rand.NewSource(7)).Int63())
	if q.ID != "vision" || q.Title != "K线读数" || q.MaxScore != 20 || q.LimitSec != 150 {
		t.Fatalf("vision meta: %+v", q)
	}
	if len(q.ImagePNG) == 0 {
		t.Fatal("vision has no image")
	}
	img, err := png.Decode(bytes.NewReader(q.ImagePNG))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if b := img.Bounds(); b.Dx() != chartW || b.Dy() != chartH {
		t.Fatalf("image %dx%d, want %dx%d", b.Dx(), b.Dy(), chartW, chartH)
	}
	sum := 0
	for _, c := range q.Answer {
		sum = sum*10 + int(c-'0')
	}
	if sum < 0 || sum > 9*legacyChartBars {
		t.Fatalf("answer %q out of range", q.Answer)
	}
}

func TestJudgeChart(t *testing.T) {
	q := legacyChartFromSeed(rand.New(rand.NewSource(11)).Int63())
	want := 0
	for _, c := range q.Answer {
		want = want*10 + int(c-'0')
	}
	near := want + 2
	far := want + 5
	cases := []struct {
		text string
		earn int
		half bool
	}{
		{"最终答案: " + q.Answer, 20, false},
		{q.Answer, 20, false},
		{"最终答案: " + strconv.Itoa(near), 10, true},
		{"最终答案: " + strconv.Itoa(far), 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		earned, half, _ := Judge(q, c.text)
		if earned != c.earn || half != c.half {
			t.Fatalf("%q -> (%d,%v), want (%d,%v)", c.text, earned, half, c.earn, c.half)
		}
	}
}

func TestChartRebuildsFromSeed(t *testing.T) {
	q := GenChart(rand.New(rand.NewSource(3)))
	q.ImagePNG = nil
	again := WithChartImage(q)
	if len(again.ImagePNG) == 0 {
		t.Fatal("image not rebuilt")
	}
	if again.Answer != q.Answer {
		t.Fatalf("answer %q -> %q", q.Answer, again.Answer)
	}
	if !bytes.Equal(again.ImagePNG, WithChartImage(q).ImagePNG) {
		t.Fatal("rebuild is not deterministic")
	}
}

func TestChartBarsAreContinuous(t *testing.T) {
	bars := randomLegacyChartBars(42)
	if len(bars) != legacyChartBars {
		t.Fatalf("bars=%d", len(bars))
	}
	for i := 1; i < len(bars); i++ {
		if bars[i][0] != bars[i-1][3] {
			t.Fatalf("bar %d opens at %d, previous close %d", i+1, bars[i][0], bars[i-1][3])
		}
	}
}

func TestV15SumAndChartGrades(t *testing.T) {
	for _, q := range []Question{GenCandyClassic(newRand(42), EncodingURL), GenCandyVariant(newRand(42))} {
		answer := "最终答案: k1 = 14, k2 = 7, k1+k2 = " + q.Answer + "（k1 分项）"
		if got, _, _ := Judge(q, answer); got != q.MaxScore {
			t.Errorf("%s failed to extract the sum: %d", q.ID, got)
		}
		if got, _, _ := JudgeLegacy(q, answer); got != 0 {
			t.Errorf("%s new parser reached old reports: %d", q.ID, got)
		}
		if got, _, _ := Judge(q, "最终答案: "+q.Answer+" 只是估算，k1+k2=1"); got != 0 {
			t.Errorf("%s ignored explicit wrong sum", q.ID)
		}
	}
	q := chartFromSeed(7)
	bars := randomChartBarsV2(7)
	var sum int
	for _, b := range bars {
		sum += b[3]
	}
	if len(bars) != 20 || q.Answer != strconv.Itoa(sum) || !hasTag(q.Tags, VisionChartV2Tag) {
		t.Fatal("expected the full sum of 20 closing prices")
	}
	for delta, want := range map[int]int{-6: 0, -5: 10, -3: 10, -2: 16, -1: 16, 0: 20, 1: 16, 2: 16, 3: 10, 5: 10, 6: 0} {
		got, half, _ := Judge(q, "最终答案: D20 合计 = "+strconv.Itoa(sum+delta))
		if got != want || half != (want == 10 || want == 16) {
			t.Errorf("delta %d earned %d (%v), want %d", delta, got, half, want)
		}
	}
	q.Answer = "2000"
	for number, want := range map[string]bool{"1499": false, "1500": true, "最终答案: D20 合计 = 2000": true, "2500": true, "2501": false, "不知道": false} {
		if PlausibleChartReading(q, number) != want {
			t.Errorf("20 bars: %q", number)
		}
	}
	q = legacyChartFromSeed(7)
	for number, want := range map[string]bool{"-1": false, "0": true, "360": true, "361": false} {
		if PlausibleChartReading(q, number) != want {
			t.Errorf("40 bars: %q", number)
		}
	}
}
