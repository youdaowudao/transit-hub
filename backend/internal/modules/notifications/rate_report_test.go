package notifications

import (
	"reflect"
	"testing"
	"time"
)

func TestRateReportCalendar(t *testing.T) {
	day := time.Date(2031, 1, 1, 0, 0, 0, 0, rateZone)
	for _, tc := range []struct {
		start, end string
		hours      int
		at         time.Duration
		clocks     []string
	}{
		{"09:00", "24:00", 4, 9*time.Hour - time.Nanosecond, []string{}},
		{"09:00", "24:00", 4, 9 * time.Hour, []string{"09:00"}},
		{"09:00", "24:00", 4, 24 * time.Hour, []string{"09:00", "13:00", "17:00", "21:00"}},
		{"09:00", "24:00", 5, 24 * time.Hour, []string{"09:00", "14:00", "19:00"}},
		{"09:00", "24:00", 6, 24 * time.Hour, []string{"09:00", "15:00", "21:00"}},
		{"09:30", "17:30", 4, 24 * time.Hour, []string{"09:30", "13:30"}},
		{"00:00", "24:00", 24, 0, []string{"00:00"}},
	} {
		schedule := RateSchedule{Start: tc.start, End: tc.end, IntervalHours: tc.hours}
		slots, from := rateReportSlots(day, schedule, day.Add(tc.at).UTC())
		clocks := []string{}
		if from.Before(day.Add(-24*time.Hour)) || !from.Before(day) {
			t.Fatalf("previous cutoff outside yesterday: %v", from)
		}
		for _, slot := range slots {
			if !slot.From.Equal(from) || !slot.Until.After(from) {
				t.Fatalf("gap in %v", slots)
			}
			clocks = append(clocks, slot.Until.Format("15:04"))
			from = slot.Until
		}
		if !reflect.DeepEqual(clocks, tc.clocks) {
			t.Errorf("got %v want %v", clocks, tc.clocks)
		}
	}
	for _, s := range []RateSchedule{
		{Start: "24:00", End: "24:00", IntervalHours: 1}, {Start: "", End: "22:00", IntervalHours: 1},
		{Start: "09:00", End: "09:00", IntervalHours: 1}, {Start: "11:00", End: "09:00", IntervalHours: 1},
		{Start: "00:00", End: "24:01", IntervalHours: 1}, {Start: "09:00", End: "23:00", IntervalHours: 0},
		{Start: "09:00", End: "23:00", IntervalHours: 25},
	} {
		if _, _, ok := s.minutes(); ok {
			t.Errorf("accepted invalid schedule %+v", s)
		}
	}
}

func TestRateReportAmountsUseOnlyPairedRecordedValues(t *testing.T) {
	row := func(raw string, details ...Detail) rateItem {
		return rateReportItem(Notice{Content: Content{Title: "已接入分组涨价", Details: append([]Detail{{"上游倍率", raw}}, details...)}})
	}
	down := row("1×变为0.5×", Detail{"变动前成本", "0.1"}, Detail{"变动后成本", "0.05"})
	if down.Unit != "cost" || *down.Before != 0.1 || *down.After != 0.05 || down.Direction != "down" || *down.Percent != -50 {
		t.Fatal("did not use historical cost pair or compared title")
	}
	zero := row("0×变为1×", Detail{"变动前成本", "0"})
	if zero.Unit != "raw" || *zero.After != 1 || zero.Direction != "up" || zero.Percent != nil {
		t.Fatal("mixed raw rates and costs or divided by zero")
	}
	unknown := row("没有历史值", Detail{"变动前成本", "0.1"}, Detail{"变动后成本", "NaN"})
	if unknown.Unit != "unknown" || unknown.Direction != "unknown" || unknown.Before != nil || unknown.After != nil || unknown.Percent != nil || unknown.Basis != "资料不全，请看原通知" {
		t.Fatal("incomplete history treated as a known rate")
	}
}
