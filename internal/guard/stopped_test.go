package guard

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestRunChecksStoppedAccountsWhenRawSwitchConfirmsStop(t *testing.T) {
	for _, tc := range []struct {
		name     string
		metadata string
		checked  bool
	}{
		{name: "raw false", metadata: `{"Schedulable":false}`, checked: true},
		{name: "lowercase raw false", metadata: `{"schedulable":false}`, checked: true},
		{name: "missing raw switch", metadata: `{"name":"stopped account"}`},
		{name: "invalid metadata", metadata: `{"Schedulable":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := guardTestAccount(42)
			account.Schedulable = false
			account.MetadataJson = []byte(tc.metadata)
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
			admin, adminURL := newGuardTestAdmin(t, account.Id, nil)
			c := guardTestConfig()
			c.AdminBaseURL = adminURL
			c.DisableOnFailure = false
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			runGuardWindow(t, p, c, "stopped-record-only")
			if requests := admin.observedRequests(); len(requests) != 0 {
				t.Fatalf("record-only mode changed scheduling: %v", requests)
			}
			_, resolved := h.observedCalls()
			s := h.persisted(t)
			if !tc.checked {
				if len(resolved) != 0 || len(s.History) != 0 {
					t.Fatalf("unavailable account without a confirmed stop was checked: identities=%v history=%+v", resolved, s.History)
				}
				return
			}
			if !reflect.DeepEqual(resolved, []int64{account.Id}) {
				t.Fatalf("stopped account was not checked: %v", resolved)
			}
			if len(s.History) != 1 || s.History[0].RoundResult != "pass" {
				t.Fatalf("stopped account result was not saved: %+v", s)
			}
		})
	}
}

func TestRunStopsRechecksAndAutomaticallyRestoresRecoveredAccount(t *testing.T) {
	const id = 42
	account := guardTestAccount(id)
	account.MetadataJson = []byte(`{"schedulable":true}`)
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
	admin, adminURL := newGuardTestAdmin(t, id, func() {
		stopped := guardTestAccount(id)
		stopped.Schedulable = false
		stopped.MetadataJson = []byte(`{"schedulable":false}`)
		h.mu.Lock()
		h.accounts = []*pluginv1.AccountInfo{stopped}
		h.mu.Unlock()
	})
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		return "wrong", nil
	}
	runGuardWindow(t, p, c, "stop-enabled-account")
	runGuardWindow(t, p, c, "recheck-stopped-account")
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{id, id}) {
		t.Fatalf("stopped account was not rechecked: %v", resolved)
	}
	if s := h.persisted(t); len(s.Quarantined) != 1 || s.Quarantined[0].Pending || !strings.Contains(s.History[1].Action, "原已停止调度") {
		t.Fatalf("wrong answer unexpectedly reopened the account: %+v", s)
	}
	p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		return q.Answer, nil
	}
	runGuardWindow(t, p, c, "recover-stopped-account")
	want := []string{
		"GET /api/v1/admin/accounts/42", "POST /api/v1/admin/accounts/42/schedulable", "GET /api/v1/admin/accounts/42",
		"GET /api/v1/admin/accounts/42",
		"GET /api/v1/admin/accounts/42", "POST /api/v1/admin/accounts/42/schedulable", "GET /api/v1/admin/accounts/42",
	}
	if requests := admin.observedRequests(); !reflect.DeepEqual(requests, want) {
		t.Fatalf("unexpected stop/recheck/restore sequence: %v", requests)
	}
	admin.mu.Lock()
	enabled := admin.schedulable
	admin.mu.Unlock()
	if !enabled {
		t.Fatal("recovered account scheduling is still stopped")
	}
	s := h.persisted(t)
	if len(s.Quarantined) != 0 || len(s.History) != 3 || s.History[2].RoundResult != "pass" || !strings.Contains(s.History[2].Action, "已恢复调度") || s.Failures[id] != 0 {
		t.Fatalf("verified recovery was not persisted: %+v", s)
	}
	h.mu.Lock()
	h.accounts = []*pluginv1.AccountInfo{account, guardTestAccount(43)}
	h.mu.Unlock()
	runGuardWindow(t, p, c, "probe-restored-and-new")
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{id, id, id, id, 43}) {
		t.Fatalf("restored/new accounts were not included: %v", resolved)
	}
	if requests := admin.observedRequests(); !reflect.DeepEqual(requests, want) {
		t.Fatalf("enabled accounts triggered extra scheduling writes: %v", requests)
	}
}

func TestStoppedAccountRestoresOnlyAfterPassingCompleteRound(t *testing.T) {
	for _, tc := range []struct {
		name       string
		policy     string
		first      string
		firstError bool
		restored   bool
	}{
		{name: "all with wrong answer", policy: "all", first: "wrong"},
		{name: "all with request error", policy: "all", firstError: true},
		{name: "all correct", policy: "all", first: "323", restored: true},
		{name: "any correct", policy: "any", first: "wrong", restored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := guardTestAccount(42)
			account.Schedulable = false
			account.MetadataJson = []byte(`{"schedulable":false}`)
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
			admin, adminURL := newGuardTestAdmin(t, account.Id, nil)
			admin.schedulable = false
			c := guardTestConfig()
			c.AdminBaseURL = adminURL
			c.QuestionPolicy = tc.policy
			c.Questions = append(c.Questions, config.Question{Name: "second", Prompt: "second", Answer: "ok", Match: "exact"})
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			probed := 0
			p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
				probed++
				if len(admin.observedRequests()) != 0 {
					t.Error("scheduling was changed before all questions completed")
				}
				if probed == 1 {
					if tc.firstError {
						return "", errors.New("test upstream error")
					}
					return tc.first, nil
				}
				return q.Answer, nil
			}
			runGuardWindow(t, p, c, "complete-round")
			admin.mu.Lock()
			enabled := admin.schedulable
			admin.mu.Unlock()
			if probed != 2 || enabled != tc.restored {
				t.Fatalf("unexpected complete-round recovery: probes=%d enabled=%t want=%t", probed, enabled, tc.restored)
			}
		})
	}
}
