package fingerprint

import (
	"math"
	"slices"
	"strings"
	"testing"
)

func TestDubiasStrictRankingAndTrim(t *testing.T) {
	// Synthetic parser and ranking regression. Public holdout replies are
	// intentionally not bundled in the service or the test suite.
	o := Output{Text: strings.Repeat("247,83,319,", 90), ExpectedCount: 270}
	input := []Output{o, o, o}
	a, err := AttributeDubias(input)
	if err != nil || len(a.Results) != 84 || a.TopModel != "openpangu-2.0-pro" || a.TopModel != a.Results[0].ModelID || math.Abs(a.TopProb-.936103694579290) > 1e-9 || a.UsedOutputs != 3 {
		t.Fatalf("unexpected calibrated result %s %g, %d rows: %v", a.TopModel, a.TopProb, len(a.Results), err)
	}
	sum := 0.0
	for i, row := range a.Results {
		if row.Prob <= 0 || i > 0 && row.Score > a.Results[i-1].Score {
			t.Fatalf("invalid ranking at %d: %+v", i, row)
		}
		sum += row.Prob
	}
	if math.Abs(sum-1) > 1e-12 {
		t.Fatalf("closed-set probabilities sum to %g", sum)
	}
	for i := range input {
		input[i].Text = "1,2,3。回答 " + o.Text + strings.Repeat("85,1,", 50)
	}
	b, err := AttributeDubias(input)
	if err != nil || !slices.Equal(a.Results, b.Results) {
		t.Fatalf("prefix or excess numbers changed ranking: %s %g, %v", b.TopModel, b.TopProb, err)
	}
}

func TestDubiasNoProbabilityWithoutThreeModelLikeAnswers(t *testing.T) {
	o := Output{Text: strings.Repeat("247,83,319,", 90), ExpectedCount: 300}
	short := Output{Text: strings.Repeat("247,83,", 82), ExpectedCount: 300}
	flat := Output{Text: strings.Repeat("14,", 300), ExpectedCount: 300}
	for name, group := range map[string][]Output{
		"no answer": nil, "one": {o}, "two": {o, o}, "four": {o, o, o, o},
		"below 55 percent": {o, short, o}, "no shape": {flat, flat, flat},
	} {
		t.Run(name, func(t *testing.T) {
			a, err := AttributeDubias(group)
			if err != nil || a.TopModel != "" || a.TopProb != 0 || !a.LowConfidence || len(a.Results) > 0 {
				t.Fatalf("unscorable group received a prediction %s %g, %v", a.TopModel, a.TopProb, err)
			}
		})
	}
}

func TestDubiasRejectsMismatchedReferenceAndCalibration(t *testing.T) {
	ref, err := loadDubias()
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*Bank){
		func(b *Bank) { b.Numeric.Models[0], b.Numeric.Models[1] = b.Numeric.Models[1], b.Numeric.Models[0] },
		func(b *Bank) { b.Numeric.Models[0].ResponseCount++ },
		func(b *Bank) { b.Source["built_at"] = "stale" },
		func(b *Bank) { b.Source["reference_sha256"] = "stale" },
		func(b *Bank) { b.Source["detector_sha256"] = "stale" },
	} {
		b := bankForTest(t)
		edit(b)
		if _, err := bindDubias(*b, detectorData); err == nil {
			t.Fatal("accepted mismatched reference")
		}
	}
	d := *ref.detector
	cal := *d.calibration
	binding := *cal.Binding
	binding.ModelIDs = slices.Clone(binding.ModelIDs)
	binding.ModelIDs[0] = "stale"
	cal.Binding = &binding
	d.calibration = &cal
	if d.calibrate(make([]float64, len(d.modelIDs))) != nil {
		t.Fatal("returned probabilities for another detector")
	}
}
