package recovery

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOAuthLoginUsesWorkerWithoutRefreshToken(t *testing.T) {
	f := newFixture()
	var calls int
	c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+fixtureWorkerToken {
			t.Error("missing worker authentication")
		}
		if f.serveDirectory(w, req) {
			if req.Header.Get("X-Host-Origin") != fixtureHostOrigin {
				t.Error("missing directory host identity")
			}
			return
		}
		calls++
		var input struct {
			JobID      string `json:"job_id"`
			AccountID  int64  `json:"account_id"`
			HostOrigin string `json:"host_origin"`
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/login" || json.NewDecoder(req.Body).Decode(&input) != nil || input.AccountID != 7 || input.HostOrigin != fixtureHostOrigin {
			t.Error("invalid login target")
		}
		f.account.TempReason = ""
		f.account.Status = "active"
		json.NewEncoder(w).Encode(workerResult{OK: true, AccountID: 7, JobID: input.JobID, Result: "recovered"})
	})
	r := NewRunner(&memoryStore{})
	if err := r.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(r.State.History) != 1 || r.State.History[0].Result != "recovered" {
		t.Fatalf("worker=%d state=%#v", calls, r.State.History)
	}
}

func TestOAuthScanRecordsUnavailableAccountsAndRecoversWhenReady(t *testing.T) {
	available, unavailable := true, false
	missing := Account{ID: 7, Name: "missing", Platform: "openai", Type: "oauth", Status: "error", Schedulable: true, ErrorMessage: "OAuth 401", LoginAvailable: &unavailable, LoginIssue: "credentials_missing"}
	ready := Account{ID: 8, Name: "ready", Platform: "openai", Type: "oauth", Status: "error", Schedulable: true, ErrorMessage: "OAuth 401", LoginAvailable: &available, LoginRevision: "fixture-ready"}
	healthy := Account{ID: 9, Name: "healthy", Platform: "openai", Type: "oauth", Status: "active", Schedulable: true, LoginAvailable: &unavailable, LoginIssue: "email_missing"}
	var posts []int64
	c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
		success := func(data any) { json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data}) }
		switch req.Method + " " + req.URL.Path {
		case "GET /v1/accounts":
			var items []Account
			switch req.URL.Query().Get("page") {
			case "1":
				items = []Account{missing}
			case "2":
				items = []Account{ready, healthy}
			default:
				t.Error("unexpected account page")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			success(map[string]any{"items": items, "total": 3})
		case "GET /v1/accounts/7":
			success(missing)
		case "GET /v1/accounts/8":
			success(ready)
		case "GET /v1/profiles":
			success([]AccountProfile{})
		case "POST /v1/login":
			var input struct {
				ID         int64  `json:"account_id"`
				Job        string `json:"job_id"`
				HostOrigin string `json:"host_origin"`
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.HostOrigin != fixtureHostOrigin {
				t.Error("invalid worker login request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			posts = append(posts, input.ID)
			var account *Account
			switch input.ID {
			case missing.ID:
				account = &missing
			case ready.ID:
				account = &ready
			}
			if account == nil || account.loginUnavailable() {
				t.Errorf("login submitted for unavailable account %d", input.ID)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			account.Status, account.ErrorMessage = "active", ""
			json.NewEncoder(w).Encode(workerResult{OK: true, AccountID: input.ID, JobID: input.Job, Result: "recovered"})
		default:
			t.Errorf("unexpected worker request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	store := &memoryStore{}
	r := NewRunner(store)
	if err := r.Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	if r.State.Checked != 3 || r.State.Candidates != 2 || !slices.Equal(posts, []int64{8}) || len(r.State.Attempts) != 0 {
		t.Fatalf("scan counts or submissions differ: checked=%d candidates=%d posts=%v attempts=%v", r.State.Checked, r.State.Candidates, posts, r.State.Attempts)
	}
	if len(r.State.History) != 2 || r.State.History[0].Result != "credentials_missing" || r.State.History[0].AccountID != 7 || r.State.History[0].Attempt != 0 || r.State.History[1].Result != "recovered" {
		t.Fatalf("unexpected scan history %v", r.State.History)
	}
	r = NewRunner(store)
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(r.State.History) != 2 || !slices.Equal(posts, []int64{8}) {
		t.Fatalf("unchanged scan duplicated history or submitted login: history=%v posts=%v", r.State.History, posts)
	}
	missing.LoginIssue = "credentials_ambiguous"
	if err := r.Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(r.State.History) != 3 || r.State.History[2].Result != "credentials_ambiguous" || !slices.Equal(posts, []int64{8}) {
		t.Fatalf("changed gap not reported correctly: history=%v posts=%v", r.State.History, posts)
	}
	missing.LoginAvailable, missing.LoginIssue, missing.LoginRevision = &available, "", "fixture-replenished"
	if err := r.Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(posts, []int64{8, 7}) || len(r.State.History) != 4 || r.State.History[3].Result != "recovered" || r.State.History[3].Attempt != 1 || r.State.LoginGapDigest != "" {
		t.Fatalf("supplemented account did not resume: history=%v posts=%v digest=%s", r.State.History, posts, r.State.LoginGapDigest)
	}
}

func TestPendingLoginQueriesJobAndNeverReposts(t *testing.T) {
	f := newFixture()
	f.account.LoginRevision = "fixture-pending-original"
	posts, gets := 0, 0
	var job string
	c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
		if f.serveDirectory(w, req) {
			return
		}
		if req.Method == "POST" {
			posts++
			var input map[string]any
			json.NewDecoder(req.Body).Decode(&input)
			job = input["job_id"].(string)
			w.WriteHeader(502)
			return
		}
		gets++
		if !strings.HasSuffix(req.URL.Path, job) {
			t.Error("wrong pending job")
		}
		f.account.TempReason = ""
		json.NewEncoder(w).Encode(workerResult{OK: true, AccountID: 7, JobID: job, Result: "recovered"})
	})
	store := &memoryStore{}
	r := NewRunner(store)
	if err := r.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if r.State.Attempts[7].Phase != "pending" {
		t.Fatal("must await uncertain submission")
	}
	// A process restart reuses the durable worker job ID even if the login row was deleted.
	unavailable := false
	f.account.LoginAvailable, f.account.LoginIssue, f.account.LoginRevision = &unavailable, "credentials_missing", ""
	restarted := NewRunner(store)
	if err := restarted.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if posts != 1 || gets != 1 || restarted.State.History[len(restarted.State.History)-1].Result != "recovered" {
		t.Fatalf("posts=%d gets=%d", posts, gets)
	}
}
func TestLoginFailureCooldownAndLimit(t *testing.T) {
	f := newFixture()
	calls := 0
	c := newWorkerConfig(t, func(w http.ResponseWriter, req *http.Request) {
		if f.serveDirectory(w, req) {
			return
		}
		calls++
		var input map[string]any
		json.NewDecoder(req.Body).Decode(&input)
		json.NewEncoder(w).Encode(workerResult{AccountID: 7, JobID: input["job_id"].(string), Result: "failed", Code: "login_timeout", Retryable: true})
	})
	c.MaxAttempts = 2
	r := NewRunner(&memoryStore{})
	now := time.Now()
	r.Now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		if err := r.Run(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatal("cooldown ignored")
	}
	now = now.Add(time.Hour)
	if err := r.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := r.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || r.State.Attempts[7].Phase != "manual" {
		t.Fatal("login attempt limit ignored")
	}
}
