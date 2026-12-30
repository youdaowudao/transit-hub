package upstream

import (
	"fmt"
	"strings"
	"testing"
)

func TestAIClientBillingAndDiagnosticCodes(t *testing.T) {
	for _, api := range []bool{false, true} {
		src := map[string]any{"user_agent": "Go-http-client/2.0", "session_id": "conversation-3", "message": "[gateway] rate_limit_exceeded", "content": "[gateway] rate_limit_exceeded", "request_id": "demo-1"}
		out, _ := projectBillingRecord(src, api, "")
		if !strings.Contains(fmt.Sprint(out["message"]), "rate_limit_exceeded") {
			t.Error("diagnostic missing")
		}
		if !api && (out["user_agent"] != src["user_agent"] || out["session_id"] != src["session_id"]) {
			t.Error("usage context lost")
		}
	}
	for _, bad := range []string{"[synthetic-private-value] gateway timeout", "synthetic-private-value", "{\"message\":\"synthetic-private-value\"}", "[gateway] Authorization: Bearer synthetic-private-value", "failed /v1/responses/synthetic-private-value", "failed ?token=synthetic-private-value"} {
		if strings.Contains(SafeAIDiagnosticText(bad), "private") {
			t.Error("free value escaped")
		}
	}
}
