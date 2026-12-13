package astravideo

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type Evidence struct {
	Read           string       `json:"read"`
	Joint          string       `json:"joint"`
	VisualSegments int          `json:"visualSegments"`
	AudioSegments  int          `json:"audioSegments"`
	Reads          []ReadRecord `json:"reads"`
}

type ReadRecord struct {
	Round      int       `json:"round"`
	Type       string    `json:"type"`
	Start      *float64  `json:"start,omitempty"`
	End        *float64  `json:"end,omitempty"`
	Frames     []float64 `json:"frames,omitempty"`
	Crop       []int     `json:"crop,omitempty"`
	AudioStart *float64  `json:"audioStart,omitempty"`
	AudioEnd   *float64  `json:"audioEnd,omitempty"`
	State      string    `json:"state"`
}

// Count only media that was followed by a complete response. Keep the
// original read order for display, merging only the audio sample intervals.
func (e *Evidence) count() {
	var cards [4]bool
	var intervals [][2]int
	for i := range e.Reads {
		r := &e.Reads[i]
		if r.State == "requested" {
			r.Frames, r.Crop, r.AudioStart, r.AudioEnd = nil, nil, nil, nil
		}
		if r.State != "confirmed" {
			continue
		}
		if len(r.Frames) > 0 {
			e.Read = "pass"
		}
		c := r.Crop
		if len(c) == 4 && c[0] < 480 && c[0]+c[2] > 160 && c[1] < 300 && c[1]+c[3] > 60 {
			for _, t := range r.Frames {
				cards[int(t)/2] = true
			}
		}
		if r.AudioStart != nil {
			intervals = append(intervals, [2]int{sample(*r.AudioStart), sample(*r.AudioEnd)})
		}
	}
	slices.SortFunc(intervals, func(a, b [2]int) int { return a[0] - b[0] })
	e.AudioSegments, e.VisualSegments = 0, 0
	for k, ok := range cards {
		if ok {
			e.VisualSegments++
		}
		until := k*2*rate + 9600
		for _, s := range intervals {
			if s[0] > until {
				break
			}
			until = max(until, s[1])
		}
		if until >= k*2*rate+38400 {
			e.AudioSegments++
		}
	}
}

var answerForm = regexp.MustCompile(`^([0-9]{2})(?: +| *[,，] *)([0-9]{2})(?: +| *[,，] *)([0-9]{2})(?: +| *[,，] *)([0-9]{2})$`)

func (e *Evidence) grade(answer, expected string) error {
	if e.Read != "pass" {
		return errors.New("未收到取帧结果的完整响应，无法确认视频读取。请查看读取记录后补测。")
	}
	if e.VisualSegments < 4 || e.AudioSegments < 3 {
		return fmt.Errorf("已读到 %d 段数字画面，完整返回 %d 段声音。核对需要四段画面和至少三段完整声音。请查看读取记录后补测。", e.VisualSegments, e.AudioSegments)
	}
	normalized := strings.Map(func(r rune) rune {
		if r >= '０' && r <= '９' {
			return r - '０' + '0'
		}
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(answer))
	match := answerForm.FindStringSubmatch(normalized)
	if match == nil {
		return errors.New("未收到仅含四组两位数的明确答复，无法核对顺序。请查看模型答复后补测。")
	}
	e.Joint = "fail"
	if strings.Join(match[1:], " ") == expected {
		e.Joint = "pass"
	}
	return nil
}
