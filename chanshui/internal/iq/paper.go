package iq

import "math/rand"

// Paper preserves the original order and one shared random source.
func Paper(rng *rand.Rand) []Question { return paper(rng, true) }
func paper(rng *rand.Rand, chart bool) []Question {
	out := GenerateBattery(rng)
	if chart {
		out = append(out, GenChart(rng))
	}
	return out
}

// PaperQuestion avoids rendering an unused chart for text-only previews.
func PaperQuestion(rng *rand.Rand, id string) (Question, bool) {
	for _, q := range paper(rng, id == "vision") {
		if q.ID == id {
			return q, true
		}
	}
	return Question{}, false
}

// LegacyPaperQuestion replays the same random sequence and question layouts
// used by the two built-ins replaced in V15.
func LegacyPaperQuestion(rng *rand.Rand, id string) (Question, bool) {
	paper := generateBattery(rng, legacyBridgeSetup)
	if id == "vision" {
		return legacyChartFromSeed(rng.Int63()), true
	}
	for _, q := range paper {
		if q.ID == id {
			return q, true
		}
	}
	return Question{}, false
}
