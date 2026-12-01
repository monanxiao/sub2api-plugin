package guard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestRunRetainsAndRechecksFailedRecovery(t *testing.T) {
	const id int64 = 42
	const path = "/api/v1/admin/accounts/42"
	const get = "GET " + path
	const post = "POST " + path + "/schedulable"
	for _, tc := range []struct {
		name          string
		denyFirstPost bool
		firstAction   string
		retryAction   string
		firstRequests []string
		retryRequests []string
	}{
		{
			name: "permission restored on next round", denyFirstPost: true,
			firstAction: "恢复调度失败", retryAction: "已恢复调度",
			firstRequests: []string{get, post}, retryRequests: []string{get, post, get},
		},
		{
			name: "verification unavailable after successful write", firstAction: "恢复调度待核验",
			retryAction: "账号调度已开启", firstRequests: []string{get, post, get}, retryRequests: []string{get},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := guardTestAccount(id)
			stopped.Schedulable = false
			stopped.MetadataJson = []byte(`{"schedulable":false}`)
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{stopped}}
			client := newGuardTestHostClient(t, h)
			admin := &guardTestAdmin{}
			posts := 0
			verificationFailed := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				admin.mu.Lock()
				defer admin.mu.Unlock()
				request := r.Method + " " + r.URL.Path
				admin.requests = append(admin.requests, request)
				if r.Header.Get("X-API-Key") != guardTestAdminKey {
					t.Error("management API key is missing")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch request {
				case get:
					if !tc.denyFirstPost && admin.schedulable && !verificationFailed {
						verificationFailed = true
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				case post:
					var body map[string]bool
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, map[string]bool{"schedulable": true}) {
						t.Errorf("invalid scheduling restore payload: %v, %v", body, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					posts++
					if tc.denyFirstPost && posts == 1 {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					admin.schedulable = true
				default:
					t.Errorf("unexpected management request: %s", request)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "data": map[string]any{"id": id, "platform": "openai", "type": "oauth", "status": "active", "schedulable": admin.schedulable},
				})
			}))
			t.Cleanup(server.Close)
			c := guardTestConfig()
			c.AdminBaseURL = server.URL
			p := guardTestPlugin(client, c)
			assertPending := func(s State) {
				t.Helper()
				if len(s.History) != 1 || s.History[0].RoundResult != "pass" || !strings.Contains(s.History[0].Action, tc.firstAction) || strings.Contains(s.History[0].Action, "已恢复调度") {
					t.Fatalf("failed recovery was not recorded accurately: %+v", s.History)
				}
				if len(s.Quarantined) != 1 || s.Quarantined[0].AccountID != id || !s.Quarantined[0].Pending || !strings.Contains(s.Quarantined[0].Reason, tc.firstAction) {
					t.Fatalf("failed recovery did not retain its pending record: %+v", s.Quarantined)
				}
			}

			runGuardWindow(t, p, c, "recovery-first-attempt")
			assertPending(h.persisted(t))
			if got := admin.observedRequests(); !reflect.DeepEqual(got, tc.firstRequests) {
				t.Fatalf("first attempt = %v, want %v", got, tc.firstRequests)
			}
			if !tc.denyFirstPost {
				// A successful but unverified write shows as enabled in the refreshed directory.
				h.mu.Lock()
				h.accounts = []*pluginv1.AccountInfo{guardTestAccount(id)}
				h.mu.Unlock()
				p = guardTestPlugin(client, c)
				p.loaded = false
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := p.load(ctx)
				cancel()
				if err != nil {
					t.Fatalf("load pending recovery after restart: %v", err)
				}
				assertPending(p.state)
			}

			runGuardWindow(t, p, c, "recovery-recheck")
			want := append(append([]string(nil), tc.firstRequests...), tc.retryRequests...)
			if got := admin.observedRequests(); !reflect.DeepEqual(got, want) {
				t.Fatalf("management requests = %v, want %v", got, want)
			}
			admin.mu.Lock()
			enabled := admin.schedulable
			admin.mu.Unlock()
			s := h.persisted(t)
			if !enabled || len(s.Quarantined) != 0 || len(s.History) != 2 || s.History[1].RoundResult != "pass" || !strings.Contains(s.History[1].Action, tc.retryAction) {
				t.Fatalf("recheck did not verify scheduling and clear its pending record: enabled=%t, state=%+v", enabled, s)
			}
		})
	}
}

