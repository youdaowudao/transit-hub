package questions

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"strings"

	"github.com/kiss-kedaya/chanshui/internal/iq"
	"github.com/kiss-kedaya/chanshui/internal/knowledge"
)

func Expand(t string, values map[string]string) string {
	return placeholder.ReplaceAllStringFunc(t, func(s string) string { k := strings.TrimSuffix(strings.TrimPrefix(s, "{{"), "}}"); return values[k] })
}
func (g Generated) Preview() map[string]any {
	out := map[string]any{"definition": g.Definition, "seed": g.Seed, "prompt": g.Prompt, "expected": g.Expected, "tags": g.Tags}
	if len(g.Image) > 0 {
		out["image"] = "data:image/png;base64," + encodeImage(g.Image)
	}
	return out
}
func Generate(q Definition, seed int64) (Generated, error) {
	if e := Validate(q); e != nil {
		return Generated{}, e
	}
	g := Generated{Definition: Clone(q), Seed: seed, Prompt: q.Template, Expected: q.Judge.ExpectedText}
	if q.Judge.Type == "manual" {
		g.Expected = q.Judge.ReferenceAnswer
	}
	if q.Judge.Type == ModelIdentityJudge {
		g.Expected = ModelIdentityReference
		return g, nil
	}
	if native, ok := originalGeneration(q, seed); ok {
		g.Prompt, g.Tags, g.Image = native.Prompt, native.Tags, native.ImagePNG
		if q.Judge.Type == "legacy" || ((q.Judge.Type == "text" || q.Judge.Type == "number") && q.Judge.ExpectedFrom == "generator") {
			g.Expected = native.Answer
		}
		if q.Judge.Type == "number" && q.Judge.ExpectedFrom != "generator" {
			g.Expected = strconv.FormatFloat(q.Judge.ExpectedNumber, 'g', -1, 64)
		}
		return g, nil
	}
	if p, ok := OriginalKnowledge(q); ok {
		g.Prompt = p.Prompt()
		for _, choice := range p.Choices {
			if choice.Kind == "know" {
				g.Expected = choice.Letter
				break
			}
		}
		return g, nil
	}
	if description, ok := map[string]string{"claude_deep": "检查Claude的签名、提示词透传和高级能力；使用Messages，会发送额外请求。", "cache_force": "分别不带缓存参数、指定5分钟和1小时，检查缓存参数处理，会发送额外请求。", "gpt_official": "核对 Responses 接口的五种表现，最多另发 4 次请求，失败补试另计。只测所选账号，不改主站。通过也不能验明型号。", "token_inflation": "连续四轮核对输入和输出，必要时再测一轮。缺少用量时无法判断，本项不单独计分。", "deepseek_official": "检查DeepSeek系列接口行为与渠道特征；不适用时不发送专项请求。", "kimi_kvv": "检查Kimi系列接口行为与渠道特征；按代数和部署方式跳过不适用项。"}[q.Kind]; ok {
		g.Prompt = description
		return g, nil
	}
	r := rand.New(rand.NewSource(seed))
	values := map[string]string{}
	generatedExpected := ""
	switch Text(q.Parameters, "generator") {
	case "color_blind_v1":
		pairs := objects(q.Parameters["pairs"])
		p := pairs[r.Intn(len(pairs))]
		for _, k := range []string{"father", "daughter", "remark"} {
			values[k] = Text(p, k)
		}
		generatedExpected = "非亲生"
	case "candy_classic_v1", "candy_variant_v1":
		circ, star := [3]int{}, [3]int{}
		keys := []string{"ca", "ct", "cm", "sa", "st", "sm"}
		found := false
		for attempt := 0; attempt < 50; attempt++ {
			for i, k := range keys {
				n := Int(q.Parameters, k)
				if Text(q.Parameters, "generator") == "candy_variant_v1" {
					n = Int(q.Parameters, "min") + r.Intn(Int(q.Parameters, "max")-Int(q.Parameters, "min")+1)
				}
				values[k] = strconv.Itoa(n)
				if i < 3 {
					circ[i] = n
				} else {
					star[i-3] = n
				}
			}
			ans := iq.SolveCandy(circ, star)
			if Text(q.Parameters, "generator") == "candy_classic_v1" || ans != 21 {
				generatedExpected = strconv.Itoa(ans)
				found = true
				break
			}
		}
		if !found {
			return Generated{}, fmt.Errorf("糖果参数在50次以内无法生成有效变体，请扩大库存范围")
		}
		g.Tags = []string{fmt.Sprintf("库存:%d,%d,%d:%d,%d,%d", circ[0], circ[1], circ[2], star[0], star[1], star[2])}
	case "socks_v1":
		found := false
		for attempt := 0; attempt < 50; attempt++ {
			n := Int(q.Parameters, "colorsMin") + r.Intn(Int(q.Parameters, "colorsMax")-Int(q.Parameters, "colorsMin")+1)
			if attempt == 49 {
				n = Int(q.Parameters, "colorsMin")
			}
			counts := make([]int, n)
			pairs := 0
			for i := range counts {
				counts[i] = Int(q.Parameters, "stockMin") + r.Intn(Int(q.Parameters, "stockMax")-Int(q.Parameters, "stockMin")+1)
				if attempt == 49 {
					counts[i] = Int(q.Parameters, "stockMin")
				}
				pairs += counts[i] / 2
			}
			p := Int(q.Parameters, "pairsMin") + r.Intn(Int(q.Parameters, "pairsMax")-Int(q.Parameters, "pairsMin")+1)
			if attempt == 49 {
				p = Int(q.Parameters, "pairsMin")
			}
			if pairs < p {
				continue
			}
			worst := iq.SolveSocks(counts, p)
			if worst == 2*p+n-1 {
				continue
			}
			colors := append([]string{}, Strings(q.Parameters["colors"])...)
			r.Shuffle(len(colors), func(i, j int) { colors[i], colors[j] = colors[j], colors[i] })
			parts, ints := []string{}, []string{}
			for i, c := range counts {
				parts = append(parts, fmt.Sprintf("%s色袜子 %d 只", colors[i], c))
				ints = append(ints, strconv.Itoa(c))
			}
			values["color_count"] = strconv.Itoa(n)
			values["stocks"] = strings.Join(parts, "、")
			values["pair_count"] = strconv.Itoa(p)
			generatedExpected = strconv.Itoa(worst)
			g.Tags = []string{fmt.Sprintf("实例:%s:%d", strings.Join(ints, ","), p)}
			found = true
			break
		}
		if !found {
			return Generated{}, fmt.Errorf("袜子参数在50次以内无法生成可行且可区分的题目，请扩大范围")
		}
	case "chart_v1", "chart_v2":
		v2 := Text(q.Parameters, "generator") == "chart_v2"
		bars := "40"
		if v2 {
			bars = "20"
		}
		lines := Strings(q.Parameters["lines"])
		expanded := make([]string, 6)
		for i, line := range lines {
			expanded[i] = Expand(line, map[string]string{"bar_count": bars, "last_bar_id": "D" + bars})
		}
		q2, e := iq.HubChart(seed, expanded, v2)
		if e != nil {
			return Generated{}, e
		}
		g.Prompt = ""
		g.Image = q2.ImagePNG
		generatedExpected = q2.Answer
		g.Tags = q2.Tags
	case "fingerprint_numeric_v1":
		g.Prompt = NumericPrompt(q, 292+r.Intn(41), r)
	case "event_v1":
		var b strings.Builder
		b.WriteString(q.Template)
		b.WriteString("\n")
		for i, c := range objects(q.Parameters["choices"]) {
			fmt.Fprintf(&b, "%c. %s\n", 'A'+i, Text(c, "text"))
			if Text(c, "kind") == "know" {
				g.Expected = string(rune('A' + i))
			}
		}
		b.WriteString("仅凭已有知识回答，禁止联网或工具；最后单独一行以“最终答案: ”给出选项字母。无法确认请选择不知道的选项。")
		g.Prompt = b.String()
	}
	if q.Kind == "iq" {
		g.Prompt = Expand(q.Template, values) + "\n" + AnswerTail
	}
	// Generators always compute their own solution for reproducible parameters,
	// but only the selected local judge decides which answer belongs to this
	// report. A hidden/stale generator checkbox must not override manual mode.
	if q.Kind == "iq" || q.Kind == "vision" {
		switch q.Judge.Type {
		case "manual":
			g.Expected = q.Judge.ReferenceAnswer
		case "text":
			g.Expected = q.Judge.ExpectedText
			if q.Judge.ExpectedFrom == "generator" {
				g.Expected = generatedExpected
			}
		case "number":
			g.Expected = strconv.FormatFloat(q.Judge.ExpectedNumber, 'g', -1, 64)
			if q.Judge.ExpectedFrom == "generator" {
				g.Expected = generatedExpected
			}
		case "legacy":
			if generatedExpected != "" {
				g.Expected = generatedExpected
			}
		}
	}
	return g, nil
}
func previousGenerator(q Definition) (string, bool) {
	var id string
	switch Text(q.Parameters, "generator") {
	case "chart_v1":
		id = "vision"
	case "native_iq_v11":
		id = "Q9"
	default:
		return "", false
	}
	previous, ok := PreviousPreset(id)
	return id, ok && previous.Kind == q.Kind && sameGeneratorInput(q, previous)
}

