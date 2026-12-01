package guard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/check"
	"iqguard/internal/config"
)

func TestRunChecksAccountCatalogBeforeSendingQuestion(t *testing.T) {
	var requestsMu sync.Mutex
	var requests []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accountID := r.Header.Get("Chatgpt-Account-Id")
		request := r.Method + " " + r.URL.Path + " " + accountID
		requestsMu.Lock()
		requests = append(requests, request)
		requestsMu.Unlock()
		switch request {
		case "GET /models 42":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"gpt-6.1-sol"}]}`)
		case "GET /models 43":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"gpt-6.2-sol"}]}`)
		case "POST /responses 43":
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "gpt-6.2-sol" {
				t.Errorf("probe did not send canonical model: %q, %v", body.Model, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"yes\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
		default:
			t.Errorf("unexpected upstream request %q", request)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)

	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42), guardTestAccount(43)}}
	admin, adminURL := newGuardTestAdmin(t, 42, nil)
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	c.Model = "gpt6.2sol"
	c.RequestErrorPolicy = "fail_round"
	c.Questions = []config.Question{{Name: "first", Prompt: "Return exactly yes", Answer: "yes", Match: "exact"}}
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	p.state.Digest = fingerprint(c)
	p.state.Failures[42] = 2
	p.modelCheck = func(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config) (string, error) {
		identity.Headers = map[string]*pluginv1.HeaderValues{
			"Chatgpt-Account-Id": {Values: []string{strconv.FormatInt(identity.AccountId, 10)}},
		}
		return check.CheckModelAt(ctx, upstream.Client(), upstream.URL+"/models", identity, cfg)
	}
	p.probe = func(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config, q config.Question) (string, error) {
		return check.ProbeAt(ctx, upstream.Client(), upstream.URL+"/responses", identity, cfg, q)
	}

	runGuardWindow(t, p, c, "account-catalog-before-question")
	requestsMu.Lock()
	got := append([]string(nil), requests...)
	requestsMu.Unlock()
	want := []string{"GET /models 42", "GET /models 43", "POST /responses 43"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("upstream requests = %v, want %v", got, want)
	}
	saved := host.persisted(t)
	if saved.Failures[42] != 2 || len(saved.Quarantined) != 0 || len(admin.observedRequests()) != 0 {
		t.Fatalf("model skip changed scheduling state: failures=%v quarantined=%v admin=%v", saved.Failures, saved.Quarantined, admin.observedRequests())
	}
	if len(saved.History) != 2 || saved.History[0].AccountID != 42 || !saved.History[0].Skipped || saved.History[0].RoundResult != "skipped" || !strings.Contains(saved.History[0].Action, "账号模型列表未包含") || saved.History[1].AccountID != 43 || !saved.History[1].Passed || saved.History[1].RoundResult != "pass" {
		t.Fatalf("unexpected catalog or detection records: %+v", saved.History)
	}
}
