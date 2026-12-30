package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

// The operator supplies an external directory, never certificate contents
// through the workspace settings. A missing service identity denies the read.
func (s *Service) SetReviewIdentityRoot(root string) {
	if root == "" {
		s.reviewTransport = nil
		return
	}
	s.reviewTransport = func(workspace string) (http.RoundTripper, error) {
		return upstream.ReviewIdentity(root, workspace)
	}
}

type reviewInput struct{ workspace, id, page string }

// Do not allow duplicate selectors, case-folded aliases, or raw main cursors.
func parseReviewInput(w http.ResponseWriter, r *http.Request) (reviewInput, bool) {
	var in reviewInput
	m, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || m != "application/json" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return in, false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return in, false
	}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return in, false
		}
		switch k {
		case "workspaceId":
			if in.workspace != "" || d.Decode(&in.workspace) != nil || !requestIDPattern.MatchString(in.workspace) {
				return in, false
			}
		case "review_id":
			if in.id != "" || d.Decode(&in.id) != nil || !upstream.ValidReviewID(in.id) {
				return in, false
			}
		case "recheck":
			if in.page != "" || d.Decode(&in.page) != nil || !validPageRef(in.page) {
				return in, false
			}
		default:
			return in, false
		}
	}
	last, err := d.Token()
	var extra any
	return in, err == nil && last == json.Delim('}') && d.Decode(&extra) == io.EOF && in.workspace != "" && in.id != ""
}

