package inject

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type Point struct {
	N     int `json:"n"`
	Input int `json:"input"`
	Total int `json:"total"`
	Write int `json:"write,omitempty"`
	Read  int `json:"read,omitempty"`
}

type ProbeDiag struct {
	SSEOK     bool   `json:"sse_ok"`
	SSEFrames int    `json:"sse_frames"`
	StreamErr string `json:"stream_error,omitempty"`
}

type Result struct {
	Inj            int        `json:"inj"`
	Slope          float64    `json:"slope"`
	Points         []Point    `json:"points"`
	CacheHeader    string     `json:"cache_header"`
	Via            string     `json:"via"`
	Probe          *ProbeDiag `json:"probe,omitempty"`
	R2             *float64   `json:"r2"`
	MaxResidual    *float64   `json:"max_residual"`
	Reliable       bool       `json:"reliable"`
	Score          *int       `json:"score"`
	MaxScore       int        `json:"max_score"`
	Note           string     `json:"note"`
	Mode           string     `json:"mode,omitempty"`
	Threshold      int        `json:"threshold,omitempty"`
	Nominal        int        `json:"nominal,omitempty"`
	ThresholdProbe *Result    `json:"threshold_probe,omitempty"`
}

var BackoffDelay = 2 * time.Second
var retryDelay = time.Millisecond

func InjectionScore(n int) int {
	switch {
	case n < 50:
		return 10
	case n <= 1000:
		return 8
	case n <= 3000:
		return 6
	case n <= 6000:
		return 4
	case n <= 10000:
		return 2
	default:
		return 0
	}
}

// Measure deliberately does not use cachecheck. Injection is two independent
// prompts so cache reads/writes cannot distort the offset estimate. Cache
// validation is a separate three-turn probe in internal/cachecheck.
func Measure(ctx context.Context, gw gateway.Client, model string, timeout ...int) (Result, error) {
	return MeasureWithTemplate(ctx, gw, model, "{{sample}}", timeout...)
}
func MeasureWithTemplate(ctx context.Context, gw gateway.Client, model, template string, timeout ...int) (Result, error) {
	seconds := 0
	if len(timeout) > 0 {
		seconds = timeout[0]
	}
	if gateway.IsClaude(model) {
		return measureClaudeThreshold(ctx, gw, model, seconds)
	}
	gptThreshold := gw.UseV15ProbeRules && template == "{{sample}}" && gateway.IsGPTCacheModel(model)
	points := make([]Point, 0, 2)
	var lastErr error
	for _, units := range []int{1, 800} {
		// A separated corpus keeps the two samples on a stable tokenizer path.
		// Repeating "A" without separators is often merged into a few BPE tokens.
		sample := strings.TrimSpace(strings.Repeat("x ", units))
		prompt := strings.ReplaceAll(template, "{{sample}}", sample)
		m, err := gw.CallMessages(ctx, gateway.CallRequest{
			Model: model, Prompt: prompt, Stream: gptThreshold,
			MaxTokens: 64, TimeoutSeconds: seconds, Validate: func(m gateway.Metrics) error {
				total := m.InputTokens + m.CacheCreation5m + m.CacheCreation1h + m.CacheRead
				if !m.UsagePresent || m.UsageInvalid || m.InputTokens < 0 || total <= 0 {
					return fmt.Errorf("上游回包缺少可用的输入用量或字段无效，请核查后补测")
				}
				return nil
			},
		})
		if err != nil {
			lastErr = fmt.Errorf("units=%d: %w", units, err)
			break
		}
		if m.Err != "" {
			lastErr = fmt.Errorf("units=%d: %s", units, m.Err)
			break
		}
		points = append(points, Point{N: len(prompt), Input: m.InputTokens, Total: m.InputTokens + m.CacheCreation5m + m.CacheCreation1h + m.CacheRead, Write: m.CacheCreation5m + m.CacheCreation1h})
		gw.PinProtocol(m.Protocol)
	}
	r := Result{Points: points, MaxScore: 10, Note: "两次独立采样估计固定开销。"}
	if len(points) != 2 {
		if gptThreshold && ctx.Err() != nil {
			return r, ctx.Err()
		}
		return r, fmt.Errorf("注入采样不足：%d/2 有效；%v", len(points), lastErr)
	}
	if points[0].Input+points[0].Write == 0 && points[1].Input+points[1].Write == 0 {
		r.Reliable = false
		r.Note += " 两个样本的输入都计为缓存，无法估计注入大小；请核查上游用量后补测。"
		return r, nil
	}
	var raw int
	r.Slope, raw = fit(points)
	r.Reliable = r.Slope > 0 && r.Slope <= 4 && raw >= 0 && raw <= 100000
	if r.Reliable {
		r.Inj = raw
		score := InjectionScore(r.Inj)
		r.Score = &score
		if gptThreshold {
			// Prefix comparison uses the original two points and reliability.
			// The cache scan has its own points and can only replace scoring.
			probe, err := measureGPTThreshold(ctx, gw, model, seconds)
			r.ThresholdProbe = &probe
			if ctx.Err() != nil {
				return r, ctx.Err()
			}
			if err != nil {
				// The two valid measurements already give this item a score.
				// The gateway's ordinary retry instructions don't apply here.
				detail := gateway.Redact(gateway.RedactSecret(err.Error(), gw.Key))
				detail = strings.TrimSuffix(detail, "；可查看响应记录后选择补测")
				detail = strings.ReplaceAll(detail, "”。请核对账号支持的客户端后补测", "”。请核对账号支持的客户端")
				probe.Note = fmt.Sprintf("GPT 缓存门槛检查未完成。%s。已保留两次前缀测量，不能在原报告补测。请核查上游后新建检测，只选“注入大小”重试。", detail)
			}
			if probe.Reliable {
				r.Inj, r.Score = probe.Inj, probe.Score
				r.Mode, r.Threshold, r.Nominal = probe.Mode, probe.Threshold, probe.Nominal
				r.Note = probe.Note + " 本项按缓存门槛检查结果计分，原两次测量仍供前缀对照。"
			} else {
				r.Note = probe.Note + " 本项仍按原两次测量估算。"
			}
		}
	} else {
		r.Note += " 两次用量不能可靠拟合固定开销，注入大小尚未确认；请核查上游用量后补测。"
	}
	return r, nil
}

