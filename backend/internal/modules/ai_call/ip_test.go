package ai_call

import (
	"net/http/httptest"
	"testing"
)

func TestClientIPDirectAndCloudflareOnlyTrustTheirOwnSource(t *testing.T) {
	for _, tc := range []struct {
		peer, cf, xff string
		expect        sourceIPs
	}{
		{"192.0.2.10:1234", "192.0.2.11", "192.0.2.11", sourceIPs{Direct: "192.0.2.10"}},
		{"192.0.2.11:1234", "192.0.2.10", "192.0.2.10", sourceIPs{Direct: "192.0.2.11"}},
		{"127.0.0.1:1234", "192.0.2.10", "192.0.2.11", sourceIPs{Cloudflare: "192.0.2.10"}},
		{"127.0.0.1:1234", "", "192.0.2.10", sourceIPs{}},
		{"127.0.0.1:1234", "192.0.2.10, 192.0.2.11", "", sourceIPs{}},
		{"127.0.0.1:1234", "malformed", "", sourceIPs{}},
		{"[::1]:1234", "2001:db8::10", "", sourceIPs{Cloudflare: "2001:db8::10"}},
		{"[::ffff:192.0.2.10]:1234", "", "", sourceIPs{Direct: "192.0.2.10"}},
	} {
		r := httptest.NewRequest("GET", "/api/ai/workspaces", nil)
		r.RemoteAddr = tc.peer
		if tc.cf != "" {
			r.Header.Set("CF-Connecting-IP", tc.cf)
		}
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := sourceIP(r); got != tc.expect {
			t.Errorf("peer=%s cf=%s got=%v want=%v", tc.peer, tc.cf, got, tc.expect)
		}
	}
	r := httptest.NewRequest("GET", "/api/ai/workspaces", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Add("CF-Connecting-IP", "192.0.2.10")
	r.Header.Add("CF-Connecting-IP", "192.0.2.11")
	if sourceIP(r) != (sourceIPs{}) {
		t.Fatal("accepted multiple client IP headers")
	}
	for _, ip := range []string{"127.0.0.1", "::1", "0.0.0.0", "::", "192.0.2.0/24", "*", "not-an-ip"} {
		if allowedIP(ip) != "" {
			t.Errorf("accepted invalid remote IP %s", ip)
		}
	}
}
