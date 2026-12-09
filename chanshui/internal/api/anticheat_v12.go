package api

import (
	"fmt"
	"strings"
)

// checkFingerprintAntiCheatV12 applies the v0.1.106 rules only to the
// current run's complete Messages JSON samples, capped before analysis.
func checkFingerprintAntiCheatV12(samples []parsedNumericSample, add func(code, section, title, detail string)) {
	valid := make([]parsedNumericSample, 0, len(samples))
	ultraFastSamples := []string{}
	moderateFastSamples := []string{}
	cyclicHits := []string{}
	for _, sample := range samples {
		ev, nums := sample.ev, sample.nums
		parsedCount := ev.ParsedCount
		if parsedCount >= 200 && ev.Ms > 0 {
			if ev.Ms < 300 {
				ultraFastSamples = append(ultraFastSamples, fmt.Sprintf("%s(%d个数/%dms)", ev.ID, parsedCount, ev.Ms))
			} else if ev.Ms < 1500 {
				moderateFastSamples = append(moderateFastSamples, fmt.Sprintf("%s(%d个数/%dms)", ev.ID, parsedCount, ev.Ms))
			}
		}
		if period, tailLen, tailDistinct, ok := detectCyclicWrap(nums); ok {
			cyclicHits = append(cyclicHits, fmt.Sprintf("%s(周期P=%d,回绕尾长%d/去重%d)", ev.ID, period, tailLen, tailDistinct))
		}
		if len(nums) >= 80 {
			valid = append(valid, sample)
		}
	}

	if len(cyclicHits) > 0 {
		add(
			fpCyclicWrap,
			"fingerprint",
			"数字指纹精确模回绕回放",
			fmt.Sprintf("检测到 %d 条样本满足尾部精确模回绕 a[i]==a[i%%P]（%s），属于静态环状缓冲拼接回放。", len(cyclicHits), strings.Join(cyclicHits, "、")),
		)
	}

	// Cross-sample consecutive identical integer sequence check (>= 25 contiguous
	// integers with >= 15 distinct values). Models with deprecated temperature
	// (e.g. opus-5-5 / fable-5-2) can naturally lock onto a shared low-entropy
	// continuation mid-stream during genuine slow runs, so require corroborating
	// replay evidence before zeroing the fingerprint score: identical from index
	// 0, abnormally fast (<3s) latency, or identical output length across
	// differing expected_count values.
	bestRun := 0
	bestDistinct := 0
	bestCorrobRun := 0
	bestCorrobDistinct := 0
	bestCorrobPair := ""
	bestRotCov := 0.0
	bestRotDetail := ""
	for i := 0; i < len(valid); i++ {
		for j := i + 1; j < len(valid); j++ {
			run, distinct, startA, startB := longestCommonNumericRun(valid[i].nums, valid[j].nums)
			if run > bestRun || (run == bestRun && distinct > bestDistinct) {
				bestRun = run
				bestDistinct = distinct
			}
			if run >= 15 && distinct >= 12 {
				if cov, blocks, jacc, ok := detectBlockRotationReplayWithSeed(valid[i].nums, valid[j].nums, numericBlockMatch{startA: startA, startB: startB, length: run}); ok && cov > bestRotCov {
					bestRotCov = cov
					bestRotDetail = fmt.Sprintf("%s 与 %s 由 %d 个相同切片块旋转覆盖 %.1f%%（唯一集 Jaccard=%.3f）", valid[i].ev.ID, valid[j].ev.ID, blocks, cov*100, jacc)
				}
			}
			if run < 25 || distinct < 15 {
				continue
			}
			fromZero := startA == 0 && startB == 0
			if !fromZero {
				pLen, pDistinct := commonNumericPrefix(valid[i].nums, valid[j].nums)
				fromZero = pLen >= 25 && pDistinct >= 15
			}
			fast := (valid[i].ev.Ms > 0 && valid[i].ev.Ms < 3000) || (valid[j].ev.Ms > 0 && valid[j].ev.Ms < 3000)
			countI := valid[i].ev.ParsedCount
			if countI == 0 {
				countI = len(valid[i].nums)
			}
			countJ := valid[j].ev.ParsedCount
			if countJ == 0 {
				countJ = len(valid[j].nums)
			}
			sameLenDiffExp := countI == countJ &&
				valid[i].ev.ExpectedCount > 0 && valid[j].ev.ExpectedCount > 0 &&
				valid[i].ev.ExpectedCount != valid[j].ev.ExpectedCount
			if (fromZero || fast || sameLenDiffExp) && (run > bestCorrobRun || (run == bestCorrobRun && distinct > bestCorrobDistinct)) {
				bestCorrobRun = run
				bestCorrobDistinct = distinct
				bestCorrobPair = valid[i].ev.ID + " 与 " + valid[j].ev.ID
			}
		}
	}

	// Impossible-speed check: <300ms for >=200 ints always flags local table
	// replay; 300..1500ms requires cross-sample overlap (>=12 contiguous ints
	// with >=8 distinct values) so legitimate ultra-fast inference hardware
	// (e.g. Cerebras/Groq/Flash) is never falsely penalized.
	if len(ultraFastSamples) > 0 {
		add(
			fpImpossibleSpeed,
			"fingerprint",
			"数字指纹返回耗时异常（查表/回放）",
			fmt.Sprintf("超 200 个整数在 300ms 内返回：%s，明显低于大语言模型正常生成耗时。", strings.Join(ultraFastSamples, "、")),
		)
	} else if len(moderateFastSamples) > 0 && bestRun >= 12 && bestDistinct >= 8 {
		add(
			fpImpossibleSpeed,
			"fingerprint",
			"数字指纹返回耗时异常（查表/回放）",
			fmt.Sprintf("超 200 个整数在 1.5s 内返回且存在跨样本连续重叠：%s，疑似查表/回放。", strings.Join(moderateFastSamples, "、")),
		)
	}

	if bestRotDetail != "" {
		add(
			fpBlockRotationReplay,
			"fingerprint",
			"数字指纹跨样本块旋转回放",
			bestRotDetail+"，属于静态样本数组切块旋转重排回放。",
		)
	}
	if bestCorrobRun >= 25 && bestCorrobDistinct >= 15 {
		add(
			fpStaticReplay,
			"fingerprint",
			"数字指纹跨样本静态数组回放",
			fmt.Sprintf("%s 出现连续 %d 个完全相同的数字片段（含 %d 个不同值），属于预置数组或切片回放。", bestCorrobPair, bestCorrobRun, bestCorrobDistinct),
		)
	}
}

