package handler

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseRoomRouteDecisionRemind(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	fireAt := time.Now().In(loc).Add(10 * time.Minute).Truncate(time.Second)
	raw, _ := json.Marshal(map[string]any{
		"action": "remind",
		"agents": []string{},
		"reminder": map[string]any{
			"text":     "喝水",
			"fire_at":  fireAt.Format(time.RFC3339),
			"timezone": "Asia/Shanghai",
		},
	})
	d, err := parseRoomRouteDecision(string(raw))
	if err != nil {
		t.Fatalf("valid reminder rejected: %v", err)
	}
	if d.Action != "remind" || d.Reminder == nil || d.Reminder.Text != "喝水" {
		t.Fatalf("parsed reminder = %+v", d)
	}

	bad := []string{
		`{"action":"remind","agents":[]}`,
		`{"action":"remind","agents":["冬狮郎-接单"],"reminder":{"text":"喝水","fire_at":"` + fireAt.Format(time.RFC3339) + `"}}`,
		`{"action":"remind","agents":[],"reminder":{"text":"","fire_at":"` + fireAt.Format(time.RFC3339) + `"}}`,
		`{"action":"remind","agents":[],"reminder":{"text":"喝水","fire_at":"not-a-time"}}`,
		`{"action":"remind","agents":[],"reminder":{"text":"喝水","fire_at":"` + time.Now().Add(-time.Minute).Format(time.RFC3339) + `"}}`,
		`{"action":"remind","agents":[],"reminder":{"text":"喝水","fire_at":"` + fireAt.Format(time.RFC3339) + `","extra":"x"}}`,
		`{"action":"reply","agents":["冬狮郎-接单"],"reminder":{"text":"喝水","fire_at":"` + fireAt.Format(time.RFC3339) + `"}}`,
	}
	for i, input := range bad {
		if _, err := parseRoomRouteDecision(input); err == nil {
			t.Errorf("bad reminder case %d unexpectedly accepted: %s", i, input)
		}
	}
}
