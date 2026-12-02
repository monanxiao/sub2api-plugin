package guard

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestRunAppliesQuestionAndRequestErrorPoliciesToEveryQuestion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		policy   string
		onError  string
		firstErr error
		result   string
		action   string
		stops    bool
	}{
		{name: "all fails with one wrong answer", policy: "all", onError: "record", result: "fail", action: "已核验", stops: true},
		{name: "any passes with one correct answer", policy: "any", onError: "record", result: "pass", action: "本轮通过"},
		{name: "record request error only", policy: "all", onError: "record", firstErr: errors.New("test request timeout"), result: "error", action: "仅记录"},
		{name: "count request error as a failed round", policy: "all", onError: "fail_round", firstErr: errors.New("test request timeout"), result: "fail", action: "已核验", stops: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = 42
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(id)}}
			admin, adminURL := newGuardTestAdmin(t, id, nil)
			c := guardTestConfig()
			c.AdminBaseURL = adminURL
			c.QuestionPolicy = tc.policy
			c.RequestErrorPolicy = tc.onError
			c.Questions = []config.Question{
				{Name: "first", Prompt: "first prompt", Answer: "answer one", Match: "exact", CaseSensitive: true},
				{Name: "second", Prompt: "second prompt", Answer: "answer two", Match: "exact", CaseSensitive: true},
			}
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			runGuardWindow(t, p, c, "previous-round")
			var prompts []string
			p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
				prompts = append(prompts, q.Prompt)
				if q.Name == "first" {
					return "wrong answer", tc.firstErr
				}
				return q.Answer, nil
			}
			runGuardWindow(t, p, c, "policy-round")
			if want := []string{"first prompt", "second prompt"}; !reflect.DeepEqual(prompts, want) {
				t.Fatalf("probe prompts = %v, want %v", prompts, want)
			}
			var wantRequests []string
			if tc.stops {
				wantRequests = []string{"GET /api/v1/admin/accounts/42", "POST /api/v1/admin/accounts/42/schedulable", "GET /api/v1/admin/accounts/42"}
			}
			if got := admin.observedRequests(); !reflect.DeepEqual(got, wantRequests) {
				t.Fatalf("management requests = %v, want %v", got, wantRequests)
			}
			s := h.persisted(t)
			if len(s.History) != 4 {
				t.Fatalf("history contains %d records, want both questions from both rounds: %+v", len(s.History), s.History)
			}
			for _, record := range s.History[:2] {
				if record.RoundID != "previous-round" || record.RoundResult != "pass" || record.Action != s.History[0].Action {
					t.Fatalf("later policy outcome overwrote previous history: %+v", record)
				}
			}
			for _, record := range s.History[2:] {
				if record.RoundID != "policy-round" || record.RoundResult != tc.result || !strings.Contains(record.Action, tc.action) || record.Action != s.History[2].Action {
					t.Fatalf("question did not receive the complete round outcome: %+v", record)
				}
			}
			if first, second := s.History[2], s.History[3]; first.Passed || !second.Passed || (first.Error != "") != (tc.firstErr != nil) {
				t.Fatalf("question results were lost when applying the round outcome: %+v / %+v", first, second)
			}
			if tc.stops != (len(s.Quarantined) == 1 && !s.Quarantined[0].Pending) {
				t.Fatalf("unexpected quarantine for %s: %+v", tc.result, s.Quarantined)
			}
		})
	}
}

func TestHealthReturnsCachedDirectoryWithoutCallingHost(t *testing.T) {
	active := guardTestAccount(41)
	active.Name = "test active account"
	active.MetadataJson = []byte(`{"unexpected":"test-only-account-metadata"}`)
	temporarilyLimited := guardTestAccount(42)
	temporarilyLimited.Name = "test temporarily limited account"
	temporarilyLimited.Schedulable = false
	temporarilyLimited.MetadataJson = []byte(`{"schedulable":true}`)
	stopped := guardTestAccount(43)
	stopped.Schedulable = false
	stopped.MetadataJson = []byte(`{"schedulable":false}`)
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{active, temporarilyLimited, stopped}}
	p := guardTestPlugin(newGuardTestHostClient(t, h), guardTestConfig())
	p.refreshDirectory()
	beforeCalls, beforeResolved := h.observedCalls()

	want := []AccountView{
		{ID: 41, Name: active.Name, Platform: "openai", AccountType: "oauth", Status: "active", Schedulable: true},
		{ID: 43, Name: stopped.Name, Platform: "openai", AccountType: "oauth", Status: "active", Schedulable: false},
	}
	for i := 0; i < 2; i++ {
		res, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
		if err != nil || !res.GetHealthy() {
			t.Fatalf("read status with cached accounts: %v, %v", res, err)
		}
		var state struct {
			Accounts       []AccountView `json:"accounts"`
			DirectoryError string        `json:"directory_error"`
		}
		if err := json.Unmarshal([]byte(res.GetStatusJson()), &state); err != nil || state.DirectoryError != "" || !reflect.DeepEqual(state.Accounts, want) {
			t.Fatalf("status contains wrong cached accounts: %+v, error=%v", state, err)
		}
		if strings.Contains(res.GetStatusJson(), "test-only-account-metadata") {
			t.Fatal("status unexpectedly contains raw account metadata")
		}
	}
	if calls, resolved := h.observedCalls(); !reflect.DeepEqual(calls, beforeCalls) || !reflect.DeepEqual(resolved, beforeResolved) {
		t.Fatalf("account cache or health triggered unexpected host calls: %v, resolved %v", calls, resolved)
	}
}

