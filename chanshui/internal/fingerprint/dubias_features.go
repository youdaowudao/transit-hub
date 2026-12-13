// Adapted from Ikaleio/dubias dbd87fdc, sdk/go/features.go.
// Copyright (c) 2026 xqy2006. MIT license in data_ref/LM_DETECTOR_LICENSE.

package fingerprint

import "math"

// Positional head (shared/positional.ts). Block order is part of the detector format.

var positionalWeights = [4]float64{.6, .15, .125, .125}

var positionalScales = [4]float64{
	math.Sqrt(positionalWeights[0]), math.Sqrt(positionalWeights[1]),
	math.Sqrt(positionalWeights[2]), math.Sqrt(positionalWeights[3]),
}

var centres = func() [24]float64 {
	var c [24]float64
	for i := range c {
		c[i] = 1 + float64(i)*354/23
	}
	return c
}()

var lags = [...]int{1, 2, 3, 5, 8, 13, 21, 34}

func fraction(length int, test func(int) bool) float64 {
	hits := 0
	for i := range length {
		if test(i) {
			hits++
		}
	}
	return float64(hits) / float64(length)
}

func positionKernel(x []int) []float64 {
	n := float64(len(x))
	out := make([]float64, 34*3)
	var features [34]float64
	for position, value := range x {
		t := (float64(position)+.5)*2/n - 1
		basis := [3]float64{t, .5 * (float64(3*t*t) - 1), .5 * (float64(5*math.Pow(t, 3)) - float64(3*t))}
		v := float64(value)
		for k, centre := range centres {
			d := (v - centre) / 20
			features[k] = math.Exp(-.5 * (d * d))
		}
		for digit := range 10 {
			features[24+digit] = 0
			if digit == value%10 {
				features[24+digit] = 1
			}
		}
		for k, weight := range features {
			for j, b := range basis {
				out[k*3+j] += weight * b / n
			}
		}
	}
	return out
}

func centredTransitions(out []float64, symbols []int, bins int) []float64 {
	joint := make([]float64, bins*bins)
	for i := range joint {
		joint[i] = .5
	}
	total := float64(len(symbols)-1) + .5*float64(bins*bins)
	for i := 1; i < len(symbols); i++ {
		joint[symbols[i-1]*bins+symbols[i]]++
	}
	for i := range joint {
		joint[i] /= total
	}
	rows := make([]float64, bins)
	for a := range bins {
		s := 0.0
		for _, v := range joint[a*bins : a*bins+bins] {
			s += v
		}
		rows[a] = s
	}
	columns := make([]float64, bins)
	for b := range bins {
		s := 0.0
		for a := range bins {
			s += joint[a*bins+b]
		}
		columns[b] = s
	}
	for i, v := range joint {
		out = append(out, v-float64(rows[i/bins]*columns[i%bins]))
	}
	return out
}

func sign(v int) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func sequenceFeatures(x []int) []float64 {
	n := len(x)
	xf := make([]float64, n)
	for i, v := range x {
		xf[i] = float64(v)
	}
	m := mean(xf)
	variance := 0.0
	for _, v := range xf {
		variance += float64((v - m) * (v - m))
	}
	sd := math.Max(math.Sqrt(variance/float64(n)), 1)
	s := make([]float64, n)
	for i, v := range xf {
		s[i] = (v - m) / sd
	}
	out := make([]float64, 0, len(lags)*6+64+100+5+3)
	d := make([]int, n)
	for _, lag := range lags {
		count := n - lag
		d := d[:count]
		for i := range d {
			d[i] = x[i+lag] - x[i]
		}
		products, absolute := 0.0, 0.0
		for i := range count {
			products += float64(s[i+lag] * s[i])
		}
		for _, v := range d {
			absolute += float64(abs(v))
		}
		out = append(out, products/float64(count), absolute/float64(count)/355,
			fraction(count, func(i int) bool { return d[i] > 0 }),
			fraction(count, func(i int) bool { return d[i] == 0 }),
			fraction(count, func(i int) bool { return abs(d[i]) <= 5 }),
			fraction(count, func(i int) bool { return abs(d[i]) <= 20 }))
	}
	symbols := make([]int, n)
	for i, v := range x {
		symbols[i] = min(7, (v-1)*8/355)
	}
	out = centredTransitions(out, symbols, 8)
	for i, v := range x {
		symbols[i] = v % 10
	}
	out = centredTransitions(out, symbols, 10)
	difference := d[:n-1]
	zStep := make([]float64, n-1)
	for i := range n - 1 {
		difference[i] = x[i+1] - x[i]
		zStep[i] = math.Abs(s[i+1] - s[i])
	}
	out = append(out,
		fraction(n-2, func(i int) bool { return sign(difference[i+1]) == sign(difference[i]) }),
		fraction(n-2, func(i int) bool { return difference[i+1] == difference[i] }),
		fraction(n-1, func(i int) bool { return x[i]%10 == x[i+1]%10 }),
		fraction(n-1, func(i int) bool { return zStep[i] > 1 }),
		fraction(n-1, func(i int) bool { return zStep[i] > 2 }))
	for i, v := range x {
		symbols[i] = min(15, (v-1)*16/355)
	}
	for _, width := range [...]int{4, 8, 16} {
		sum := 0.0
		for i := 0; i+width <= n; i++ {
			var seen uint16
			for _, b := range symbols[i : i+width] {
				seen |= 1 << b
			}
			sum += float64(popcount(seen)) / float64(width)
		}
		out = append(out, sum/float64(n-width+1))
	}
	return out
}

func popcount(v uint16) int {
	c := 0
	for ; v != 0; v &= v - 1 {
		c++
	}
	return c
}

// positionalDecision returns the per-answer decision values over identities.
func positionalDecision(numbers []int, head *positionalHead) []float64 {
	parts := [4][]float64{
		HellingerFeature(CountNumbers(numbers)), OrderedBlockFeature(numbers),
		positionKernel(numbers), sequenceFeatures(numbers),
	}
	size := 0
	for _, block := range parts {
		size += len(block)
	}
	x := make([]float64, 0, size)
	for j, block := range parts {
		p := head.params[j]
		start := len(x)
		sumSquares := 0.0
		for i, v := range block {
			scaled := (v - p.mean[i]) / p.scale[i]
			sumSquares += float64(scaled * scaled)
			x = append(x, scaled)
		}
		length := math.Max(math.Sqrt(sumSquares), 1e-12)
		for i := start; i < len(x); i++ {
			x[i] = x[i] / length * positionalScales[j]
		}
	}
	out := make([]float64, len(head.weights))
	for k, row := range head.weights {
		s := head.bias[k]
		for i, w := range row {
			s += float64(w * x[i])
		}
		out[k] = s
	}
	return out
}
