package check

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestProbeReportsSafeUpstreamDiagnostics(t *testing.T) {
	identity := &pluginv1.ResolveOutboundIdentityResponse{
		Token:    "fixture-account-token",
		ProxyUrl: "http://proxy-account:proxy-password@proxy.invalid:8080",
		Headers:  map[string]*pluginv1.HeaderValues{"X-Test-Identity": {Values: []string{"fixture-identity-secret"}}},
	}
	c := config.Default()
	c.Model = "gpt-6.2-sol"
	c.AdminAPIKey = "fixture-administrator-key"
	q := config.Question{Prompt: "Fixture private prompt\nsecond line", Answer: "fixture-expected-answer"}
	message := "The account cannot use this model.\r\n" + strings.Join([]string{
		identity.Token, identity.ProxyUrl, "proxy-account", "proxy-password", "fixture-identity-secret", c.AdminAPIKey,
		q.Prompt, q.Answer, "Bearer unrelated-token", "person@example.test", "sk-project_secret_value",
		"https://other-user:other-password@proxy.invalid/path?token=abc", "eyJabc.def.ghi",
	}, " | ")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"code": "model_not_supported", "type": "invalid_request_error", "param": "model", "message": message,
		}, "echo": "ignore-this-field"})
	}))
	defer server.Close()

	answer, err := ProbeAt(context.Background(), server.Client(), server.URL, identity, c, q)
	var upstream *UpstreamError
	if answer != "" || !errors.As(err, &upstream) || !IsModelUnavailable(err) {
		t.Fatalf("expected a classified probe error, got answer %q and error %v", answer, err)
	}
	text := err.Error()
	for _, want := range []string{"HTTP 400", c.Model, "code=model_not_supported", "type=invalid_request_error", "param=model", "The account cannot use this model.", "[已隐藏]"} {
		if !strings.Contains(text, want) {
			t.Errorf("error is missing %q: %s", want, text)
		}
	}
	for _, secret := range []string{identity.Token, "proxy-account", "proxy-password", "fixture-identity-secret", c.AdminAPIKey, "Fixture private prompt", "second line", q.Answer, "unrelated-token", "person@example.test", "sk-project_secret_value", "other-password", "eyJabc.def.ghi", "ignore-this-field", "\r", "\n"} {
		if strings.Contains(text, secret) {
			t.Errorf("error leaked %q or a line separator", secret)
		}
	}
}

func TestUpstreamErrorClassificationRequiresModelEvidence(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int
		body        string
		unavailable bool
		wantDetail  string
	}{
		{"Codex plan rejection", 400, `{"detail":"The 'gpt-6.2-sol' model is not supported when using Codex with a ChatGPT account."}`, true, "model is not supported"},
		{"structured not found", 404, `{"error":{"code":"model_not_found","message":"No such deployment"}}`, true, "model_not_found"},
		{"permission rejection", 403, `{"error":{"type":"invalid_request_error","message":"You do not have access to this model"}}`, true, "do not have access"},
		{"model parameter unsupported", 400, `{"error":{"param":"model","message":"The requested model is not supported"}}`, true, "model is not supported"},
		{"generic bad request", 400, `{"error":{"type":"invalid_request_error","param":"temperature","message":"Invalid value for temperature"}}`, false, "Invalid value for temperature"},
		{"bare forbidden", 403, `{"message":"Forbidden"}`, false, "Forbidden"},
		{"route not found", 404, `{"message":"Endpoint not found"}`, false, "Endpoint not found"},
		{"quota", 429, `{"error":{"code":"insufficient_quota"}}`, false, "insufficient_quota"},
		{"rate limit", 429, `{"error":{"code":"rate_limit_exceeded"}}`, false, "rate_limit_exceeded"},
		{"unrelated body field", 400, `{"error":{"message":"Invalid request"},"echo":"model not found"}`, false, "Invalid request"},
		{"ordinary proxy HTML", 400, `<html>secret page</html>`, false, ""},
		{"nested HTML", 400, `{"message":"<html>secret page</html>"}`, false, ""},
		{"nested arbitrary JSON", 400, `{"message":"{\"token\":\"secret page\"}"}`, false, ""},
		{"typed fields only", 400, `{"error":{"message":{"text":"secret page"},"code":"invalid_request_error"},"detail":"Invalid request"}`, false, "Invalid request"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := config.Default()
			err := upstreamHTTPError(&http.Response{StatusCode: test.status, Body: io.NopCloser(strings.NewReader(test.body))}, nil, c, config.Question{})
			if got := IsModelUnavailable(fmt.Errorf("probe: %w", err)); got != test.unavailable {
				t.Errorf("IsModelUnavailable(%v) = %t, want %t", err, got, test.unavailable)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", test.status)) || !strings.Contains(err.Error(), test.wantDetail) || strings.Contains(err.Error(), "secret page") || strings.Contains(err.Error(), "echo") {
				t.Errorf("unexpected diagnostic %v", err)
			}
		})
	}
}

