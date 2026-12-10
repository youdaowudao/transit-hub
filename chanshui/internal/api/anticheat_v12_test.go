package api

import (
	"fmt"
	"slices"
	"testing"
)

func numericSequence(first, n int) []int {
	numbers := make([]int, n)
	for i := range numbers {
		numbers[i] = first + i
	}
	return numbers
}

func numericSample(id string, numbers []int, expected int, ms int64) acFingerprintEvidence {
	return acFingerprintEvidence{ID: id, Answer: fmt.Sprint(numbers), ExpectedCount: expected, ParsedCount: len(numbers), Ms: ms, Usable: true}
}

func numericSignalCodes(evidence []acFingerprintEvidence, complete []int) []string {
	v := ObserveHubAntiCheat("fingerprint_numeric", acFingerprint{Basis: "numeric", Evidence: evidence}, "", "", "", nil, "fixture", complete)
	var codes []string
	for _, signal := range v.Signals {
		if signal.Section != "fingerprint" {
			panic("numeric observation affected another section")
		}
		codes = append(codes, signal.Code)
	}
	return codes
}

func TestV12NumericImpossibleSpeedBoundaries(t *testing.T) {
	for _, tc := range []struct {
		ms      int64
		count   int
		overlap bool
		want    bool
	}{
		{299, 200, false, true},
		{300, 200, false, false},
		{300, 200, true, true},
		{1499, 200, true, true},
		{1499, 200, false, false},
		{1500, 200, true, false},
		{0, 200, true, false},
		{299, 199, false, false},
	} {
		nums := numericSequence(1, tc.count)
		peer := numericSequence(230, 100)
		if tc.overlap {
			copy(peer[15:], nums[5:17])
		}
		samples := []acFingerprintEvidence{numericSample("first", nums, tc.count, tc.ms), numericSample("peer", peer, 100, 5000)}
		codes := numericSignalCodes(samples, []int{0, 1})
		if slices.Contains(codes, fpImpossibleSpeed) != tc.want || len(codes) > 1 {
			t.Errorf("speed ms=%d count=%d overlap=%v: got %v, wanted speed=%v", tc.ms, tc.count, tc.overlap, codes, tc.want)
		}
	}
}

func TestV12NumericStaticReplayNeedsCorroboration(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first, other int
		n, expected  int
		ms           int64
		want         bool
	}{
		{"leading match", 0, 0, 25, 100, 5000, true},
		{"no corroboration", 10, 20, 25, 100, 5000, false},
		{"known quick sample", 10, 20, 25, 100, 2999, true},
		{"3000 ms is outside range", 10, 20, 25, 100, 3000, false},
		{"unknown latency", 10, 20, 25, 100, 0, false},
		{"different requests, same output length", 10, 20, 25, 101, 5000, true},
		{"24 shared numbers", 0, 0, 24, 101, 2000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := numericSequence(1, 100), numericSequence(120, 100)
			copy(b[tc.other:], a[tc.first:tc.first+tc.n])
			codes := numericSignalCodes([]acFingerprintEvidence{numericSample("a", a, 100, tc.ms), numericSample("b", b, tc.expected, 5000)}, []int{0, 1})
			if slices.Contains(codes, fpStaticReplay) != tc.want || len(codes) > 1 {
				t.Fatalf("static replay: got %v, wanted static=%v", codes, tc.want)
			}
		})
	}
}

func TestV12NumericWrapAndRotation(t *testing.T) {
	period := numericSequence(1, 80)
	wrapped := append(slices.Clone(period), period[:12]...)
	broken := slices.Clone(wrapped)
	broken[91] = 100
	for _, tc := range []struct {
		name string
		nums []int
		want bool
	}{
		{"minimum exact wrap", wrapped, true},
		{"one mismatch", broken, false},
		{"tail below minimum", wrapped[:91], false},
	} {
		codes := numericSignalCodes([]acFingerprintEvidence{numericSample(tc.name, tc.nums, len(tc.nums), 5000)}, []int{0})
		if slices.Contains(codes, fpCyclicWrap) != tc.want || len(codes) > 1 {
			t.Errorf("%s: got %v, wanted wrap=%v", tc.name, codes, tc.want)
		}
	}

	a := numericSequence(1, 120)
	rotated := append(slices.Clone(a[60:]), a[:60]...)
	partial := append(slices.Clone(a[60:]), numericSequence(200, 60)...)
	inOrder := append(slices.Clone(a[:60]), 200)
	inOrder = append(inOrder, a[60:119]...)
	for _, tc := range []struct {
		name string
		nums []int
		want bool
	}{
		{"two reversed blocks", rotated, true},
		{"partial coverage", partial, false},
		{"no inversion and too few unique numbers", inOrder, false},
	} {
		codes := numericSignalCodes([]acFingerprintEvidence{numericSample("a", a, 120, 5000), numericSample("b", tc.nums, 120, 5000)}, []int{0, 1})
		if slices.Contains(codes, fpBlockRotationReplay) != tc.want {
			t.Errorf("%s: got %v, wanted rotation=%v", tc.name, codes, tc.want)
		}
	}
}

func TestV12NumericBoundedAnalysisAndFullEvidenceSignals(t *testing.T) {
	values := numericSequence(1, 80)
	var wrapped []int
	for len(wrapped) < 560 {
		wrapped = append(wrapped, values...)
	}
	altered := slices.Clone(wrapped)
	copy(altered[512:], numericSequence(100, len(altered)-512))
	left := numericSignalCodes([]acFingerprintEvidence{numericSample("a", wrapped, 560, 5000)}, []int{0})
	right := numericSignalCodes([]acFingerprintEvidence{numericSample("a", altered, 560, 5000)}, []int{0})
	if !slices.Equal(left, []string{fpCyclicWrap}) || !slices.Equal(left, right) {
		t.Errorf("changing only the tail after number 512 changed V12 analysis: %v vs %v", left, right)
	}

	samples := []acFingerprintEvidence{
		numericSample("messages", numericSequence(1, 200), 200, 5000),
		numericSample("chat", numericSequence(1, 200), 211, 70),
		numericSample("responses", numericSequence(1, 200), 221, 70),
		{ID: "messages SSE", Error: "replay service says fp_untrusted"},
	}
	codes := numericSignalCodes(samples, []int{0})
	if !slices.Equal(codes, []string{fpReplayError, fpFixedCount}) {
		t.Fatalf("only existing signals may use all samples: %v", codes)
	}
	samples[3].Error = "upstream temporarily unavailable"
	if codes := numericSignalCodes(samples, []int{0}); !slices.Equal(codes, []string{fpFixedCount}) {
		t.Errorf("changing only the replay error should leave fixed-count evidence: %v", codes)
	}
	codes = numericSignalCodes(samples[:2], []int{})
	if len(codes) != 0 {
		t.Errorf("missing qualification and required third sample yielded %v", codes)
	}
	if old := numericSignalCodes(samples, nil); !slices.Contains(old, fpImpossibleSpeed) || !slices.Contains(old, fpStaticReplay) {
		t.Errorf("legacy observation paths did not use old rules: %v", old)
	}
}
