package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

// 主站管理员会话失效时，两个只读接口都要给出带 reason 的 403，页面才能显示“重新登录 admin 账户”，
// 而不是退回“无法识别的内容”。
func TestAdminSessionFailureCarriesReasonOnBothReadEndpoints(t *testing.T) {
	assertReason := func(t *testing.T, recorder *httptest.ResponseRecorder) {
		t.Helper()
		var body map[string]string
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("body=%s err=%v", recorder.Body.String(), err)
		}
		if recorder.Code != http.StatusForbidden || body["message"] != ErrorAdminOnly || !strings.Contains(body["reason"], "重新登录 admin 账户") {
			t.Fatalf("code=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	t.Run("分组利润", func(t *testing.T) {
		f := newMarginFixture()
		f.service.store = newFakeSessionStore() // 没有保存任何管理员会话
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/group-profit-today", nil)
		request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
		recorder := httptest.NewRecorder()
		(&Handler{metricsService: f.service}).groupProfitToday(recorder, request)
		assertReason(t, recorder)
	})
	t.Run("利润率变化", func(t *testing.T) {
		f := newMarginFixture()
		f.service.store = newFakeSessionStore()
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/margin-change?mode=7d_vs_prev7d&workspaceAdminAccountId=account-1&workspaceCreatedAt=2031-01-01T00%3A00%3A00Z", nil)
		request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
		recorder := httptest.NewRecorder()
		(&Handler{metricsService: f.service}).marginChange(recorder, request)
		assertReason(t, recorder)
	})
}

type failingSessionSync struct{ slowSessionSync }

func (failingSessionSync) StoredSession(context.Context, string, string) (upstream.Session, bool, error) {
	return upstream.Session{}, false, errors.New("db down")
}

// 本站自己读会话出错（数据库故障）时，不能提示“重新登录”，要写明是本站读取出错。
func TestSessionStoreFailureIsNotReportedAsAdminLoginProblem(t *testing.T) {
	check := func(t *testing.T, recorder *httptest.ResponseRecorder) {
		t.Helper()
		var body map[string]string
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("body=%s err=%v", recorder.Body.String(), err)
		}
		if recorder.Code != http.StatusBadGateway || strings.Contains(body["reason"], "重新登录") || !strings.Contains(body["reason"], "读取主站管理员会话失败") || !strings.Contains(body["reason"], "本站读取数据时出错") {
			t.Fatalf("code=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	t.Run("分组利润", func(t *testing.T) {
		f := newMarginFixture()
		f.service.SetMySiteSync(failingSessionSync{})
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/group-profit-today", nil)
		request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
		recorder := httptest.NewRecorder()
		(&Handler{metricsService: f.service}).groupProfitToday(recorder, request)
		check(t, recorder)
	})
	t.Run("利润率变化", func(t *testing.T) {
		f := newMarginFixture()
		f.service.SetMySiteSync(failingSessionSync{})
		request := httptest.NewRequest(http.MethodGet, "/api/dashboard/margin-change?mode=7d_vs_prev7d&workspaceAdminAccountId=account-1&workspaceCreatedAt=2031-01-01T00%3A00%3A00Z", nil)
		request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
		recorder := httptest.NewRecorder()
		(&Handler{metricsService: f.service}).marginChange(recorder, request)
		check(t, recorder)
	})
}

type failingCurrentAccount struct{ *fakeAdminAccounts }

func (failingCurrentAccount) RequireCurrentID(context.Context, string) (string, error) {
	return "", errors.New("db down")
}

// 查当前工作区时本站出错：页面要看到“读取当前工作区失败”的原因，不是“无法识别的内容”。
func TestWorkspaceLookupFailureCarriesReason(t *testing.T) {
	f := newMarginFixture()
	f.service.accounts = failingCurrentAccount{&fakeAdminAccounts{}}
	request := httptest.NewRequest(http.MethodGet, "/api/dashboard/group-profit-today", nil)
	request = request.WithContext(authctx.WithUserID(request.Context(), "user-1"))
	recorder := httptest.NewRecorder()
	(&Handler{metricsService: f.service}).groupProfitToday(recorder, request)
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusBadGateway || !strings.Contains(body["reason"], "读取当前工作区失败") {
		t.Fatalf("code=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
