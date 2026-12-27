package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWithoutForwardedPrefix(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/health", http.NoBody)
	req.Header.Add("X-Forwarded-Prefix", "/example")
	req.Header.Add("X-Forwarded-Prefix", "/other")
	req.Header.Set("X-Forwarded-Proto", "https")
	h := withoutForwardedPrefix(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, present := r.Header["X-Forwarded-Prefix"]; present {
			t.Error("unexpected forwarded prefix")
		}
		if r.Header.Get("X-Forwarded-Proto") != "https" || r.URL.Path != "/health" {
			t.Error("other request attributes changed")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || len(req.Header.Values("X-Forwarded-Prefix")) != 2 {
		t.Fatal("request was mutated or response changed")
	}
}
