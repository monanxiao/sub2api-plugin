package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"iqguard/internal/authrecovery/config"
)

const fixtureHostOrigin = "https://fixture.invalid"
const fixtureWorkerToken = "fixture-worker-token-0123456789"

type memoryStore struct {
	s State
}

func (s *memoryStore) Load(context.Context) (State, error) { return s.s, nil }
func (s *memoryStore) Save(_ context.Context, state State) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	var saved State
	if err := json.Unmarshal(b, &saved); err != nil {
		return err
	}
	s.s = saved
	return nil
}

type fixture struct {
	account Account
}

func newFixture() *fixture {
	f := &fixture{account: Account{ID: 7, Name: "fixture", Platform: "openai", Type: "oauth", Status: "active", Schedulable: true, TempReason: "OAuth 401: expired credentials"}}
	f.account.Credentials.ExpiresAt = json.RawMessage(`"2026-01-01T00:00:00Z"`)
	return f
}

func directoryResponse(w http.ResponseWriter, data any) {
	json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
}

func (f *fixture) serveDirectory(w http.ResponseWriter, req *http.Request) bool {
	switch req.Method + " " + req.URL.Path {
	case "GET /v1/accounts":
		directoryResponse(w, map[string]any{"items": []Account{f.account}, "total": 1})
	case "GET /v1/accounts/7":
		directoryResponse(w, f.account)
	case "GET /v1/profiles":
		directoryResponse(w, []AccountProfile{})
	default:
		return false
	}
	return true
}

func newWorkerConfig(t *testing.T, handle http.HandlerFunc) config.Config {
	t.Helper()
	worker := httptest.NewServer(handle)
	t.Cleanup(worker.Close)
	c := config.Default()
	c.AdminBaseURL = fixtureHostOrigin
	c.LoginWorkerURL = worker.URL
	c.LoginWorkerToken = fixtureWorkerToken
	return c
}

func TestOAuthLoginSkipsIneligibleAccounts(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		change func(*Account)
	}{
		{"paused", func(a *Account) { a.Schedulable = false }},
		{"shadow", func(a *Account) { a.IsShadow = true }},
		{"child", func(a *Account) { id := int64(1); a.ParentID = &id }},
		{"disabled", func(a *Account) { a.Status = "inactive" }},
		{"expired", func(a *Account) { ts := now.Unix(); a.ExpiresAt = &ts }},
		{"rate_limited", func(a *Account) { until := now.Add(time.Hour); a.RateUntil = &until }},
		{"overloaded", func(a *Account) { until := now.Add(time.Hour); a.OverloadUntil = &until }},
		{"non_auth_error", func(a *Account) { a.TempReason = "upstream unavailable" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			tc.change(&f.account)
			c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/v1/accounts/7" || !f.serveDirectory(w, req) {
					t.Errorf("ineligible account triggered %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := NewRunner(&memoryStore{})
			r.Now = func() time.Time { return now }
			if err := r.Run(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			if r.State.Checked != 1 || r.State.Candidates != 0 || len(r.State.Attempts) != 0 {
				t.Fatalf("ineligible account entered recovery: %#v", r.State)
			}
		})
	}
}

func TestOAuthLoginRechecksAccountBeforeSubmitting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Account)
	}{
		{"manual_pause", func(a *Account) { a.Schedulable = false }},
		{"reauthorized", func(a *Account) { a.TempReason = "" }},
		{"credentials_changed", func(a *Account) { a.Credentials.ExpiresAt = json.RawMessage(`"2027-01-01T00:00:00Z"`) }},
		{"login_unavailable", func(a *Account) { unavailable := false; a.LoginAvailable = &unavailable }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			reads := 0
			c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/v1/accounts/7" {
					reads++
					account := f.account
					tc.change(&account)
					directoryResponse(w, account)
					return
				}
				if !f.serveDirectory(w, req) {
					t.Errorf("changed account triggered %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := NewRunner(&memoryStore{})
			if err := r.Run(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			if reads != 1 || len(r.State.Attempts) != 0 {
				t.Fatalf("read count=%d, attempts=%v", reads, r.State.Attempts)
			}
		})
	}
}

type rejectLoginIntentStore struct {
	memoryStore
	rejected int
}

func (s *rejectLoginIntentStore) Save(ctx context.Context, state State) error {
	for _, attempt := range state.Attempts {
		if attempt.Phase == "logging_in" && attempt.JobID != "" {
			s.rejected++
			return errors.New("persistence unavailable")
		}
	}
	return s.memoryStore.Save(ctx, state)
}

func TestPersistenceFailureStopsBeforeOAuthLogin(t *testing.T) {
	f := newFixture()
	c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
		if !f.serveDirectory(w, req) {
			t.Errorf("missing durable intent allowed %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	store := &rejectLoginIntentStore{}
	r := NewRunner(store)
	if err := r.Run(context.Background(), c); err == nil || store.rejected == 0 || len(store.s.Attempts) != 0 {
		t.Fatalf("expected login blocked before POST: err=%v rejected=%d attempts=%v", err, store.rejected, store.s.Attempts)
	}
}

func TestUnrelatedStateDoesNotPreventOAuthLogin(t *testing.T) {
	f := newFixture()
	f.account.CredentialsStatus = map[string]bool{"has_refresh_token": true}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("runner accessed host directly via %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(host.Close)
	posts := 0
	c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
		if f.serveDirectory(w, req) {
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/login" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		posts++
		var input struct {
			ID    int64  `json:"account_id"`
			JobID string `json:"job_id"`
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.ID != f.account.ID || input.JobID == "" {
			t.Error("invalid OAuth login request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.account.TempReason = ""
		json.NewEncoder(w).Encode(workerResult{OK: true, AccountID: input.ID, JobID: input.JobID, Result: "recovered"})
	})
	c.AdminBaseURL = host.URL
	store := &memoryStore{s: State{Mode: "unrelated-mode", Scope: c.AdminBaseURL, Attempts: map[int64]Attempt{7: {
		Fingerprint: fingerprint(f.account), Phase: "unrelated-operation", Count: c.MaxAttempts, Next: time.Now().Add(time.Hour),
	}}}}
	r := NewRunner(store)
	ctx := context.Background()
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	if posts != 1 || r.State.Mode != config.RecoveryModeOAuthLogin || len(r.State.History) != 1 || r.State.History[0].Result != "recovered" || r.State.History[0].Attempt != 1 {
		t.Fatalf("legacy attempt did not migrate to OAuth: calls=%d mode=%s history=%v", posts, r.State.Mode, r.State.History)
	}
}
