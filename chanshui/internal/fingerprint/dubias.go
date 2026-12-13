// Strict scoring adapted from Ikaleio/dubias dbd87fdc, sdk/go/{analysis,data}.go.
// Copyright (c) 2026 xqy2006. MIT license in data_ref/LM_DETECTOR_LICENSE.

package fingerprint

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
)

//go:embed shared_detector.bin
var detectorData []byte

type dubiasReference struct {
	bank     Bank
	detector *detector
}

// Keep the V15 identities and coefficients together. The server's mutable
// bank can include cached or custom references without matching calibration.
var loadDubias = sync.OnceValues(func() (*dubiasReference, error) {
	var b Bank
	if err := json.Unmarshal(bankGenerated, &b); err != nil {
		return nil, errors.New("安装包中的 Dubias 数字库无法读取，请核对安装包后补测")
	}
	return bindDubias(b, detectorData)
})

func bindDubias(b Bank, data []byte) (*dubiasReference, error) {
	if b.Source["detector_sha256"] != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return nil, errors.New("Dubias 排名器文件与安装包记录的摘要不符，请恢复同一版本的文件后补测")
	}
	d, err := decodeDetector(data)
	if err != nil {
		return nil, errors.New("安装包中的 Dubias 排名器无法读取，请核对安装包后补测")
	}
	if d.schema != "shared-detector-v2" || b.Source["built_at"] != d.bankBuiltAt ||
		b.Source["reference_sha256"] != d.sourceReferenceSHA256 || b.Numeric.MinimumValidNumbers != 80 ||
		len(b.Numeric.Models) != len(d.modelIDs) || len(d.responseCounts) != len(d.modelIDs) {
		return nil, errors.New("Dubias 数字库与排名器的版本或候选数量不符，请恢复同一版本后补测")
	}
	for i, m := range b.Numeric.Models {
		// The converter checks the original IDs before mapping. A renamed
		// Claude entry retains its upstream ID as its first alias.
		if (m.ID != d.modelIDs[i] && !slices.Contains(m.Aliases, d.modelIDs[i])) ||
			float64(m.ResponseCount) != d.responseCounts[i] {
			return nil, fmt.Errorf("Dubias 数字库第 %d 个候选的名称或样本数与排名器不符，请核对安装包后补测", i+1)
		}
	}
	if !d.calibrationMatches() {
		return nil, errors.New("Dubias 校准数据与排名器不符，无法计算置信度，请核对安装包后补测")
	}
	return &dubiasReference{bank: b, detector: d}, nil
}

// DubiasBank returns the read-only installed bank used by AttributeDubias.
func DubiasBank() (*Bank, error) {
	ref, err := loadDubias()
	if err != nil {
		return nil, err
	}
	return &ref.bank, nil
}

// AttributeDubias ranks exactly three accepted answers. An incomplete or
// non-model-like group has no results or probabilities. Errors indicate a
// broken reference, never permission to substitute the legacy algorithm.
func AttributeDubias(outputs []Output) (Attribution, error) {
	a := Attribution{Results: []Result{}, LowConfidence: true}
	ref, err := loadDubias()
	if err != nil {
		return a, err
	}
	if len(outputs) != 3 {
		return a, nil
	}
	numbers := make([][]int, 0, 3)
	for _, output := range outputs {
		n := output.ExpectedCount
		parsed := ParseNumbers(output.Text)
		if n < ref.bank.Numeric.MinimumValidNumbers || len(parsed) < MinimumNumbers(n, ref.bank.Numeric.MinimumValidNumbers) {
			continue
		}
		numbers = append(numbers, parsed[:min(len(parsed), n)])
	}
	a.UsedOutputs = len(numbers)
	if a.UsedOutputs < 3 || !dubiasModelLike(numbers) {
		return a, nil
	}
	scores, err := ref.detector.rankNumbers(numbers)
	if err != nil {
		return a, errors.New("Dubias 排名器未能计算本组数字的排名，请检查样本和安装包后补测")
	}
	probs := ref.detector.calibrate(scores)
	if len(probs) == 0 {
		return a, errors.New("Dubias 校准数据与排名不符，无法计算置信度，请核对安装包后补测")
	}
	counts := make([]int, NumDim)
	for _, row := range numbers {
		for _, n := range row {
			counts[n-NumMinValue]++
		}
	}
	for i, m := range ref.bank.Numeric.Models {
		a.Results = append(a.Results, Result{
			ModelID: m.ID, DisplayName: m.DisplayName, Family: m.Family,
			Score: scores[i], Prob: probs[i], JSSimilarity: jsSimilarity(counts, m.Counts),
		})
	}
	// Use stable raw-score order. Ties retain enrollment order, including
	// when two scores round to the same probability.
	sort.SliceStable(a.Results, func(i, j int) bool { return a.Results[i].Score > a.Results[j].Score })
	top := a.Results[0]
	a.TopModel, a.TopProb, a.Family = top.ModelID, top.Prob, top.Family
	a.LowConfidence = top.Prob < .6
	for i, m := range ref.bank.Numeric.Models {
		if m.Family == top.Family {
			a.FamilyName = m.FamilyName
			a.FamilyProb += probs[i]
		}
	}
	return a, nil
}
