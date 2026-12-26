package upstream

import (
	"testing"
	"time"

	"transithub/backend/internal/modules/notifications"
)

func TestRateScopeUnconfirmedBindingDoesNotAlarmEntireSite(t *testing.T) {
	bindings := []RateNoticeBinding{{AccountID: "7", KeyID: "k", Status: "active"}}
	group := GroupInfo{ID: "9", Name: "Unrelated"}
	if got := classifyRateNotice(group, bindings); got.level != notifications.LevelNormal {
		t.Fatalf("no current or registered group can tie this account to the change: level=%v, want normal", got.level)
	}
}
func TestRateScopeEachConfirmedKeyCanTriggerUrgent(t *testing.T) {
	bindings := []RateNoticeBinding{{AccountID: "7", KeyID: "a", Status: "active"}, {AccountID: "7", KeyID: "b", Status: "active"}}
	at := time.Now()
	for i, id := range []string{"1", "2"} {
		bindings[i].UpstreamGroupID = id
		bindings[i].State = "verified"
		bindings[i].VerifiedAt = &at
	}
	for id, want := range map[string]notifications.Level{"1": notifications.LevelUrgent, "2": notifications.LevelUrgent, "3": notifications.LevelNormal} {
		if got := classifyRateNotice(GroupInfo{ID: id}, bindings); got.level != want {
			t.Errorf("group %s: got %v want %v", id, got.level, want)
		}
	}
}
