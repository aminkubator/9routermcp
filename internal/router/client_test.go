package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIToken(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "auth"), 0o700)
	os.WriteFile(filepath.Join(dir, "machine-id"), []byte("abc\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "auth", "cli-secret"), []byte("s3cret\n"), 0o600)
	got, err := CLIToken(dir)
	// sha256("abc9r-cli-auths3cret")[:16], computed with: printf abc9r-cli-auths3cret | sha256sum
	if err != nil || got != "e414701c2f0965fa" {
		t.Fatalf("token %q, err %v", got, err)
	}
	if _, err := CLIToken(t.TempDir()); err == nil {
		t.Fatal("missing files accepted")
	}
}

func TestAPIKeyOnlyForV1(t *testing.T) {
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got[r.URL.Path] = r.Header.Get("Authorization")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "x")
	c.APIKey = "k"
	for _, p := range []string{"/v1/chat/completions", "/api/providers", "/v1models"} {
		if err := c.Do(context.Background(), http.MethodGet, p, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got["/v1/chat/completions"] != "Bearer k" || got["/api/providers"] != "" || got["/v1models"] != "" {
		t.Fatalf("Authorization per path: %v", got)
	}
}

func TestDoErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"Unauthorized"}`))
	}))
	defer srv.Close()
	err := New(srv.URL, "x").Do(context.Background(), http.MethodGet, "/api/providers", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401: Unauthorized (check") {
		t.Fatalf("err = %v", err)
	}
}
