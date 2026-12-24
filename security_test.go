package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// testServer serves the real routes on an empty data directory.
func testServer(t *testing.T) (*gin.Engine, string) {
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

func serve(r http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func post(path, body string) *http.Request {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionNamesStayInTheirDirectory(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "thumbnails", "Thumbnails", "settings.json", "scanresults.json"} {
		if isSafeSession(name) {
			t.Errorf("accepted %q", name)
		}
	}
	for _, name := range []string{"0ebd9072-c64d-4433-a2e1-62fec432fe74", "0ebd9072-c64d-4433-a2e1-62fec432fe74-12", "kitchen_1"} {
		if !isSafeSession(name) {
			t.Errorf("refused %q", name)
		}
	}
}

func TestHandlersRefuseTheDataDirectory(t *testing.T) {
	r, dir := testServer(t)
	writeFile(t, filepath.Join(dir, "settings.json"), "stored settings")

	w := serve(r, httptest.NewRequest("GET", "/api/scanned/./settings.json", nil))
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "stored settings") {
		t.Errorf("read: %d %q", w.Code, w.Body.String())
	}
	if w := serve(r, post("/api/delete", `{"sessions":["."]}`)); w.Code != http.StatusBadRequest {
		t.Errorf("delete: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); err != nil {
		t.Errorf("data directory was deleted: %v", err)
	}
}

func TestOnlyTheScanPDFIsServed(t *testing.T) {
	r, dir := testServer(t)
	writeFile(t, filepath.Join(dir, "abc", "scanned.pdf"), "%PDF")
	writeFile(t, filepath.Join(dir, "abc", "other.txt"), "other")

	if w := serve(r, httptest.NewRequest("GET", "/api/scanned/abc/scanned.pdf", nil)); w.Code != http.StatusOK {
		t.Errorf("scanned.pdf: %d", w.Code)
	}
	if w := serve(r, httptest.NewRequest("GET", "/api/scanned/abc/other.txt", nil)); w.Code != http.StatusBadRequest {
		t.Errorf("other.txt: %d", w.Code)
	}
}

func TestANewOdooHostDropsTheStoredKey(t *testing.T) {
	testServer(t)
	save := func(url string) {
		if err := UpdateSettings(nil, nil, nil, &OdooConfig{URL: url}); err != nil {
			t.Fatal(err)
		}
	}
	settingsMux.Lock()
	appSettings.Odoo = OdooConfig{URL: "odoo.example.com", APIKey: "stored"}
	settingsMux.Unlock()

	save("https://Odoo.example.com/")
	if CurrentSettings().Odoo.APIKey != "stored" {
		t.Fatal("the same host lost its key")
	}
	save("other.example.net")
	if CurrentSettings().Odoo.APIKey != "" {
		t.Error("the key followed to a new host")
	}
	data, _ := os.ReadFile(settingsPath())
	if strings.Contains(string(data), "stored") {
		t.Error("the old key is still on disk")
	}
}

func TestEnvironmentCredentialsBelongToOneHost(t *testing.T) {
	testServer(t)
	t.Setenv("ODOO_API_KEY", "env-key")
	t.Setenv("PAPERLESS_USERNAME", "user")
	t.Setenv("PAPERLESS_PASSWORD", "pass")
	here := OdooConfig{URL: "odoo.example.com"}

	t.Setenv("ODOO_API_KEY_HOST", "")
	t.Setenv("PAPERLESS_HOST", "")
	if odooAPIKey(here) != "" {
		t.Error("Odoo key used without a host")
	}
	if user, _ := paperlessCredentials("papers.example.com"); user != "" {
		t.Error("paperless pair used without a host")
	}

	t.Setenv("ODOO_API_KEY_HOST", "https://odoo.example.com/")
	t.Setenv("PAPERLESS_HOST", "papers.example.com")
	if odooAPIKey(here) != "env-key" {
		t.Error("Odoo key not used for its host")
	}
	if odooAPIKey(OdooConfig{URL: "other.example.net"}) != "" {
		t.Error("Odoo key used for another host")
	}
	if user, _ := paperlessCredentials("papers.example.com"); user != "user" {
		t.Error("paperless pair not used for its host")
	}
	if user, _ := paperlessCredentials("other.example.net"); user != "" {
		t.Error("paperless pair used for another host")
	}
}