func TestRunDoesNotRestoreWithoutPersistedIntent(t *testing.T) {
	account := guardTestAccount(42)
	account.Schedulable = false
	account.MetadataJson = []byte(`{"Schedulable":false}`)
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}, failKVSetAt: 2}
	admin, url := newGuardTestAdmin(t, account.Id, nil)
	c := guardTestConfig()
	c.AdminBaseURL = url
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := p.run(ctx, c, "recovery-storage-failure"); err == nil || !strings.Contains(err.Error(), "保存巡检状态失败") {
		t.Fatalf("run = %v, want a failed restore intent write", err)
	}
	if calls, resolved := h.observedCalls(); !reflect.DeepEqual(calls, []string{"KVSet", "ListAccounts", "ResolveOutboundIdentity", "KVSet"}) || !reflect.DeepEqual(resolved, []int64{account.Id}) {
		t.Fatalf("run did not stop at the second KV write: calls=%v, resolved=%v", calls, resolved)
	}
	if got := admin.observedRequests(); len(got) != 0 {
		t.Fatalf("management API called without a persisted intent: %v", got)
	}
}

func TestRunSkipsKnownUnhealthyAccountsAndPreservesPreviousState(t *testing.T) {
	future := time.Now().Add(time.Hour)
	past := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		metadata map[string]any
	}{
		{name: "host rejected enabled switch", metadata: map[string]any{"Schedulable": true}},
		{name: "stopped and rate limited", metadata: map[string]any{"Schedulable": false, "RateLimitResetAt": future}},
		{name: "stopped and overloaded", metadata: map[string]any{"Schedulable": false, "OverloadUntil": future}},
		{name: "stopped and temporarily unavailable", metadata: map[string]any{"Schedulable": false, "TempUnschedulableUntil": future}},
		{name: "stopped and expired with automatic pause", metadata: map[string]any{"Schedulable": false, "ExpiresAt": past, "AutoPauseOnExpired": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := guardTestAccount(42)
			account.Schedulable = false
			account.MetadataJson = mustGuardJSON(t, tc.metadata)
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
			admin, url := newGuardTestAdmin(t, account.Id, nil)
			c := guardTestConfig()
			c.AdminBaseURL = url
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			previousHistory := []Record{{AccountID: account.Id, RoundID: "previous-round", RoundResult: "fail"}}
			previousStops := []Quarantine{{AccountID: account.Id, Reason: "prior restore awaits verification", Pending: true, Hidden: true}}
			previousFailures := map[int64]int{account.Id: 2}
			p.state.Digest = fingerprint(c)
			p.state.History = append([]Record(nil), previousHistory...)
			p.state.Quarantined = append([]Quarantine(nil), previousStops...)
			p.state.Failures[account.Id] = previousFailures[account.Id]

			runGuardWindow(t, p, c, "skip-known-unhealthy-account")
			if _, resolved := h.observedCalls(); len(resolved) != 0 {
				t.Errorf("known unhealthy account reached identity resolution: %v", resolved)
			}
			if got := admin.observedRequests(); len(got) != 0 {
				t.Errorf("known unhealthy account reached the management API: %v", got)
			}
			s := h.persisted(t)
			if !reflect.DeepEqual(s.History, previousHistory) || !reflect.DeepEqual(s.Quarantined, previousStops) || !reflect.DeepEqual(s.Failures, previousFailures) {
				t.Fatalf("skipping changed previous history, failures or stop intent: %+v", s)
			}
		})
	}
}