func Compatible(q Definition) bool {
	if _, ok := previousGenerator(q); ok {
		return true
	}
	for _, p := range Presets() {
		if p.Kind != q.Kind || Text(p.Parameters, "generator") != Text(q.Parameters, "generator") {
			continue
		}
		if q.Kind == "fingerprint_behavior" && Int(p.Parameters, "slot") != Int(q.Parameters, "slot") {
			continue
		}
		if sameGeneratorInput(q, p) {
			return true
		}
	}
	return false
}

func sameGeneratorInput(q, preset Definition) bool {
	type input struct {
		Template   string
		Parameters map[string]any
	}
	a, _ := json.Marshal(input{q.Template, q.Parameters})
	b, _ := json.Marshal(input{preset.Template, preset.Parameters})
	return string(a) == string(b)
}

func NumericPrompt(q Definition, count int, r *rand.Rand) string {
	values := map[string]string{"count": strconv.Itoa(count), "min": "1", "max": "355"}
	for _, pair := range [][2]string{{"opening", "openings"}, {"action", "actions"}, {"ending", "endings"}, {"separatorHint", "separatorHints"}} {
		a := Strings(q.Parameters[pair[1]])
		values[pair[0]] = a[r.Intn(len(a))]
	}
	return Expand(q.Template, values)
}