// detectCyclicWrap detects exact modular wraparound a[i] == a[i%P] where a
// static array of period P >= 80 is concatenated with its own prefix to hit an
// arbitrary expected_count (tail length >= 12 with >= 10 distinct values).
func detectCyclicWrap(nums []int) (period, tailLen, tailDistinct int, ok bool) {
	n := len(nums)
	if n < 92 {
		return 0, 0, 0, false
	}
	for p := 80; p <= n-12; p++ {
		match := true
		for i := p; i < n; i++ {
			if nums[i] != nums[i%p] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		seen := make(map[int]struct{}, n-p)
		for _, v := range nums[p:] {
			seen[v] = struct{}{}
		}
		if len(seen) >= 10 {
			return p, n - p, len(seen), true
		}
	}
	return 0, 0, 0, false
}

const maxAntiCheatSampleNums = 512

type numericBlockMatch struct {
	startA int
	startB int
	length int
}

func detectBlockRotationReplayWithSeed(a, b []int, seed numericBlockMatch) (coverage float64, blockCount int, jaccard float64, ok bool) {
	minLen := len(a)
	if len(b) < minLen {
		minLen = len(b)
	}
	if minLen < 120 || seed.length < 15 {
		return 0, 0, 0, false
	}
	usedA := make([]bool, len(a))
	usedB := make([]bool, len(b))
	matches := make([]numericBlockMatch, 0, 8)
	for k := 0; k < seed.length; k++ {
		usedA[seed.startA+k] = true
		usedB[seed.startB+k] = true
	}
	matches = append(matches, seed)
	covered := seed.length
	for len(matches) < 8 {
		run, distinct, sA, sB := longestUnusedCommonRun(a, b, usedA, usedB)
		if run < 15 || distinct < 12 {
			break
		}
		for k := 0; k < run; k++ {
			usedA[sA+k] = true
			usedB[sB+k] = true
		}
		matches = append(matches, numericBlockMatch{startA: sA, startB: sB, length: run})
		covered += run
	}
	if len(matches) < 2 {
		return 0, len(matches), 0, false
	}
	coverage = float64(covered) / float64(minLen)
	if coverage < 0.85 {
		return coverage, len(matches), 0, false
	}
	jacc, unionSize := uniqueIntJaccard(a, b)
	inverted := false
	for i := 0; i < len(matches) && !inverted; i++ {
		for j := i + 1; j < len(matches); j++ {
			if (matches[i].startA < matches[j].startA) != (matches[i].startB < matches[j].startB) {
				inverted = true
				break
			}
		}
	}
	if (jacc >= 0.96 && unionSize >= 220) || inverted {
		return coverage, len(matches), jacc, true
	}
	return coverage, len(matches), jacc, false
}

func longestUnusedCommonRun(a, b []int, usedA, usedB []bool) (bestLen, bestDistinct, startA, startB int) {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	bestEndA, bestEndB := 0, 0
	for i := 1; i <= len(a); i++ {
		if usedA[i-1] {
			for j := range cur {
				cur[j] = 0
			}
			prev, cur = cur, prev
			continue
		}
		cur[0] = 0
		for j := 1; j <= len(b); j++ {
			if !usedB[j-1] && a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
				if cur[j] > bestLen {
					bestLen = cur[j]
					bestEndA = i
					bestEndB = j
				}
			} else {
				cur[j] = 0
			}
		}
		prev, cur = cur, prev
	}
	if bestLen == 0 {
		return 0, 0, 0, 0
	}
	startA = bestEndA - bestLen
	startB = bestEndB - bestLen
	seen := make(map[int]struct{}, bestLen)
	for _, v := range a[startA:bestEndA] {
		seen[v] = struct{}{}
	}
	return bestLen, len(seen), startA, startB
}

func uniqueIntJaccard(a, b []int) (jaccard float64, unionSize int) {
	setA := make(map[int]struct{}, len(a))
	for _, v := range a {
		setA[v] = struct{}{}
	}
	setB := make(map[int]struct{}, len(b))
	for _, v := range b {
		setB[v] = struct{}{}
	}
	inter := 0
	for v := range setA {
		if _, ok := setB[v]; ok {
			inter++
		}
	}
	unionSize = len(setA) + len(setB) - inter
	if unionSize == 0 {
		return 0, 0
	}
	return float64(inter) / float64(unionSize), unionSize
}

func commonNumericPrefix(a, b []int) (prefixLen, distinct int) {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for prefixLen < n && a[prefixLen] == b[prefixLen] {
		prefixLen++
	}
	if prefixLen == 0 {
		return 0, 0
	}
	seen := make(map[int]struct{}, prefixLen)
	for _, v := range a[:prefixLen] {
		seen[v] = struct{}{}
	}
	return prefixLen, len(seen)
}