func TestUpstreamErrorLimitsBodyAndDisplayLength(t *testing.T) {
	for _, size := range []int{4000, 20000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			c := config.Default()
			c.Model = strings.Repeat("a", 160)
			label := strings.Repeat("b", 64)
			body := fmt.Sprintf(`{"error":{"code":%q,"type":%q,"param":%q,"message":"long body %s"}}`, label, strings.Repeat("c", 64), label, strings.Repeat("甲", size/3))
			reader := strings.NewReader(body)
			err := upstreamHTTPError(&http.Response{StatusCode: 400, Body: io.NopCloser(reader)}, nil, c, config.Question{})
			text := err.Error()
			if utf8.RuneCountInString(text) > 800 || !utf8.ValidString(text) {
				t.Fatalf("diagnostic exceeded display bound or contains invalid UTF-8, length %d", utf8.RuneCountInString(text))
			}
			if read := len(body) - reader.Len(); read > maxUpstreamErrorBody+1 {
				t.Fatalf("read %d error body bytes", read)
			}
			if strings.Contains(text, "long body") != (size < maxUpstreamErrorBody) {
				t.Fatalf("unexpected body detail for size %d", size)
			}
		})
	}
}

func TestModelRejectionClassificationSurvivesRedaction(t *testing.T) {
	for _, test := range []struct {
		name, secret, body string
	}{
		{"code", "no", `{"error":{"code":"model_not_found","message":"Model unavailable"}}`},
		{"Codex detail", "not", `{"detail":"The requested model is not supported when using Codex with a ChatGPT account."}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := upstreamHTTPError(&http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(test.body))}, nil, config.Default(), config.Question{Answer: test.secret})
			if !IsModelUnavailable(err) || strings.Contains(err.Error(), test.secret) {
				t.Fatalf("expected a classified, redacted HTTP model error, got %v", err)
			}
		})
	}
}

func TestProbeClassifiesStructuredSSEErrors(t *testing.T) {
	const token = "fixture-sse-secret"
	for _, test := range []struct {
		name, body  string
		unavailable bool
	}{
		{"response failure", `{"type":"response.failed","response":{"error":{"code":"model_not_found","message":"Rejected fixture-sse-secret"}}}`, true},
		{"standalone error fields", `{"type":"error","code":"unsupported_model","message":"Rejected fixture-sse-secret","param":"model"}`, true},
		{"standalone error object", `{"type":"error","error":{"code":"model_not_available","message":"Rejected fixture-sse-secret"}}`, true},
		{"ordinary failure", `{"type":"response.failed","response":{"error":{"code":"server_error","message":"Rejected fixture-sse-secret"}}}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: ", test.body, "\n\n")
			}))
			defer server.Close()
			identity := &pluginv1.ResolveOutboundIdentityResponse{Token: token}
			c := config.Default()
			c.Model = "gpt-6.2-sol"
			answer, err := ProbeAt(context.Background(), server.Client(), server.URL, identity, c, config.Question{Answer: "no"})
			if answer != "" || err == nil || IsModelUnavailable(err) != test.unavailable {
				t.Fatalf("unexpected SSE outcome, answer %q, error %v, model unavailable %t", answer, err, IsModelUnavailable(err))
			}
			text := err.Error()
			if !strings.Contains(text, "HTTP 200 流式错误") || !strings.Contains(text, c.Model) || !strings.Contains(text, "[已隐藏]") || strings.Contains(text, token) {
				t.Fatalf("unexpected SSE diagnostic %q", text)
			}
		})
	}
}
