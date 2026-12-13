package inject

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

const (
	gptNominal       = 1024
	gptCleanDeadzone = 24
)

var gptWarmDelay = 1200 * time.Millisecond

// measureGPTThreshold follows the v0.1.110 cold/warm prompt-cache scan. Keep
// the caller's two reference measurements independent of the search points.
func measureGPTThreshold(ctx context.Context, gw gateway.Client, model string, seconds int) (Result, error) {
	r := Result{MaxScore: 10, Mode: "cache_threshold", Nominal: gptNominal}
	cacheKey, phrase, effort := randomCacheKey(), randomCacheProbePhrase(), gptProbeEffort(model)
	probe := func(reps, turn int, nonce string) (Point, error) {
		if err := ctx.Err(); err != nil {
			return Point{}, err
		}
		if turn > 1 {
			if err := waitContext(ctx, gptWarmDelay); err != nil {
				return Point{}, err
			}
		}
		text := gptProbeText(phrase, nonce, reps)
		m, err := gw.CallMessages(ctx, gateway.CallRequest{
			Model: model, Prompt: fmt.Sprintf("Reply OK-%d", turn), MaxTokens: 16, Stream: true,
			Effort: effort, SuppressDefaultEffort: true, PromptCacheKey: cacheKey, TimeoutSeconds: seconds,
			System: []gateway.SystemBlock{{Text: text, CacheControl: &gateway.CacheControl{}}},
			Validate: func(m gateway.Metrics) error {
				_, ok := gptPoint(m, len(text))
				if !ok {
					return fmt.Errorf("上游没有返回有效的输入用量，无法核对缓存门槛")
				}
				return nil
			},
		})
		if err != nil {
			return Point{}, err
		}
		if m.Err != "" {
			return Point{}, fmt.Errorf("%s", m.Err)
		}
		gw.PinProtocol(m.Protocol)
		pt, _ := gptPoint(m, len(text))
		return pt, nil
	}
	// Keep the final observation at each search length, just like upstream.
	record := func(p Point) {
		for i, prev := range r.Points {
			if prev.N == p.N {
				r.Points[i] = p
				return
			}
		}
		r.Points = append(r.Points, p)
	}
	finish := func(mode string, inj, threshold int, note string) (Result, error) {
		score := InjectionScore(inj)
		r.Inj, r.Mode, r.Threshold, r.Reliable, r.Score, r.Note = inj, mode, threshold, true, &score, note
		return r, nil
	}
	hit := func(p Point) bool { return p.Write > 0 || p.Read > 0 }
	nonce0, nonceHi := randomHex(), randomHex()
	p0, err := probe(0, 1, nonce0)
	if err != nil {
		return r, err
	}
	record(p0)
	hi := 420
	high, err := probe(hi, 1, nonceHi)
	if err != nil {
		return r, err
	}
	record(high)
	slope, intercept := fit([]Point{p0, high})
	if slope <= 0 || slope > 1.8 {
		nonce := randomHex()
		retry, err := probe(0, 1, nonce)
		if err != nil {
			return r, err
		}
		if s, i := fit([]Point{retry, high}); s > 0 && s <= 1.8 {
			p0, nonce0, slope, intercept = retry, nonce, s, i
			record(p0)
		}
	}
	r.Slope = slope
	if p0.Total >= gptNominal && slope > 0 && slope <= 1.8 && intercept >= 200 {
		return finish("visible_injection", intercept, p0.Total, fmt.Sprintf("GPT 最短探测请求总输入已达 %d Token，估计可见前缀约 %d Token。", p0.Total, intercept))
	}
	best, bound, twoShot := high, high.Total, false
	if hit(p0) {
		hi, best = 0, p0
	} else if !hit(high) {
		// If the tokenizer compressed the long prompt, double its length once.
		if high.Total < gptNominal+64 {
			hi, nonceHi = 840, randomHex()
			best, err = probe(hi, 1, nonceHi)
			if err != nil {
				return r, err
			}
			record(best)
		}
		if !hit(best) {
			best, err = probe(hi, 2, nonceHi)
			if err != nil {
				return r, err
			}
			record(best)
			twoShot = true
		}
		if !hit(best) {
			r.Note = "未观察到 1,024 Token 缓存门槛触发。"
			return r, nil
		}
		bound = max(bound, best.Total)
	}
	lo, gap := 0, 4
	if twoShot {
		gap = 8
	}
	for hi-lo > gap {
		mid, nonce := (lo+hi)/2, randomHex()
		p, err := probe(mid, 1, nonce)
		if err != nil {
			return r, err
		}
		if twoShot && !hit(p) {
			p, err = probe(mid, 2, nonce)
			if err != nil {
				return r, err
			}
			if !hit(p) && p.Total >= gptNominal {
				retry, err := probe(mid, 3, nonce)
				if err != nil {
					return r, err
				}
				if hit(retry) {
					p = retry
				}
			}
		}
		if p.Total+16 < p0.Total || p.Total > bound+500 {
			break
		}
		record(p)
		if hit(p) {
			hi, best = mid, p
		} else {
			lo = mid
		}
	}
	if !hit(p0) && lo == 0 && hi > 0 && best.Total < 200 {
		turn := 1
		if twoShot {
			turn = 2
		}
		p, err := probe(0, turn, nonce0)
		if err != nil {
			return r, err
		}
		if hit(p) {
			best = p
			record(p)
		}
	}
	sort.Slice(r.Points, func(i, j int) bool { return r.Points[i].N < r.Points[j].N })
	hidden := gptNominal - best.Total
	if hidden < gptCleanDeadzone {
		hidden = 0
	}
	if lo == 0 && best.Total < 200 && best.Read > gptNominal {
		hidden = max(hidden, best.Read-best.Total)
	}
	if visible, ok := estimateVisibleInjection(r.Points, gptNominal, lo == 0, 0.14); ok && visible > hidden {
		return finish("visible_injection", visible, best.Total, fmt.Sprintf("GPT 最短探测请求总输入 %d Token，首次命中缓存时为 %d Token，估计可见前缀约 %d Token。", r.Points[0].Total, best.Total, visible))
	}
	return finish("cache_threshold", hidden, best.Total, fmt.Sprintf("GPT 在 %d Token 首次命中缓存。按 1,024 Token 门槛估计隐藏前缀约 %d Token。", best.Total, hidden))
}