func (s *Service) requestReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, human := authctx.UserID(r.Context())
	if human || r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Sec-Fetch-Mode") != "" {
		fail(w, 403, makeProblem("permission", "请从获准的 AI 专用只读工具发起复查", "not_started", false))
		return
	}
	in, ok := parseReviewInput(w, r)
	if !ok {
		fail(w, 422, makeProblem("input", "请只提供工作区 workspaceId、主站复查号 review_id 和可选的本地续页引用 recheck", "not_started", false))
		return
	}
	ips := sourceIP(r)
	// Verify the Caddy grant directly. A review must never probe local log
	// availability, open rotated files or enumerate the journal.
	if ips.address() == "" || s.caddy == nil || s.upstreamRead == nil || !s.mainReadAvailable() {
		fail(w, 403, makeProblem("permission", "无法确认 AI 来源和工作区读取权限，请核对来源和工作区主站设置", "not_started", false))
		return
	}
	workspaces, err := s.store.caddyWorkspaces(r.Context(), ips, in.workspace)
	if err != nil || len(workspaces) != 1 || workspaces[0].WorkspaceID != in.workspace || workspaces[0].Owner.WorkspaceID != in.workspace {
		fail(w, 403, makeProblem("permission", "当前工作区或来源未获入口日志读取许可，请核对 AI 调用授权", "not_started", false))
		return
	}
	ws := workspaces[0]
	owner := ws.Owner
	if !s.upstreamRead.begin(owner, "caddy") {
		fail(w, 429, makeProblem("read", "工作区已有 AI 日志读取，请等待结束后重试", "not_started", true))
		return
	}
	defer s.upstreamRead.end(owner, "caddy")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	configured := s.caddy
	reader := s.caddyReader(in.workspace, ws.CaddyConfig, ws.CaddyOrigin, ws.CaddyLocalAllowed)
	pages := reader.pages
	generation := pages.revision(in.workspace)
	denied := func() {
		pages.revoke(owner.UserID, in.workspace)
		fail(w, 403, makeProblem("permission", "工作区、来源或明细授权无法复核，请检查 AI 调用、主站明细和入口日志授权", "not_started", false))
	}
	current := func(ctx context.Context) bool {
		if ctx.Err() != nil || s.caddy != configured || pages.revision(in.workspace) != generation {
			return false
		}
		list, err := s.store.caddyWorkspaces(ctx, ips, in.workspace)
		return err == nil && len(list) == 1 && list[0].Owner == owner && list[0].CaddyConfig == ws.CaddyConfig && list[0].CaddyOrigin == ws.CaddyOrigin && list[0].CaddyLocalAllowed == ws.CaddyLocalAllowed
	}
	b := newCaddyMainBatch(ctx, s, owner, ips, current)
	if b == nil || !b.allowed(ctx, true) || !b.session.IsAuthenticated() {
		denied()
		return
	}
	grants, approved := reader.diagnosticSources(in.workspace, b.session.BaseURL)
	if !approved {
		denied()
		return
	}
	// Each service identity is registered at the main site for exactly
	// one diagnostic source and virtual host. Other approved v1 log grants
	// cannot expand the authority of that identity.
	for id, g := range grants {
		if !g.DiagnosticReviewEnabled {
			delete(grants, id)
		}
	}
	if len(grants) != 1 || s.reviewTransport == nil {
		pages.revoke(owner.UserID, in.workspace)
		fail(w, 503, makeProblem("configuration", "复查通道未启用或绑定不唯一，请由运维核准工作区专用身份、来源和日志过滤", "not_started", false))
		return
	}
	verified := false
	for _, g := range grants {
		if len(g.Hosts) != 1 {
			pages.revoke(owner.UserID, in.workspace)
			fail(w, 503, makeProblem("configuration", "主站复查域名不唯一，请检查工作区专用身份的批准范围", "not_started", false))
			return
		}
		verified = g.DiagnosticCursorVerified
	}
	key := diagnosticPageKey{
		generation: generation, ips: ips, mainUser: b.session.UserID,
		workspace: in.workspace, principal: owner.UserID, origin: b.session.BaseURL,
		kind: "review", reviewID: caddyHash(in.id), ref: in.page,
	}
	cursor, ok := pages.resolve(key)
	if !ok || in.page != "" && !verified {
		fail(w, 409, makeProblem("snapshot", "续页引用已失效，请按同一复查号重查第一页", "not_started", false))
		return
	}
	transport, err := s.reviewTransport(in.workspace)
	if err != nil || transport == nil {
		pages.revoke(owner.UserID, in.workspace)
		fail(w, 503, makeProblem("identity", "专用服务身份不可用，请由运维核对工作区的证书和授权", "not_started", false))
		return
	}
	status, raw, err := s.upstreamRead.slots.ReadAIReview(ctx, transport, b.session, in.id, cursor, func(check context.Context) bool { return b.allowed(check, true) })
	if err != nil {
		fail(w, 502, makeProblem("review", "主站复查读取失败，请核对专用连接和主站状态后重试", "read", true))
		return
	}
	page, err := projectDiagnosticReview(status, raw, in.id, cursor, grants)
	if err != nil {
		var failure reviewFailure
		if errors.As(err, &failure) {
			status = int(failure)
		}
		if status == 404 {
			status = 403
		}
		if status == 401 || status == 403 || errors.Is(err, errDiagnosticScope) {
			pages.revoke(owner.UserID, in.workspace)
		} else if status != 503 {
			pages.forget(key)
		}
		switch status {
		case 400, 401, 403, 409, 503:
		default:
			status = 502
		}
		fail(w, status, makeProblem("review", err.Error(), "read", status == 503))
		return
	}
	latest, exists, err := s.upstreamRead.sessions.StoredSession(ctx, owner.UserID, in.workspace)
	if err != nil || !exists || latest.Platform != b.session.Platform || latest.UserID != b.session.UserID || latest.BaseURL != b.session.BaseURL || !latest.IsAuthenticated() || !b.allowed(ctx, true) {
		denied()
		return
	}
	if in.page != "" {
		pages.forget(key)
	}
	diagnostic := page.evidence
	data := diagnostic["items"]
	delete(diagnostic, "items")
	paging := mainObject{"has_more": page.cursor != "", "returned": len(data.([]any))}
	if page.cursor != "" {
		key.ref = ""
		ref := pages.store(key, page.cursor)
		if ref == "" {
			fail(w, 503, makeProblem("pagination", "本地续页引用不可用，请稍后凭复查号重查第一页", "read", true))
			return
		}
		paging["recheck"] = ref
	}
	if !b.allowed(ctx, true) {
		denied()
		return
	}
	result := mainObject{"diagnostic": diagnostic, "data": data, "page": paging}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded)+1 > 8<<20 {
		fail(w, 502, makeProblem("budget", errMainBudget.Error(), "read", false))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}
