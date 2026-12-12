package upstream

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAdminVisibilityStrictPages(t *testing.T) {
	session := Session{Platform: PlatformSub2API, BaseURL: "https://main.invalid", AdminAPIKey: "synthetic"}
	items := make([]string, 100)
	for i := range items {
		items[i] = fmt.Sprintf(`{"id":%d}`, i+1)
	}
	for _, name := range []string{"complete", "total drift", "duplicate id", "redirect"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("X-Admin-Account-Contract") != "" || r.Method != "GET" || r.URL.Path != "/api/v1/admin/accounts" || r.URL.RawQuery != fmt.Sprintf("page=%d&page_size=100", calls) || r.Header.Get("x-api-key") != session.AdminAPIKey {
					t.Fatal("unexpected request, filter or redirect")
				}
				page, total := strings.Join(items, ","), 101
				if calls == 2 {
					page = `{"id":101}`
					if name == "duplicate id" {
						page = `{"id":100}`
					}
					if name == "total drift" {
						total = 102
					}
				}
				res := reuseCredentialReply(r, 200, fmt.Sprintf(`{"code":0,"data":{"items":[%s],"total":%d}}`, page, total))
				if name == "redirect" && calls == 2 {
					res.StatusCode = 302
					res.Header.Set("Location", "/unexpected")
				}
				return res, nil
			})
			ids, err := s.ListSub2APIAdminAccountsForCleanupContext(t.Context(), session)
			failed := name == "total drift" || name == "duplicate id" || name == "redirect"
			if calls != 2 || (err != nil) != failed || failed && ids != nil || !failed && len(ids) != 101 {
				t.Fatalf("calls=%d ids=%d err=%v", calls, len(ids), err)
			}
		})
	}
}

func TestAdminVisibilityDetailRequiresDirectNotFound(t *testing.T) {
	session := Session{Platform: PlatformSub2API, BaseURL: "https://main.invalid", AdminAPIKey: "synthetic"}
	for _, name := range []string{"complete", "no reason", "oversized", "forbidden", "business 404", "exists", "redirect", "ordinary redirect"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					if name != "ordinary redirect" || r.URL.Path != "/redirect" {
						t.Fatal("cleanup followed redirect")
					}
					return reuseCredentialReply(r, 200, `{"code":0,"data":{"id":101}}`), nil
				}
				if r.Header.Get("X-Admin-Account-Contract") != "" || r.Method != "GET" || r.URL.Path != "/api/v1/admin/accounts/101" {
					t.Fatal("unexpected detail request")
				}
				res := reuseCredentialReply(r, 404, `{"code":404,"reason":"ACCOUNT_NOT_FOUND"}`)
				switch name {
				case "no reason":
					res = reuseCredentialReply(r, 404, `{"code":404,"message":"账户不存在"}`)
				case "oversized":
					res = reuseCredentialReply(r, 404, `{"code":404,"reason":"ACCOUNT_NOT_FOUND","message":"`+strings.Repeat("a", 4097)+`"}`)
				case "forbidden":
					res.StatusCode = 403
				case "business 404":
					res.StatusCode = 200
				case "exists":
					res = reuseCredentialReply(r, 200, `{"code":0,"data":{"id":101}}`)
				case "redirect", "ordinary redirect":
					res.StatusCode = 307
					res.Header.Set("Location", "/redirect")
				}
				return res, nil
			})
			if name == "ordinary redirect" {
				found, err := s.ReadSub2APIAdminAccountExistenceContext(t.Context(), session, "101")
				if calls != 2 || !found || err != nil {
					t.Fatal("ordinary read changed")
				}
				return
			}
			found, err := s.ReadSub2APIAdminAccountForCleanupContext(t.Context(), session, "101")
			var remote *RequestError
			explicit := errors.As(err, &remote) && remote.StatusCode == 404 && remote.RemoteReason == "ACCOUNT_NOT_FOUND"
			if explicit != (name == "complete") || calls != 1 || found != (name == "exists") || found != (err == nil) {
				t.Fatalf("calls=%d found=%t err=%v", calls, found, err)
			}
		})
	}
}