// A relay can report a cached prefix larger than the billed input. Keep that
// raw observation here only. UsageTracker still marks accounting as uncertain.
func gptPoint(m gateway.Metrics, n int) (Point, bool) {
	p := Point{N: n, Input: m.InputTokens, Read: m.CacheRead, Write: m.CacheCreation5m + m.CacheCreation1h}
	p.Total = p.Input + p.Read + p.Write
	u := m.CacheUsage
	if u != nil && u.Input.State == gateway.CacheCountValid && u.Input.Value > 0 && u.Read.State == gateway.CacheCountValid && u.Read.Value > u.Input.Value && u.Write.State != gateway.CacheCountInvalid && u.Write.Value == 0 && m.Protocol != "messages" {
		p.Input, p.Total, p.Read = u.Input.Value, u.Input.Value, u.Read.Value
		return p, true
	}
	return p, m.UsagePresent && !m.UsageInvalid && p.Total > 0
}

// cacheProbePhrases holds neutral 3-word phrases with identical 21-char
// length (22 chars with trailing space, 3 BPE tokens each) so randomizing the
// cache-probe filler per run preserves exact token scaling while removing the
// static "cache threshold probe" fingerprint.
var cacheProbePhrases = []string{
	"prefix context buffer",
	"session memory window",
	"prompt segment sample",
	"context window marker",
	"history block section",
	"request layout record",
}

func randomCacheProbePhrase() string {
	var b [1]byte
	if _, err := rand.Read(b[:]); err == nil {
		return cacheProbePhrases[int(b[0])%len(cacheProbePhrases)]
	}
	return cacheProbePhrases[int(time.Now().UnixNano())%len(cacheProbePhrases)]
}

func randomCacheKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		b[6] = (b[6] & 0x0f) | 0x40
		b[8] = (b[8] & 0x3f) | 0x80
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
			b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	}
	return randomHex() + randomHex()
}

func gptProbeText(phrase, nonce string, reps int) string {
	base := phrase + " " + nonce
	if reps <= 0 {
		return base
	}
	return base + " " + strings.TrimSpace(strings.Repeat(phrase+" ", reps))
}

func gptProbeEffort(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	for _, prefix := range []string{"gpt-6", "o1", "o3", "o4"} {
		if strings.HasPrefix(m, prefix) {
			return "low"
		}
	}
	return ""
}

func randomHex() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%x", time.Now().UnixNano())
}

func waitContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
