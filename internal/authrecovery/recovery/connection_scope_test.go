package recovery

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"iqguard/internal/authrecovery/config"
)

func TestConnectionChangeCannotRetainOldProfilesWhenNewProfileReadFails(t *testing.T) {
	c := newWorkerConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/accounts" {
			directoryResponse(w, map[string]any{"items": []Account{}, "total": 0})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	for _, change := range []func(*config.Config){
		func(next *config.Config) { next.AdminBaseURL = "https://second.example.test" },
		func(next *config.Config) { next.AdminAPIKey = "second-key" },
	} {
		store := &memoryStore{}
		runner := NewRunner(store)
		runner.State.AccountScope = ConnectionFingerprint(c)
		runner.State.Accounts = []AccountProfile{{ID: 7, Email: "one@example.test", PlanType: "plus"}}
		next := c
		change(&next)
		if err := runner.Run(context.Background(), next); err != nil {
			t.Fatal(err)
		}
		if len(runner.State.Accounts) != 0 || len(store.s.Accounts) != 0 || store.s.AccountScope != ConnectionFingerprint(next) {
			t.Fatal("old profile survived the connection switch")
		}
	}
}

func TestCanceledRunDoesNotReadOrPublishOldProfiles(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var profileReads atomic.Int32
	c := newWorkerConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/profiles" {
			profileReads.Add(1)
			directoryResponse(w, []AccountProfile{{ID: 7, PlanType: "plus"}})
			return
		}
		cancel()
		directoryResponse(w, map[string]any{"items": []Account{}, "total": 0})
	})
	runner := NewRunner(&memoryStore{})
	_ = runner.Run(ctx, c)
	if profileReads.Load() != 0 || len(runner.State.Accounts) != 0 {
		t.Fatal("canceled run published profile data from its previous connection")
	}
}
