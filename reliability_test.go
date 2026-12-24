package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stapelberg/airscan"
)

// joiningPDFTK puts a pdftk in PATH that joins its input files in order.
func joiningPDFTK(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
files=""
while [ "$1" != cat ]; do files="$files $1"; shift; done
cat $files > "$3"
`
	if err := os.WriteFile(filepath.Join(bin, "pdftk"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestEveryDocumentOfAScanIsKept(t *testing.T) {
	joiningPDFTK(t)
	pages := []string{"one.", "two.", "three."}
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/eSCL/ScannerStatus":
			w.Write([]byte(`<ScannerStatus><State>Idle</State></ScannerStatus>`))
		case r.URL.Path == "/eSCL/ScannerCapabilities":
			w.Write([]byte(`<ScannerCapabilities></ScannerCapabilities>`))
		case r.Method == http.MethodPost:
			w.Header().Set("Location", "/eSCL/ScanJobs/1")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && len(pages) > 0:
			w.Write([]byte(pages[0]))
			pages = pages[1:]
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer scanner.Close()
	dir := t.TempDir()
	cfg := &Config{DataDir: dir, Airscan: airscan.NewClient(strings.TrimPrefix(scanner.URL, "http://"))}

	if err := Scan(cfg, GetSettings(Platen), "session", "scanned"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "session", "scanned.pdf"))
	if string(data) != "one.two.three." {
		t.Errorf("scanned.pdf = %q", data)
	}
	if files, _ := os.ReadDir(filepath.Join(dir, "session")); len(files) != 1 {
		t.Errorf("parts left behind: %v", files)
	}
}

func TestAHungScannerIsGivenUp(t *testing.T) {
	release := make(chan struct{})
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer scanner.Close()
	defer close(release)
	client := newScannerHTTPClient(50*time.Millisecond, time.Second)

	if _, err := client.Get(scanner.URL); err == nil {
		t.Error("no time limit")
	}
}

func TestASecondScanIsRefused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/scan", handleScan(&Config{DataDir: t.TempDir(), Airscan: airscan.NewClient("127.0.0.1:1")}))
	scanMux.Lock()
	defer scanMux.Unlock()

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/scan", strings.NewReader(`{"inputSource":"Platen"}`)))
	if w.Code != http.StatusConflict {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
