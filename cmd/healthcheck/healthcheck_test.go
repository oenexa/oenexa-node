package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbeContract(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		status           int
		ok               bool
	}{
		{"ready", "/", "ready", http.StatusOK, true}, {"alive", "/livez", "alive", http.StatusOK, true}, {"healthy", "/healthz", "ok", http.StatusOK, true},
		{"empty", "/", "", http.StatusOK, false}, {"unexpected", "/readyz", "ok", http.StatusOK, false}, {"error", "/", `{"error":{}}`, http.StatusOK, false},
		{"overlong", "/", "ready" + strings.Repeat(" ", 1000), http.StatusOK, false}, {"unavailable", "/", "ready", http.StatusServiceUnavailable, false},
		{"redirect", "/redirect", "", http.StatusFound, false}, {"custom", "/custom", "ready", http.StatusOK, false},
	} {
		t.Run("Given "+tc.name+", When probing, Then enforce endpoint semantics", func(t *testing.T) {
			// Given
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect" {
					http.Redirect(w, r, "/readyz", http.StatusFound)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			// When
			err := runHealthcheck(ts.URL + tc.path)
			// Then
			if (err == nil) != tc.ok {
				t.Fatalf("expected success %v, got %v", tc.ok, err)
			}
		})
	}
}

func TestProbeErrorPrivacy(t *testing.T) {
	// Given
	const marker = "private-marker"
	// When
	err := runHealthcheck("ftp://localhost/?key=" + marker)
	// Then
	if err == nil || strings.Contains(err.Error(), marker) {
		t.Fatal("expected redacted invalid URL")
	}
}
