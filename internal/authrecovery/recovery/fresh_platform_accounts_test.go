package recovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"iqguard/internal/authrecovery/config"
)

func TestReadFreshPlatformAccountsSeparatesLiveAndUnavailableProfiles(t *testing.T) {
	row := func(id int, email, accountID string) string {
		return fmt.Sprintf(`{"id":%d,"platform":"openai","type":"oauth","credentials":{"email":%q,"chatgpt_account_id":%q,"plan_type":"host-old","subscription_expires_at":"2027-01-02"}}`, id, email, accountID)
	}
	one := row(11, "one@example.test", "acct-one")
	two := row(12, "two@example.test", "acct-two")
	three := row(13, "three@example.test", "acct-three")
	items := strings.Join([]string{one, two, three, row(14, "dup@example.test", "acct-four"), row(15, "DUP@example.test", "acct-five"), row(16, "", "acct-six")}, ",")
	var directoryReads, quotaReads atomic.Int32
	fetchedAt := time.Now().Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			directoryReads.Add(1)
			fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":1,"total":6,"items":[`+items+`]}}`)
		case "/api/v1/admin/accounts/11":
			fmt.Fprint(w, `{"code":0,"data":`+one+`}`)
		case "/api/v1/admin/accounts/12":
			fmt.Fprint(w, `{"code":0,"data":`+two+`}`)
		case "/api/v1/admin/accounts/13":
			fmt.Fprint(w, `{"code":0,"data":`+three+`}`)
		case "/api/v1/admin/openai/accounts/11/quota":
			quotaReads.Add(1)
			fmt.Fprintf(w, `{"code":0,"data":{"account_id":"acct-one","plan_type":"pro","fetched_at":%d,"rate_limit":{"primary_window":{"limit_window_seconds":18000,"used_percent":0}}}}`, fetchedAt)
		case "/api/v1/admin/openai/accounts/12/quota":
			quotaReads.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"fixture-upstream-secret"}`)
		case "/api/v1/admin/openai/accounts/13/quota":
			quotaReads.Add(1)
			fmt.Fprintf(w, `{"code":0,"data":{"account_id":"acct-three","plan_type":"free","fetched_at":%d}}`, fetchedAt)
		default:
			t.Errorf("unexpected request for an unknown or ambiguous identity: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := config.Default()
	c.AdminBaseURL = srv.URL
	rows, profiles, checkedAt, err := ReadFreshPlatformAccounts(context.Background(), c)
	if err != nil || checkedAt.IsZero() || len(rows) != 6 || len(profiles) != 3 || directoryReads.Load() != 1 || quotaReads.Load() != 3 {
		t.Fatalf("unexpected refresh results: rows=%d profiles=%d checked=%s directory=%d quota=%d err=%v", len(rows), len(profiles), checkedAt, directoryReads.Load(), quotaReads.Load(), err)
	}
	current, unavailable, partial := profiles[0], profiles[1], profiles[2]
	for _, unresolved := range rows[3:] {
		if unresolved.PlanType != "" || unresolved.SubscriptionExpiresAt != "" || unresolved.StatusSource != "upstream_quota_unavailable" {
			t.Fatal("unresolved identities retained a stored subscription after refresh")
		}
	}
	if current.ID != 11 || current.Email != "one@example.test" || current.StatusSource != "upstream_quota" ||
		current.PlanType != "pro" || current.SubscriptionExpiresAt != "" || current.Usage == nil ||
		current.Usage.FiveHour == nil || *current.Usage.FiveHour.Utilization != 0 {
		t.Fatalf("current quota not returned: %+v", current)
	}
	if unavailable.ID != 12 || unavailable.Email != "two@example.test" || unavailable.StatusSource != "upstream_quota_unavailable" ||
		unavailable.ProfileError != "quota_unavailable" || unavailable.PlanType != "" || unavailable.SubscriptionExpiresAt != "" ||
		unavailable.Usage != nil || unavailable.CheckedAt == "" {
		t.Fatalf("failed quota exposed old data or lost the failure: %+v", unavailable)
	}
	if partial.ID != 13 || partial.PlanType != "free" || partial.StatusSource != "upstream_quota" || partial.Usage != nil {
		t.Fatalf("a fresh plan should survive missing usage windows: %+v", partial)
	}
	raw, _ := json.Marshal(profiles)
	if strings.Contains(string(raw), "fixture-upstream-secret") || strings.Contains(string(raw), "host-old") {
		t.Fatal("live profiles include stale host data or an upstream error message")
	}
}

func TestReadFreshPlatformAccountsCancelDiscardsResults(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":1,"total":1,"items":[`+warehouseAccountRow+`]}}`)
		case "/api/v1/admin/accounts/7":
			fmt.Fprint(w, `{"code":0,"data":`+warehouseAccountRow+`}`)
		case "/api/v1/admin/openai/accounts/7/quota":
			close(entered)
			<-r.Context().Done()
		default:
			t.Errorf("unexpected account request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := config.Default()
	c.AdminBaseURL = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type refreshResult struct {
		rows      []PlatformAccount
		profiles  []AccountProfile
		checkedAt time.Time
		err       error
	}
	result := make(chan refreshResult, 1)
	go func() {
		rows, profiles, checkedAt, err := ReadFreshPlatformAccounts(ctx, c)
		result <- refreshResult{rows, profiles, checkedAt, err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the quota request did not start")
	}
	cancel()
	select {
	case response := <-result:
		if response.err != context.Canceled || response.rows != nil || response.profiles != nil || !response.checkedAt.IsZero() {
			t.Fatalf("a canceled refresh published results: %+v", response)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the canceled quota request did not return")
	}
}
