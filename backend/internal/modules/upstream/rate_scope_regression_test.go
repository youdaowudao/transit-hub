package upstream

import (
	"testing"

	"transithub/backend/internal/modules/notifications"
)

func TestRateScopeUnconfirmedBindingDoesNotAlarmEntireSite(t *testing.T) {
	bindings := []RateNoticeBinding{{AccountID: "7", KeyID: "k", Status: "active"}}
	group := GroupInfo{ID: "9", Name: "Unrelated"}
	if got := classifyRateNotice(group, bindings, nil); got.level != notifications.LevelNormal {
		t.Fatalf("no current or registered group can tie this account to the change: level=%v, want normal", got.level)
	}
}
func TestRateScopeEachConfirmedKeyCanTriggerUrgent(t *testing.T) {
	bindings := []RateNoticeBinding{{AccountID: "7", KeyID: "a", Status: "active"}, {AccountID: "7", KeyID: "b", Status: "active"}}
	actual := map[string]RateNoticeKeyAssignment{"a": {Confirmed: true, GroupID: "1"}, "b": {Confirmed: true, GroupID: "2"}}
	for id, want := range map[string]notifications.Level{"1": notifications.LevelUrgent, "2": notifications.LevelUrgent, "3": notifications.LevelNormal} {
		if got := classifyRateNotice(GroupInfo{ID: id}, bindings, actual); got.level != want {
			t.Errorf("group %s: got %v want %v", id, got.level, want)
		}
	}
}
