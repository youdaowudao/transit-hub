package upstream

import (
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
	for _, name := range []string{"complete", "missing first", "missing last", "repeated", "combined", "restricted", "total drift", "duplicate id", "redirect"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "GET" || r.URL.Path != "/api/v1/admin/accounts" || r.URL.RawQuery != fmt.Sprintf("page=%d&page_size=100", calls) || r.Header.Get("x-api-key") != session.AdminAPIKey {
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
				const header = "X-Sub2API-Account-Visibility"
				res.Header.Set(header, "  all ")
				switch {
				case name == "missing first" && calls == 1, name == "missing last" && calls == 2:
					res.Header.Del(header)
				case name == "repeated":
					res.Header.Add(header, "all")
				case name == "combined":
					res.Header.Set(header, "all, all")
				case name == "restricted":
					res.Header.Set(header, "limited")
				case name == "redirect" && calls == 2:
					res.StatusCode = 302
					res.Header.Set("Location", "/unexpected")
				}
				return res, nil
			})
			ids, _, all, err := s.ListSub2APIAdminAccountsForCleanupContext(t.Context(), session, true)
			failed := name == "total drift" || name == "duplicate id" || name == "redirect"
			if calls != 2 || (err != nil) != failed || all != (name == "complete") || failed && ids != nil || !failed && len(ids) != 101 {
				t.Fatalf("calls=%d ids=%d visible=%t err=%v", calls, len(ids), all, err)
			}
		})
	}
}

func TestAdminVisibilityDetailRequiresDirectNotFound(t *testing.T) {
	session := Session{Platform: PlatformSub2API, BaseURL: "https://main.invalid", AdminAPIKey: "synthetic"}
	for _, name := range []string{"complete", "no proof", "duplicate", "forbidden", "business 404", "exists", "redirect", "ordinary redirect"} {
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
				res := reuseCredentialReply(r, 404, `{"code":404,"message":"not found"}`)
				const header = "X-Sub2API-Account-Visibility"
				res.Header.Set(header, "all")
				switch name {
				case "no proof":
					res.Header.Del(header)
				case "duplicate":
					res.Header.Add(header, "all")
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
			found, all, err := s.ReadSub2APIAdminAccountForCleanupContext(t.Context(), session, "101")
			if calls != 1 || all != (name == "complete") || found != (name == "exists") || found != (err == nil) {
				t.Fatalf("calls=%d found=%t visible=%t err=%v", calls, found, all, err)
			}
		})
	}
}
