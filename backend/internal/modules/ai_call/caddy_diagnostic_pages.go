package ai_call

import (
	"crypto/rand"
	"strings"
	"sync"
	"time"
)

// A recheck label is local to this service, grant and business row. The main
// site validates the actual snapshot and authorization again on every read.
// Replacing the approved source configuration drops the whole page table.
type diagnosticPageKey struct {
	reviewID                                string
	generation                              uint64
	ips                                     sourceIPs
	mainUser                                string
	workspace, principal, origin, kind, ref string
	id                                      int64
}
type diagnosticPage struct {
	cursor  string
	expires time.Time
}
type diagnosticPages struct {
	revisions map[string]uint64
	mu        sync.Mutex
	pages     map[diagnosticPageKey]diagnosticPage
}

// Revoking then re-enabling the same details grant must invalidate
// in-flight requests as well as pages issued before the settings change.
func (pages *diagnosticPages) revision(workspace string) uint64 {
	if pages == nil {
		return 0
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	return pages.revisions[workspace]
}

func validPageRef(ref string) bool {
	return strings.HasPrefix(ref, "page-") && len(ref) == 31 && requestIDPattern.MatchString(ref)
}

func (pages *diagnosticPages) resolve(key diagnosticPageKey) (string, bool) {
	if key.ref == "" {
		return "", true
	}
	if pages == nil {
		return "", false
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	page, ok := pages.pages[key]
	if !ok || key.generation != pages.revisions[key.workspace] || !page.expires.After(time.Now()) {
		delete(pages.pages, key)
		return "", false
	}
	return page.cursor, true
}

func (pages *diagnosticPages) store(key diagnosticPageKey, cursor string) string {
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if pages.revisions[key.workspace] != key.generation {
		return ""
	}
	if pages.pages == nil {
		pages.pages = map[diagnosticPageKey]diagnosticPage{}
	}
	now := time.Now()
	for k, v := range pages.pages {
		if !v.expires.After(now) {
			delete(pages.pages, k)
			continue
		}
		bound := k
		bound.ref = key.ref
		if bound == key && v.cursor == cursor {
			return k.ref
		}
	}
	if len(pages.pages) >= 512 {
		return ""
	}
	key.ref = "page-" + rand.Text()
	expiry := now.Add(5 * time.Minute)
	pages.pages[key] = diagnosticPage{cursor: cursor, expires: expiry}
	time.AfterFunc(time.Until(expiry), func() { pages.forget(key) })
	return key.ref
}

func (pages *diagnosticPages) forget(key diagnosticPageKey) {
	if pages == nil {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	delete(pages.pages, key)
}

// A main-source rejection only clears local continuations. It cannot
// revoke an independent range read performed under the Caddy grant.
func (pages *diagnosticPages) revoke(user, workspace string) {
	if pages == nil {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	pages.clearLocked(user, workspace)
}

// Invalidate the authorization generation only when Hub settings change.
func (pages *diagnosticPages) grantChanged(user, workspace string) {
	if pages == nil {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if pages.revisions == nil {
		pages.revisions = map[string]uint64{}
	}
	pages.revisions[workspace]++
	pages.clearLocked(user, workspace)
}

func (pages *diagnosticPages) clearLocked(user, workspace string) {
	for k := range pages.pages {
		if k.workspace == workspace && k.principal == user {
			delete(pages.pages, k)
		}
	}
}
