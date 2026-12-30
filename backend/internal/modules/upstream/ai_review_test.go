package upstream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const demoReviewID = "rv_00000000000000000000000000000001"

// httptest supplies its own in-memory fixture identity. No configured trust
// root, user session, filesystem key, proxy or live diagnostic service is used.
func TestAIReviewMutualTLS(t *testing.T) {
	for _, mutual := range []bool{false, true} {
		t.Run(map[bool]string{true: "requested", false: "ordinary_server"}[mutual], func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !mutual || len(r.TLS.PeerCertificates) != 1 || r.URL.Path != RequestDiagnosticPath+"/review" || r.URL.RawQuery != "" || r.Method != "GET" || r.ContentLength != 0 || len(r.Header.Values("X-Request-Diagnostics-Review")) != 1 || r.Header.Get("X-Request-Diagnostics-Review") != demoReviewID || r.Header.Get("X-Api-Key") != "synthetic-admin" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("service or original principal lost, unexpected path or fallback")
				}
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				io.WriteString(w, `{"code":0,"data":{"version":2}}`)
			}))
			if mutual {
				server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
			}
			server.Config.ErrorLog = log.New(io.Discard, "", 0)
			server.StartTLS()
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			tr := newReviewTransport(roots, server.TLS.Certificates[0])
			if tr.Proxy != nil || !tr.DisableKeepAlives || !tr.DisableCompression {
				t.Error("dedicated TLS pool required")
			}
			ss := Session{Platform: PlatformSub2API, BaseURL: server.URL, AdminAPIKey: "synthetic-admin"}
			status, body, err := NewAIReadSlots().ReadAIReview(t.Context(), tr, ss, demoReviewID, "", func(context.Context) bool { return true })
			if mutual && (err != nil || status != 200 || calls.Load() != 1 || !strings.Contains(string(body), `"version":2`)) ||
				!mutual && (err == nil || calls.Load() != 0 || len(body) > 0) {
				t.Error("mutual TLS gate", status, calls.Load())
			}
		})
	}
}

func TestAIReviewTransportRejectsUnboundRequests(t *testing.T) {
	ss := Session{Platform: PlatformSub2API, BaseURL: "https://example.invalid", AccessToken: "synthetic-user"}
	tr := aiReadTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unbound request hit the transport")
		return nil, nil
	})
	allow := func(context.Context) bool { return true }
	slots := NewAIReadSlots()
	for _, origin := range []string{"http://example.invalid", "https://u@example.invalid", "https://example.invalid/other", "https://example.invalid?x=1", "https://example.invalid#h"} {
		changed := ss
		changed.BaseURL = origin
		if _, _, err := slots.ReadAIReview(t.Context(), tr, changed, demoReviewID, "", allow); err == nil {
			t.Error("invalid origin permitted")
		}
	}
	for _, pair := range [][2]string{{"", ""}, {demoReviewID + " ", ""}, {demoReviewID, demoReviewID}, {demoReviewID, "bad;cursor"}, {demoReviewID, "bad\nmarker"}} {
		if _, _, err := slots.ReadAIReview(t.Context(), tr, ss, pair[0], pair[1], allow); err == nil {
			t.Error("invalid control accepted")
		}
	}
	if status, _, _ := slots.ReadAIReview(t.Context(), tr, ss, demoReviewID, "", func(context.Context) bool { return false }); status != 403 {
		t.Error("revoked read")
	}
	if _, _, err := slots.ReadAIReview(t.Context(), nil, ss, demoReviewID, "", allow); err == nil {
		t.Error("common client fallback")
	}
	if _, err := ReviewIdentity("", "fixture"); err == nil {
		t.Error("missing identity root accepted")
	}
	if _, err := ReviewIdentity(t.TempDir(), "../outside"); err == nil {
		t.Error("unbound directory")
	}
}
