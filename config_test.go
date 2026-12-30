package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestGetConfigExposesMaxSingleSize(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oldCfg := globalCfg
	oldVersion := appVersion
	defer func() {
		globalCfg = oldCfg
		appVersion = oldVersion
	}()

	globalCfg = Config{
		Domain:          "https://example.com",
		ExpireHours:     168,
		MaxSingleSizeGB: 15,
	}
	appVersion = "1.0.18"

	router := gin.New()
	router.GET("/api/config", getConfig)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}

	var payload struct {
		MaxSingleSizeGB int64 `json:"max_single_size_gb"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if payload.MaxSingleSizeGB != 15 {
		t.Fatalf("max_single_size_gb = %d, want 15", payload.MaxSingleSizeGB)
	}
}

func TestIndexSingleSizeTextIsNotHardcoded(t *testing.T) {
	content, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatalf("read index.html failed: %v", err)
	}

	html := string(content)
	if strings.Contains(html, "只支持最大 10GB 单文件上传") {
		t.Fatalf("index.html still hardcodes 10GB single-file limit")
	}
	if strings.Contains(html, "single-file uploads up to 10 GB") {
		t.Fatalf("index.html still hardcodes 10 GB single-file limit")
	}
}
func TestIsCommandLineDownloader(t *testing.T) {
	cases := []struct {
		ua   string
		want bool
	}{
		{"Wget/1.21.3", true},
		{"curl/8.4.0", true},
		{"aria2/1.36.0", true},
		{"HTTPie/3.2.2", true},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/120.0.0.0 Safari/537.36", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isCommandLineDownloader(tc.ua); got != tc.want {
			t.Fatalf("isCommandLineDownloader(%q) = %v, want %v", tc.ua, got, tc.want)
		}
	}
}

func TestContentDispositionAttachment(t *testing.T) {
	got := contentDispositionAttachment("报告 2026.pdf")
	want := "attachment; filename=\"2026.pdf\"; filename*=UTF-8''%E6%8A%A5%E5%91%8A%202026.pdf"
	if got != want {
		t.Fatalf("contentDispositionAttachment() = %q, want %q", got, want)
	}

	if got := contentDispositionAttachment("plain.txt"); got != "attachment; filename=\"plain.txt\"; filename*=UTF-8''plain.txt" {
		t.Fatalf("ascii name changed: %q", got)
	}
}

func setupDownloadTestDB(t *testing.T) {
	t.Helper()
	oldDB := db
	oldCfg := globalCfg
	oldR2 := globalR2Cfg
	t.Cleanup(func() {
		if db != nil {
			db.Close()
		}
		db = oldDB
		globalCfg = oldCfg
		globalR2Cfg = oldR2
	})

	dir, err := os.MkdirTemp("", "nft-test-db-")
	if err != nil {
		t.Fatalf("create temp dir failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	globalCfg = Config{
		DBPath:            filepath.Join(dir, "test.db"),
		DownloadLimit:     5,
		UploadDir:         filepath.Join(dir, "uploads"),
		TempDir:           filepath.Join(dir, "temp"),
		RetentionInterval: 10,
	}
	globalR2Cfg = R2Config{}
	initDB()
}

func TestShortDownloadLinkRedirectsCLIAndServesPageToBrowser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupDownloadTestDB(t)

	filePath := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(filePath, []byte("hello"), 0644); err != nil {
		t.Fatalf("write sample file failed: %v", err)
	}
	if _, err := db.Exec("INSERT INTO files (code, name, path, size, expire_at) VALUES (?, ?, ?, ?, ?)",
		"abc123", "sample.bin", filePath, 5, 4102444800); err != nil {
		t.Fatalf("insert file row failed: %v", err)
	}

	router := gin.New()
	router.GET("/:code", shortDownloadLink)

	browserRecorder := httptest.NewRecorder()
	browserReq := httptest.NewRequest(http.MethodGet, "/abc123", nil)
	browserReq.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120.0.0.0")
	router.ServeHTTP(browserRecorder, browserReq)
	if browserRecorder.Code != http.StatusOK {
		t.Fatalf("browser status = %d, want %d", browserRecorder.Code, http.StatusOK)
	}
	if !strings.Contains(browserRecorder.Body.String(), "<html") {
		t.Fatalf("browser response does not look like download page")
	}

	wgetRecorder := httptest.NewRecorder()
	wgetReq := httptest.NewRequest(http.MethodGet, "/abc123", nil)
	wgetReq.Header.Set("User-Agent", "Wget/1.21.3")
	router.ServeHTTP(wgetRecorder, wgetReq)
	if wgetRecorder.Code != http.StatusFound {
		t.Fatalf("wget status = %d, want %d", wgetRecorder.Code, http.StatusFound)
	}
	location := wgetRecorder.Header().Get("Location")
	if !strings.HasPrefix(location, "/temp/") {
		t.Fatalf("wget redirect location = %q, want /temp/<token>", location)
	}

	curlRecorder := httptest.NewRecorder()
	curlReq := httptest.NewRequest(http.MethodGet, "/abc123", nil)
	curlReq.Header.Set("User-Agent", "curl/8.4.0")
	router.ServeHTTP(curlRecorder, curlReq)
	if curlRecorder.Code != http.StatusFound {
		t.Fatalf("curl status = %d, want %d", curlRecorder.Code, http.StatusFound)
	}
}

func TestShortDownloadLinkReturnsJSONForMissingCode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupDownloadTestDB(t)

	router := gin.New()
	router.GET("/:code", shortDownloadLink)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/missing", nil)
	request.Header.Set("User-Agent", "Wget/1.21.3")
	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if !strings.Contains(recorder.Body.String(), "file not found or expired") {
		t.Fatalf("unexpected body: %s", recorder.Body.String())
	}
}

func TestDownloadAPIStillReturnsJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupDownloadTestDB(t)

	filePath := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(filePath, []byte("hello"), 0644); err != nil {
		t.Fatalf("write sample file failed: %v", err)
	}
	if _, err := db.Exec("INSERT INTO files (code, name, path, size, expire_at) VALUES (?, ?, ?, ?, ?)",
		"api123", "sample.bin", filePath, 5, 4102444800); err != nil {
		t.Fatalf("insert file row failed: %v", err)
	}

	router := gin.New()
	router.GET("/api/download/:code", download)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/download/api123", nil)
	request.Header.Set("User-Agent", "Wget/1.21.3")
	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var payload struct {
		Token string `json:"token"`
		URL   string `json:"url"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if payload.Token == "" || payload.URL != "/temp/"+payload.Token {
		t.Fatalf("unexpected payload: %+v", payload)
	}
}