// Claude routes can add a hidden system prefix and deduct it from usage, so
// the old two-sample intercept sees zero. The cache write threshold is the
// billable prefix needed to reach the provider minimum: 0.8/5m first writes at
// 512; 1.2/1h first writes near 368 because about 144 hidden tokens are not
// billed. Measure the first writing prefix and subtract it from the nominal.
func measureClaudeThreshold(ctx context.Context, gw gateway.Client, model string, seconds int) (Result, error) {
	nominal := claudeNominal(model)
	if gw.UseV12ProbeRules {
		nominal = gateway.ClaudeMinCacheTokens(model)
	}
	r := Result{MaxScore: 10, Mode: "cache_threshold", Nominal: nominal, Note: "Claude 按缓存首写阈值反推隐藏前缀。"}
	points := []Point{}
	probe := func(reps int) (int, error) {
		nonce := fmt.Sprintf("%x", time.Now().UnixNano())
		text := "cache threshold probe " + nonce + " " + strings.TrimSpace(strings.Repeat("cache threshold probe ", reps))
		m, err := gw.CallMessages(ctx, gateway.CallRequest{
			Model: model, Prompt: "Reply OK", MaxTokens: 4, TimeoutSeconds: seconds,
			System: []gateway.SystemBlock{{Text: text, CacheControl: &gateway.CacheControl{}}},
		})
		if err != nil {
			return 0, err
		}
		if m.Err != "" {
			return 0, fmt.Errorf("%s", m.Err)
		}
		write := m.CacheCreation5m + m.CacheCreation1h
		points = append(points, Point{N: len(text), Input: m.InputTokens, Total: m.InputTokens + write + m.CacheRead, Write: write})
		return write, nil
	}
	lo, hi, maxHi := 0, 200, 2400
	if nominal >= 4096 {
		hi, maxHi = 1500, 4800
	} else if nominal >= 2048 {
		hi = 600
	}
	wrote, err := probe(hi)
	if err != nil {
		return r, err
	}
	for wrote == 0 && hi < maxHi {
		lo, hi = hi, hi*2
		if gw.UseV12ProbeRules {
			hi = min(hi, maxHi)
		}
		wrote, err = probe(hi)
		if err != nil {
			return r, err
		}
	}
	if wrote == 0 {
		return r, fmt.Errorf("Claude 缓存首写未建立：前缀已到 %d 字符", hi)
	}
	threshold := wrote
	for lo+1 < hi {
		mid := (lo + hi) / 2
		w, e := probe(mid)
		if e != nil {
			return r, e
		}
		if w > 0 {
			hi, threshold = mid, w
		} else {
			lo = mid
		}
	}
	sort.Slice(points, func(i, j int) bool { return points[i].N < points[j].N })
	r.Points = points
	r.Threshold = threshold
	hidden := nominal - threshold
	if hidden < 8 {
		hidden = 0
	}
	if visible, ok := estimateVisibleInjection(points, nominal, lo == 0, 0.27); ok && visible > hidden {
		r.Mode = "visible_injection"
		r.Inj = visible
		score := InjectionScore(visible)
		r.Score = &score
		r.Reliable = true
		pMin := points[0]
		r.Note = fmt.Sprintf("Claude 探针最短请求（%d 字符）总输入已达 %d token（首写 %d），实测注入约 %d token。", pMin.N, pMin.Total, threshold, visible)
		return r, nil
	}
	r.Inj = hidden
	score := InjectionScore(hidden)
	r.Score = &score
	r.Reliable = true
	r.Note = fmt.Sprintf("Claude 按缓存首写阈值反推：首写 %d token，名义门槛 %d，隐藏 %d。", threshold, nominal, hidden)
	return r, nil
}

