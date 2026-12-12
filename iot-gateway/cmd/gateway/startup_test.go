package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLegacyReadinessNeedsRunningAPI(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ready  bool
	}{
		{"ready", 200, "ok\n", true},
		{"static page", 200, "<html>starting</html>", false},
		{"initializing", 503, "ok", false},
		{"redirect", 302, "ok", false},
		{"empty", 200, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/nocobase/api/__health_check" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			if got := legacyReady(context.Background(), srv.Client(), srv.URL+"/"); got != tc.ready {
				t.Fatalf("ready=%t, want %t", got, tc.ready)
			}
		})
	}
}
