package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image-resizer/internal/config"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	return newTestServerWithAPIKey(t, "")
}

func newTestServerWithAPIKey(t *testing.T, key string) *Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	cfg := &config.Config{
		UploadFolder:       filepath.Join(dir, "uploads"),
		ProcessedFolder:    filepath.Join(dir, "processed"),
		APIKey:             key,
		MaxContentLength:   1024 * 1024,
		MaxFilesPerRequest: 2,
		Port:               "0",
	}
	for _, d := range []string{cfg.UploadFolder, cfg.ProcessedFolder} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{router: gin.New(), cfg: cfg, jobs: make(chan struct{}, 1), archives: make(chan struct{}, 1)}
	if err := os.Mkdir(s.uiResults(), 0o700); err != nil {
		t.Fatal(err)
	}
	s.setupRoutes()
	return s
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadRequest(t *testing.T, fields map[string]string, files map[string][]byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range files {
		fw, err := mw.CreateFormFile("files[]", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func TestUploadRejectsTraversalTemplate(t *testing.T) {
	s := newTestServer(t)
	req := uploadRequest(t,
		map[string]string{"format": "png", "rename_template": "../../../../tmp/pwn"},
		map[string][]byte{"a.png": pngBytes(t)})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUploadRejectsUnknownFormat(t *testing.T) {
	s := newTestServer(t)
	req := uploadRequest(t, map[string]string{"format": "html"}, map[string][]byte{"a.png": pngBytes(t)})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestUploadBodyLimit(t *testing.T) {
	s := newTestServer(t)
	big := make([]byte, 2*1024*1024)
	req := uploadRequest(t, nil, map[string][]byte{"a.png": big})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUploadFileCountLimit(t *testing.T) {
	s := newTestServer(t)
	img := pngBytes(t)
	req := uploadRequest(t, nil, map[string][]byte{"a.png": img, "b.png": img, "c.png": img})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestUploadSuccessHidesServerPaths(t *testing.T) {
	s := newTestServer(t)
	req := uploadRequest(t, map[string]string{"format": "png"}, map[string][]byte{"IMG_0001.png": pngBytes(t)})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "newFilePath") || strings.Contains(body, s.cfg.ProcessedFolder) {
		t.Fatalf("response leaks server path: %s", body)
	}
	if !strings.Contains(body, "processed_IMG_0001_") {
		t.Fatalf("unexpected response: %s", body)
	}
	// Uploads must not be left behind.
	entries, err := os.ReadDir(s.cfg.UploadFolder)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("upload folder not cleaned up: %d entries", len(entries))
	}
}

func TestUploadInvalidImageGenericError(t *testing.T) {
	s := newTestServer(t)
	req := uploadRequest(t, nil, map[string][]byte{"a.png": []byte("not an image")})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d", w.Code)
	}
	if strings.Contains(w.Body.String(), s.cfg.UploadFolder) {
		t.Fatalf("error leaks server path: %s", w.Body.String())
	}
}

func downloadAll(t *testing.T, s *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/download-all?files="+query, http.NoBody))
	return w
}

func TestDownloadAllDeduplicates(t *testing.T) {
	s := newTestServer(t)
	for _, n := range []string{"a.png", "b.png"} {
		if err := os.WriteFile(filepath.Join(s.uiResults(), n), pngBytes(t), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := downloadAll(t, s, "a.png,a.png,b.png,a.png,missing.png")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 archive members, got %d", len(zr.File))
	}
}

func TestDownloadAllMemberLimit(t *testing.T) {
	s := newTestServer(t)
	names := make([]string, maxArchiveFiles+1)
	for i := range names {
		names[i] = fmt.Sprintf("f%d.png", i)
		if err := os.WriteFile(filepath.Join(s.uiResults(), names[i]), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if w := downloadAll(t, s, strings.Join(names, ",")); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}
}

func TestDownloadServesOnlyProcessedFiles(t *testing.T) {
	s := newTestServer(t)
	if err := os.WriteFile(filepath.Join(s.uiResults(), "a.png"), pngBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	get := func(name string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/download/"+name, http.NoBody))
		return w
	}
	w := get("a.png")
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Disposition"), `filename="a.png"`) {
		t.Fatalf("expected 200 attachment, got %d %q", w.Code, w.Header().Get("Content-Disposition"))
	}
	for _, name := range []string{"..", "%2e%2e", ".hidden", "missing.png"} {
		if w := get(name); w.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", name, w.Code)
		}
	}
}

func TestDownloadRejectsSymlinkOutsideProcessed(t *testing.T) {
	s := newTestServer(t)
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.uiResults(), "escape.png")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/download/escape.png", http.NoBody))
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "sentinel") {
		t.Fatalf("expected 404 without file content, got %d %q", w.Code, w.Body.String())
	}
}

func TestAPIAndUIResultNamespaces(t *testing.T) {
	const key = "test-key-not-a-production-credential"
	s := newTestServerWithAPIKey(t, key)
	upload := func(path, apiKey, format string) (name, downloadURL string) {
		t.Helper()
		req := uploadRequest(t, map[string]string{"format": format}, map[string][]byte{"fixture.png": pngBytes(t)})
		req.URL.Path = path
		req.Header.Set("X-API-Key", apiKey)
		res := httptest.NewRecorder()
		s.router.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("upload %s: %d %s", path, res.Code, res.Body.String())
		}
		var payload struct {
			Results []struct {
				ProcessedName string `json:"processedName"`
				DownloadURL   string `json:"downloadUrl"`
			} `json:"results"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || len(payload.Results) != 1 {
			t.Fatalf("upload response: %s (%v)", res.Body.String(), err)
		}
		return payload.Results[0].ProcessedName, payload.Results[0].DownloadURL
	}
	uiName, uiURL := upload("/", "", "png")
	apiName, apiURL := upload("/api/v1/process", key, "pdf")
	if uiURL != "" || apiURL != "/api/v1/download/"+apiName {
		t.Fatalf("unexpected result URLs: %q, %q", uiURL, apiURL)
	}

	assertStatus := func(path, apiKey string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, http.NoBody)
		req.Header.Set("X-API-Key", apiKey)
		res := httptest.NewRecorder()
		s.router.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s: status = %d, want %d", path, res.Code, want)
		}
		return res
	}
	assertStatus("/processed/"+uiName, "", http.StatusOK)
	assertStatus("/download/"+uiName, "", http.StatusOK)
	assertStatus("/download/"+apiName, "", http.StatusNotFound)
	assertStatus("/processed/"+apiName, "", http.StatusNotFound)
	assertStatus("/processed/.api-results/"+apiName, "", http.StatusNotFound)
	assertStatus("/static/.api-results/"+apiName, "", http.StatusNotFound)
	assertStatus("/download-all?files="+apiName, "", http.StatusNotFound)
	assertStatus(apiURL, "", http.StatusUnauthorized)
	assertStatus(apiURL, "wrong", http.StatusUnauthorized)
	assertStatus("/api/v1/download/"+uiName, key, http.StatusNotFound)
	assertStatus("/api/v1/download-all?files="+apiName, "", http.StatusUnauthorized)
	assertStatus("/api/v1/download-all?files="+uiName, key, http.StatusNotFound)
	assertStatus("/api/v1/download-all?files="+apiName, key, http.StatusOK)

	result := assertStatus(apiURL, key, http.StatusOK)
	preflight := httptest.NewRecorder()
	preflightReq := httptest.NewRequest(http.MethodOptions, apiURL, http.NoBody)
	preflightReq.Header.Set("Origin", "https://automation.example.invalid")
	preflightReq.Header.Set("Access-Control-Request-Method", http.MethodHead)
	preflightReq.Header.Set("Access-Control-Request-Headers", "X-API-Key")
	s.router.ServeHTTP(preflight, preflightReq)
	if preflight.Code != http.StatusNoContent || !strings.Contains(preflight.Header().Get("Access-Control-Allow-Methods"), "HEAD") {
		t.Fatal("authorized browsers cannot preflight result metadata requests")
	}
	if result.Header().Get("Cache-Control") != "private, no-store" || !bytes.HasPrefix(result.Body.Bytes(), []byte("%PDF-")) {
		t.Fatal("authorized result lacks privacy header or expected PDF")
	}
	if err := os.WriteFile(filepath.Join(s.cfg.ProcessedFolder, "legacy.png"), pngBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	assertStatus("/processed/legacy.png", "", http.StatusNotFound)
	assertStatus("/api/v1/download/legacy.png", key, http.StatusNotFound)
}

type readCounter struct{ calls int }

func (r *readCounter) Read([]byte) (int, error) {
	r.calls++
	return 0, fmt.Errorf("body was read before job admission")
}

func TestUploadAdmissionRunsBeforeBodyRead(t *testing.T) {
	s := newTestServer(t)
	s.jobs <- struct{}{}
	t.Cleanup(func() { <-s.jobs })
	body := &readCounter{}
	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res := httptest.NewRecorder()
	s.router.ServeHTTP(res, req)
	if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") == "" || body.calls != 0 {
		t.Fatalf("admission returned %d and read body %d times", res.Code, body.calls)
	}
}