// estimateVisibleInjection detects relays that prepend a large billed
// system/context prefix (counted inside input + cache_read + cache_write),
// where cache_threshold alone would compute nominal - threshold < 0 and clamp
// to 0. Clean routes have ~15-50 tokens of protocol overhead, so a 200-token
// threshold avoids false positives while reliably catching visible injection.
func estimateVisibleInjection(points []Point, nominal int, hitFloor bool, fallbackSlope float64) (int, bool) {
	if len(points) == 0 {
		return 0, false
	}
	pMin := points[0]
	pMax := points[len(points)-1]
	visible := 0
	fitted := false
	if len(points) >= 2 && pMax.N > pMin.N {
		slope, intercept := fit([]Point{pMin, pMax})
		if slope > 0 && slope <= 1.2 && intercept > 0 {
			visible = intercept
			fitted = true
		}
	}
	if !fitted {
		minEst := -1
		for _, p := range points {
			expected := int(math.Round(float64(p.N)*fallbackSlope)) + 20
			est := p.Total - expected
			if minEst < 0 || est < minEst {
				minEst = est
			}
		}
		if minEst > 0 {
			visible = minEst
		}
	}
	if visible >= 200 || (hitFloor && pMin.Total >= nominal && visible >= 50) {
		return visible, true
	}
	return 0, false
}

var haikuGeneration = regexp.MustCompile(`^claude-(?:haiku[-.]([0-9]+)(?:[-.]|$)|([0-9]+)(?:[-.][0-9]+)?-haiku(?:[-.]|$))`)

func claudeNominal(model string) int {
	m := strings.ToLower(model)
	if strings.Contains(m, "haiku") {
		modelName := strings.TrimSpace(m[strings.IndexByte(m, '/')+1:])
		if parts := haikuGeneration.FindStringSubmatch(modelName); parts != nil {
			generation, err := strconv.Atoi(parts[1] + parts[2])
			if err == nil && generation >= 5 {
				return 512
			}
		}
		return 2048
	}
	if strings.Contains(m, "-4-") || strings.Contains(m, "-4.") {
		return 1024
	}
	return 512
}

func fit(points []Point) (float64, int) {
	if len(points) != 2 || points[1].N == points[0].N {
		return 0, 0
	}
	x1, x2 := float64(points[0].N), float64(points[1].N)
	y1, y2 := float64(points[0].Total), float64(points[1].Total)
	slope := (y2 - y1) / (x2 - x1)
	intercept := y1 - slope*x1
	return slope, int(math.Round(intercept))
}
