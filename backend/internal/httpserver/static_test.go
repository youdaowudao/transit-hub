package httpserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// 升级后重新打开页面必须拿到新的入口页；带内容哈希的页面文件仍按原方式返回。
func TestStaticHandlerRevalidatesEntryPage(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"index.html": "entry", "assets/app.js": "script"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string][2]string{
		"/":               {"entry", "no-cache"},
		"/admin/settings": {"entry", "no-cache"},
		"/assets/gone.js": {"entry", "no-cache"},
		"/assets/app.js":  {"script", ""},
	} {
		response := httptest.NewRecorder()
		staticHandler(dir).ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || response.Body.String() != want[0] || response.Header().Get("Cache-Control") != want[1] {
			t.Errorf("%s: %d %q cache=%q, want %v", path, response.Code, response.Body.String(), response.Header().Get("Cache-Control"), want)
		}
	}
}
