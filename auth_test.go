package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func authServer(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	globalConfig = &Config{DataDir: dir}
	settingsMux.Lock()
	appSettings = defaultSettings()
	settingsMux.Unlock()
	stateMux.Lock()
	scanResults = []ScanResult{}
	dismissedSessions = map[string]bool{}
	stateMux.Unlock()
	r := gin.New()
	setupRoutes(r, globalConfig, NewPDFManager(dir))
	return r, dir
}

func request(r http.Handler, method, path, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if edit != nil {
		edit(req)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestLogin(t *testing.T) {
	r, _ := authServer(t)
	t.Setenv("AUTH_PASSWORD", "correct horse")
	login := func(password string) func(*http.Request) {
		return func(req *http.Request) { req.SetBasicAuth("scanner", password) }
	}

	for _, path := range []string{"/", "/api/settings", "/api/ws"} {
		if w := request(r, "GET", path, "", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without a login: %d", path, w.Code)
		}
	}
	if w := request(r, "GET", "/api/settings", "", login("wrong")); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong password: %d", w.Code)
	}
	if w := request(r, "GET", "/api/ping", "", nil); w.Code != http.StatusOK {
		t.Errorf("health check: %d", w.Code)
	}

	w := request(r, "GET", "/api/settings", "", login("correct horse"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"loginEnabled":true`) {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookies: %v", cookies)
	}
	withCookie := func(req *http.Request) { req.AddCookie(cookies[0]) }
	if w := request(r, "GET", "/api/settings", "", withCookie); w.Code != http.StatusOK {
		t.Errorf("session cookie: %d", w.Code)
	}
	t.Setenv("AUTH_PASSWORD", "another")
	if w := request(r, "GET", "/api/settings", "", withCookie); w.Code != http.StatusUnauthorized {
		t.Errorf("cookie after a password change: %d", w.Code)
	}
}

func TestNoPasswordKeepsTheServiceOpen(t *testing.T) {
	r, _ := authServer(t)
	t.Setenv("AUTH_PASSWORD", "")
	w := request(r, "GET", "/api/settings", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"loginEnabled":false`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestOtherOriginsCannotChangeAnything(t *testing.T) {
	r, _ := authServer(t)
	from := func(origin string) func(*http.Request) {
		return func(req *http.Request) { req.Header.Set("Origin", origin) }
	}
	// httptest requests have the host example.com.
	if w := request(r, "PATCH", "/api/settings", `{}`, from("https://evil.test")); w.Code != http.StatusForbidden {
		t.Errorf("other origin: %d", w.Code)
	}
	if w := request(r, "PATCH", "/api/settings", `{}`, from("https://example.com")); w.Code != http.StatusOK {
		t.Errorf("same origin: %d", w.Code)
	}
	if w := request(r, "PATCH", "/api/settings", `{}`, nil); w.Code != http.StatusOK {
		t.Errorf("no origin: %d", w.Code)
	}
}

// fakePDFTools puts a pdftk in PATH that reads the page count from the first
// line of a file, and a convert that does nothing.
func fakePDFTools(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	pdftk := `#!/bin/sh
if [ "$2" = dump_data ]; then
  read -r pages < "$1"
  echo "NumberOfPages: $pages"
  exit 0
fi
for out; do :; done
echo merged > "$out"
`
	for name, script := range map[string]string{"pdftk": pdftk, "convert": "#!/bin/sh\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMergeNeedsEqualPageCountsAndKeepsTheSources(t *testing.T) {
	fakePDFTools(t)
	r, dir := authServer(t)
	scan := func(session, pages string) string {
		path := filepath.Join(dir, session, "scanned.pdf")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(pages+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		addScanResults(ScanResult{Session: session})
		return path
	}
	fronts, backs, short := scan("fronts", "3"), scan("backs", "3"), scan("short", "2")

	w := request(r, "POST", "/api/merge", `{"sessions":["fronts","short"]}`, nil)
	if w.Code != http.StatusConflict || len(snapshotScanResults()) != 3 {
		t.Errorf("unequal counts: %d, %d results", w.Code, len(snapshotScanResults()))
	}
	w = request(r, "POST", "/api/merge", `{"sessions":["fronts","backs"]}`, nil)
	if w.Code != http.StatusOK || len(snapshotScanResults()) != 4 {
		t.Errorf("merge: %d %s, %d results", w.Code, w.Body.String(), len(snapshotScanResults()))
	}
	for _, path := range []string{fronts, backs, short} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("source gone: %v", err)
		}
	}
}

func TestWebsocketNeedsTheLoginAndTheSameOrigin(t *testing.T) {
	r, _ := authServer(t)
	t.Setenv("AUTH_PASSWORD", "correct horse")
	server := httptest.NewServer(r)
	defer server.Close()
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/ws"
	cookie := sessionCookie + "=" + sessionToken()

	dial := func(header http.Header) int {
		conn, resp, err := websocket.DefaultDialer.Dial(address, header)
		if err == nil {
			conn.Close()
		}
		if resp == nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	if code := dial(nil); code != http.StatusUnauthorized {
		t.Errorf("no login: %d", code)
	}
	if code := dial(http.Header{"Cookie": {cookie}, "Origin": {server.URL}}); code != http.StatusSwitchingProtocols {
		t.Errorf("cookie, same origin: %d", code)
	}
	if code := dial(http.Header{"Cookie": {cookie}, "Origin": {"https://evil.test"}}); code != http.StatusForbidden {
		t.Errorf("cookie, other origin: %d", code)
	}
}