func TestRunVerifiesLiveSchedulingSwitchAfterHealthySnapshot(t *testing.T) {
	const path = "/api/v1/admin/accounts/42"
	for _, tc := range []struct {
		name         string
		rawSwitch    bool
		stopRequests []string
		stopAction   string
	}{
		{
			name: "manual stop after the directory snapshot stays stopped until detection passes", rawSwitch: false,
			stopRequests: []string{"GET " + path}, stopAction: "本轮未修改",
		},
		{
			name: "enabled account is stopped and verified", rawSwitch: true,
			stopRequests: []string{"GET " + path, "POST " + path + "/schedulable", "GET " + path}, stopAction: "已核验",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := guardTestAccount(42)
			account.MetadataJson = []byte(`{"schedulable":true}`)
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
			admin, adminURL := newGuardTestAdmin(t, account.Id, nil)
			admin.mu.Lock()
			admin.schedulable = tc.rawSwitch
			admin.mu.Unlock()
			c := guardTestConfig()
			c.AdminBaseURL = adminURL
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
				return "322", nil
			}
			runGuardWindow(t, p, c, "healthy-snapshot-wrong-answer")
			p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
				return q.Answer, nil
			}
			runGuardWindow(t, p, c, "healthy-snapshot-correct-answer")
			wantRequests := append(tc.stopRequests, "GET "+path, "POST "+path+"/schedulable", "GET "+path)
			if requests := admin.observedRequests(); !reflect.DeepEqual(requests, wantRequests) {
				t.Fatalf("management requests = %v, want %v", requests, wantRequests)
			}
			s := h.persisted(t)
			if len(s.History) != 2 || s.History[0].RoundResult != "fail" || !strings.Contains(s.History[0].Action, tc.stopAction) || s.History[1].RoundResult != "pass" || !strings.Contains(s.History[1].Action, "已恢复调度") {
				t.Fatalf("unexpected account records: %+v", s.History)
			}
			if len(s.Quarantined) != 0 {
				t.Fatalf("verified restore did not clear the stop status: %+v", s.Quarantined)
			}
		})
	}
}

func TestTickRunsIntervalAndDailySchedules(t *testing.T) {
	const pastWindow = "2026-11-29T07:00:00Z"
	for _, tc := range []struct {
		mode       string
		cached     string
		nextWindow string
	}{
		{mode: "interval", cached: pastWindow, nextWindow: "2026-11-29T07:06:00Z"},
		{mode: "daily", nextWindow: "2026-11-29T07:08:00Z"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
			c := guardTestConfig()
			c.ScheduleMode = tc.mode
			c.IntervalMinutes = 6
			c.DailyTimes = []string{"07:00", "07:08"}
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			p.state.LastWindow = tc.cached
			due, err := time.Parse(time.RFC3339, tc.nextWindow)
			if err != nil {
				t.Fatal(err)
			}
			p.tick(guardTestStart.Add(time.Minute))
			if next, running := guardTickStatus(p); !next.Equal(due) || running {
				t.Fatalf("next scheduled time = %s, want %s, running=%t", next, due, running)
			}
			p.tick(due.Add(-time.Second))
			if calls, _ := h.observedCalls(); len(calls) != 0 {
				t.Fatalf("run started before the scheduled time: %v", calls)
			}
			p.tick(due)
			waitGuardIdle(t, p)
			if s := h.persisted(t); s.LastWindow != tc.nextWindow || len(s.History) != 1 || s.History[0].RoundResult != "pass" {
				t.Fatalf("scheduled run did not persist its result: %+v", s)
			}
		})
	}
}