// OriginalQuestion never applies the original ID-based judge to a custom ID.
func OriginalQuestion(q Definition, seed int64) (iq.Question, bool) {
	if !IsOriginalQuestion(q) {
		return iq.Question{}, false
	}
	return originalGeneration(q, seed)
}
func OriginalKnowledge(q Definition) (knowledge.Probe, bool) {
	if q.Kind != "knowledge" || !strings.HasPrefix(q.ID, "knowledge:") {
		return knowledge.Probe{}, false
	}
	preset, ok := Preset(q.ID)
	if !ok || !sameGeneratorInput(q, preset) {
		return knowledge.Probe{}, false
	}
	return knowledge.Anchor(strings.TrimPrefix(q.ID, "knowledge:"))
}

// MatchesCurrentKnowledge checks the frozen knowledge questions only.
func MatchesCurrentKnowledge(defs []Generated) bool {
	return matchesKnowledge(defs, knowledge.CurrentAnchors())
}

func MatchesModelKnowledge(defs []Generated) bool {
	return matchesKnowledge(defs, knowledge.ModelAnchors())
}

func MatchesModelDefinitions(defs []Definition) bool {
	generated := make([]Generated, 0, len(defs))
	for _, def := range defs {
		if def.Kind != "knowledge" {
			continue
		}
		p, ok := OriginalKnowledge(def)
		if !ok {
			return false
		}
		generated = append(generated, Generated{Definition: def, Prompt: p.Prompt()})
	}
	return MatchesModelKnowledge(generated)
}

func MatchesPreviousKnowledge(defs []Generated) bool {
	return matchesKnowledge(defs, knowledge.PreviousAnchors())
}

func matchesKnowledge(defs []Generated, bank []knowledge.Probe) bool {
	ids := make(map[string]bool)
	for _, q := range defs {
		if q.Definition.Kind != "knowledge" {
			continue
		}
		p, ok := OriginalKnowledge(q.Definition)
		if !ok || q.Prompt != p.Prompt() || ids[p.ID] {
			return false
		}
		ids[p.ID] = true
	}
	if len(ids) != len(bank) {
		return false
	}
	for _, p := range bank {
		if !ids[p.ID] {
			return false
		}
	}
	return true
}

func IsOriginalQuestion(q Definition) bool {
	if q.Judge.Type != "legacy" || (q.Kind != "iq" && q.Kind != "vision") || !Compatible(q) {
		return false
	}
	_, ok := Preset(q.ID)
	return ok
}

func originalGeneration(q Definition, seed int64) (iq.Question, bool) {
	if q.Kind != "iq" && q.Kind != "vision" {
		return iq.Question{}, false
	}
	if id, ok := previousGenerator(q); ok {
		return iq.LegacyPaperQuestion(rand.New(rand.NewSource(seed)), id)
	}
	for _, preset := range Presets() {
		if preset.Kind == q.Kind && sameGeneratorInput(q, preset) {
			return iq.PaperQuestion(rand.New(rand.NewSource(seed)), preset.ID)
		}
	}
	return iq.Question{}, false
}
