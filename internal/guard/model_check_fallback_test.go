package guard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/check"
	"iqguard/internal/config"
)

func TestRunProbeModelRejectionFallback(t *testing.T) {
	const model = "gpt-6.2-sol"
	for _, tc := range []struct {
		name         string
		responseBody string
		status       int
		answer       string
		wantDetail   string
		wantSkip     bool
		wantFailures int
		wantProbes   []string
	}{
		{
			name:         "model rejected after preflight",
			status:       http.StatusBadRequest,
			answer:       "yes",
			wantDetail:   "code=model_not_found",
			responseBody: `{"error":{"code":"model_not_found","message":"The account cannot use this model"}}`,
			wantSkip:     true,
			wantFailures: 2,
			wantProbes:   []string{"first"},
		},
		{
			name:         "short answer overlaps model error diagnosis",
			status:       http.StatusBadRequest,
			answer:       "no",
			responseBody: `{"error":{"code":"model_not_found","message":"The 'gpt-6.2-sol' model is not supported when using Codex with a ChatGPT account."}}`,
			wantSkip:     true,
			wantFailures: 2,
			wantProbes:   []string{"first"},
		},
		{
			name:         "model rejected inside successful SSE connection",
			status:       http.StatusOK,
			answer:       "yes",
			responseBody: "event: response.failed\n" + `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"model_not_found","message":"model not found"}}}` + "\n\n",
			wantSkip:     true,
			wantFailures: 2,
			wantProbes:   []string{"first"},
		},
		{
			name:         "invalid input follows request error policy",
			status:       http.StatusBadRequest,
			answer:       "yes",
			responseBody: `{"error":{"type":"invalid_request_error","param":"input","message":"Invalid input format"}}`,
			wantFailures: 3,
			wantProbes:   []string{"first", "second"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				contentType := "application/json"
				if tc.status == http.StatusOK {
					contentType = "text/event-stream"
				}
				w.Header().Set("Content-Type", contentType)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.responseBody)
			}))
			t.Cleanup(upstream.Close)

			account := guardTestAccount(42)
			account.Schedulable = false
			account.MetadataJson = []byte(`{"Schedulable":false}`)
			other := guardTestAccount(43)
			host := &guardTestHost{accounts: []*pluginv1.AccountInfo{account, other}}
			admin, adminURL := newGuardTestAdmin(t, account.Id, nil)
			c := guardTestConfig()
			c.AdminBaseURL = adminURL
			c.DisableOnFailure = tc.wantSkip
			c.RequestErrorPolicy = "fail_round"
			c.QuestionPolicy = "all"
			c.Questions = []config.Question{
				{Name: "first", Prompt: "First question", Answer: tc.answer, Match: "exact"},
				{Name: "second", Prompt: "Second question", Answer: "yes", Match: "exact"},
			}
			p := guardTestPlugin(newGuardTestHostClient(t, host), c)
			p.state.Digest = fingerprint(c)
			p.state.Failures[account.Id] = 2
			prior := Quarantine{AccountID: account.Id, Pending: true, Hidden: true, Reason: "pending restore"}
			p.state.Quarantined = []Quarantine{prior}
			p.modelCheck = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config) (string, error) {
				return model, nil
			}
			probes := map[int64][]string{}
			p.probe = func(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config, q config.Question) (string, error) {
				probes[identity.AccountId] = append(probes[identity.AccountId], q.Name)
				if identity.AccountId == account.Id && q.Name == "first" {
					return check.ProbeAt(ctx, upstream.Client(), upstream.URL, identity, cfg, q)
				}
				return q.Answer, nil
			}

			runGuardWindow(t, p, c, "probe-model-rejection")
			saved := host.persisted(t)
			if !reflect.DeepEqual(probes[account.Id], tc.wantProbes) || !reflect.DeepEqual(probes[other.Id], []string{"first", "second"}) {
				t.Fatalf("unexpected probes: %v", probes)
			}
			if saved.Failures[account.Id] != tc.wantFailures || !reflect.DeepEqual(saved.Quarantined, []Quarantine{prior}) || len(admin.observedRequests()) != 0 {
				t.Fatalf("unexpected scheduling state after probe error: failures=%v quarantined=%+v admin=%v", saved.Failures, saved.Quarantined, admin.observedRequests())
			}

			var records []Record
			for _, record := range saved.History {
				if record.AccountID == account.Id {
					records = append(records, record)
				}
			}
			if tc.wantSkip {
				if len(records) != 1 || !records[0].Skipped || records[0].RoundResult != "skipped" || !strings.Contains(records[0].Action, tc.wantDetail) {
					t.Fatalf("model rejection was not recorded as skipped: %+v", records)
				}
				return
			}
			if len(records) != 2 || records[0].Skipped || records[0].RoundResult != "fail" || !strings.Contains(records[0].Error, "param=input") || records[1].Skipped || records[1].RoundResult != "fail" || !records[1].Passed {
				t.Fatalf("invalid input did not follow the request error policy: %+v", records)
			}
		})
	}
}
