package check

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestCheckModelUsesAccountCatalog(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("client_version") != "0.147.0-alpha.4" {
			t.Errorf("unexpected models request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Version") != "0.147.0-alpha.4" || r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "fixture-codex" {
			t.Errorf("unexpected content negotiation headers")
		}
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
			t.Errorf("models request should fetch a complete catalog")
		}
		if r.Header.Get("Cache-Control") != "no-cache, no-store" || r.Header.Get("Pragma") != "no-cache" {
			t.Error("models request should request a fresh upstream catalog")
		}
		switch r.Header.Get("Chatgpt-Account-Id") {
		case "fixture-enabled":
			if r.Header.Get("Authorization") != "Bearer fixture-enabled-token" {
				t.Error("unexpected bearer credential for enabled account")
			}
			// supported_in_api controls API-key mode. ChatGPT OAuth can list these models.
			fmt.Fprint(w, `{"models":[{"slug":"gpt-6.2-sol","supported_in_api":false,"visibility":"hide","upgrade":{"model":"another-model"}}]}`)
		case "fixture-limited":
			if r.Header.Get("Authorization") != "Bearer fixture-limited-token" {
				t.Error("unexpected bearer credential for limited account")
			}
			fmt.Fprint(w, `{"models":[{"slug":"gpt-6.1-sol"}]}`)
		default:
			t.Error("missing account identity")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer mock.Close()
	c := config.Config{Model: "GPT6.2 sol"}
	for _, account := range []string{"fixture-enabled", "fixture-limited"} {
		identity := &pluginv1.ResolveOutboundIdentityResponse{
			Token: account + "-token",
			Headers: map[string]*pluginv1.HeaderValues{
				"chatgpt-account-id": {Values: []string{account}},
				"version":            {Values: []string{"0.147.0-alpha.4"}},
				"user-agent":         {Values: []string{"fixture-codex"}},
				"if-none-match":      {Values: []string{`"stale"`}},
			},
		}
		got, err := CheckModelAt(context.Background(), mock.Client(), mock.URL, identity, c)
		if account == "fixture-enabled" {
			if err != nil || got != "gpt-6.2-sol" {
				t.Fatalf("expected canonical model, got %q %v", got, err)
			}
			continue
		}
		var modelErr *ModelCheckError
		if got != "" || !errors.As(err, &modelErr) || !modelErr.Unsupported || modelErr.Model != c.Model {
			t.Fatalf("expected model missing for limited account, got %q %v", got, err)
		}
	}
}

func TestCheckModelCatalogFailures(t *testing.T) {
	for _, tt := range []struct {
		name        string
		status      int
		body        string
		model       string
		unsupported bool
		want        string
		detail      string
	}{
		{name: "missing models", body: `{"data":[{"id":"gpt-6.2-sol"}]}`},
		{name: "null", body: `{"models":null}`},
		{name: "not array", body: `{"models":{"slug":"gpt-6.2-sol"}}`},
		{name: "invalid slug", body: `{"models":[{"slug":" gpt-6.2-sol"}]}`},
		{name: "missing slug", body: `{"models":[null]}`},
		{name: "empty catalog", body: `{"models":[]}`, unsupported: true},
		{name: "bad gateway", status: 502, body: `<html>test-response</html>`},
		{name: "unauthorized", status: 401, body: `{"error":"test-response"}`},
		{name: "structured failure", status: 429, body: `{"error":{"code":"rate_limit_exceeded","message":"Catalog temporarily limited"}}`, detail: "code=rate_limit_exceeded"},
		{name: "oversized", body: `{"models":[]}` + strings.Repeat(" ", maxCodexModelsBody)},
		{name: "ambiguous alias", body: `{"models":[{"slug":"gpt-6.2-sol"},{"slug":"gpt_6.2_sol"}]}`},
		{name: "exact slug wins", model: "gpt-6.2-sol", body: `{"models":[{"slug":"gpt-6.2-sol"},{"slug":"gpt_6.2_sol"}]}`, want: "gpt-6.2-sol"},
		{name: "provider prefixes preserved", model: "provider/gpt6.2sol", body: `{"models":[{"slug":"gpt-6.2-sol"}]}`, unsupported: true},
		{name: "version numbers preserved", model: "gpt6.1sol", body: `{"models":[{"slug":"gpt-6.2-sol"}]}`, unsupported: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.URL.Query().Get("client_version"); got != defaultCodexModelsVersion || r.Header.Get("Version") != got {
					t.Errorf("client version fallback mismatch, got %q", got)
				}
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				_, _ = io.WriteString(w, tt.body)
			}))
			defer mock.Close()
			model := tt.model
			if model == "" {
				model = "gpt6.2sol"
			}
			got, err := CheckModelAt(context.Background(), mock.Client(), mock.URL, &pluginv1.ResolveOutboundIdentityResponse{Token: "fixture-token"}, config.Config{Model: model})
			if got != tt.want {
				t.Fatalf("unexpected model %q, wanted %q", got, tt.want)
			}
			if tt.want != "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var modelErr *ModelCheckError
			if !errors.As(err, &modelErr) || modelErr.Unsupported != tt.unsupported {
				t.Fatalf("unexpected catalog status %v", err)
			}
			if tt.detail != "" && !strings.Contains(err.Error(), tt.detail) {
				t.Errorf("missing bounded model-list diagnostic: %v", err)
			}
			if strings.Contains(err.Error(), "test-response") {
				t.Errorf("models response body leaked through the check error: %v", err)
			}
		})
	}
}
