package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"iqguard/internal/authrecovery/config"
)

func TestManualDirectoryRefreshOnlyReadsPlatformAccounts(t *testing.T) {
	var requests atomic.Int32
	var current atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Errorf("platform refresh made an unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		requests.Add(1)
		query := r.URL.Query()
		if query.Get("platform") != "openai" || query.Get("type") != "oauth" || query.Get("page_size") != "100" {
			t.Errorf("unexpected platform directory query: %s", r.URL.RawQuery)
		}
		page, start, end := 1, 1, 100
		if query.Get("page") == "2" {
			page, start, end = 2, 101, 101
		}
		plan := "free"
		if current.Load() {
			plan = "plus"
		}
		items := make([]map[string]any, 0, end-start+1)
		for id := start; id <= end; id++ {
			items = append(items, map[string]any{
				"id": id, "platform": "openai", "type": "oauth", "status": "active",
				"credentials": map[string]any{
					"email": fmt.Sprintf("account-%d@example.test", id), "chatgpt_account_id": fmt.Sprintf("acct-%d", id),
					"plan_type": plan, "subscription_expires_at": "2027-01-02",
				},
			})
		}
		body, err := json.Marshal(items)
		if err != nil {
			t.Error(err)
			return
		}
		writePlatformPage(w, page, 2, 101, string(body))
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey, c.IntervalSeconds = srv.URL, "fixture-key", 86400
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	current.Store(true)
	p.mu.Lock()
	p.ready = true
	runtimeID := p.runtimeID
	p.mu.Unlock()
	c.ActionCommand = config.ActionCommand{RequestID: "refresh-platform-only", RuntimeID: runtimeID, Type: "refresh"}
	if handled, err := p.ApplyAction(context.Background(), c); !handled || err != nil {
		t.Fatalf("platform refresh rejected: %v", err)
	}
	job, raw := waitForWarehouseJob(t, p)
	view, _ := directoryHealth(t, p)
	if job.Status != "done" || job.Result != nil || len(view.Rows) != 101 || requests.Load() != 4 {
		t.Fatalf("refresh must only read two directory pages and omit bulk query results: %s", raw)
	}
	for _, row := range view.Rows {
		if row.PlanType != "plus" || row.SubscriptionExpiresAt != "2027-01-02" || row.StatusSource != "host_saved_credentials" {
			t.Fatalf("refresh failed to use the current platform record: %+v", row)
		}
	}
	// The display baseline must outlive retained action jobs and ordinary settings changes.
	p.mu.Lock()
	p.actionJobs = nil
	p.mu.Unlock()
	c.CooldownMinutes++
	p.ApplyConfig(c)
	readRefreshTime := func() string {
		t.Helper()
		_, status := directoryHealth(t, p)
		var snapshot struct {
			RefreshedAt string `json:"platform_refreshed_at"`
		}
		if err := json.Unmarshal([]byte(status), &snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot.RefreshedAt
	}
	if readRefreshTime() != job.FinishedAt {
		t.Fatal("platform refresh baseline disappeared with retained tasks or settings changes")
	}
	c.AdminAPIKey = "replacement-fixture-key"
	p.ApplyConfig(c)
	if readRefreshTime() != "" {
		t.Fatal("platform refresh baseline leaked across host connections")
	}
}

func TestManualDirectoryRefreshBypassesIntervalAndDiscardsInflightSnapshot(t *testing.T) {
	var requests atomic.Int32
	started, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" ||
			r.Header.Get("Cache-Control") != "no-cache, no-store" {
			t.Errorf("refresh must only read the host directory without cached HTTP responses: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch requests.Add(1) {
		case 1:
			writePlatformPage(w, 1, 1, 1, `[{"id":1,"platform":"openai","type":"oauth","credentials":{"email":"old@example.test"}}]`)
		case 2:
			started <- struct{}{}
			<-r.Context().Done()
			canceled <- struct{}{}
			writePlatformPage(w, 1, 1, 1, `[{"id":2,"platform":"openai","type":"oauth"}]`)
		default:
			writePlatformPage(w, 1, 1, 1, `[{"id":3,"platform":"openai","type":"oauth","credentials":{"email":"current@example.test"}}]`)
		}
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey, c.IntervalSeconds = srv.URL, "fixture-key", 86400
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	p.tick(time.Now().Add(48 * time.Hour))
	awaitSignal(t, started, "inflight background directory read")
	p.mu.Lock()
	p.ready = true
	runtimeID := p.runtimeID
	p.mu.Unlock()
	c.ActionCommand = config.ActionCommand{RequestID: "refresh-20261202-1", RuntimeID: runtimeID, Type: "refresh"}
	for range 2 {
		if handled, err := p.ApplyAction(context.Background(), c); !handled || err != nil {
			t.Fatalf("manual refresh rejected: %v", err)
		}
	}
	awaitSignal(t, canceled, "cancellation of old directory request")
	job, raw := waitForWarehouseJob(t, p)
	view, _ := directoryHealth(t, p)
	if job.Status != "done" || len(view.Rows) != 1 || view.Rows[0].ID != 3 || view.Rows[0].Email != "current@example.test" ||
		view.Loading || view.Enabled || view.Running || requests.Load() != 3 {
		t.Fatalf("manual refresh failed to replace snapshot exactly once: %s", raw)
	}
	if handled, err := p.ApplyAction(context.Background(), c); !handled || err != nil || requests.Load() != 3 {
		t.Fatalf("duplicate refresh was replayed: %v", err)
	}
}

func TestManualDirectoryRefreshFailureClearsOldSnapshot(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		writePlatformPage(w, 1, 1, 1, `[{"id":1,"platform":"openai","type":"oauth"}]`)
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-key"
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	p.mu.Lock()
	p.ready = true
	runtimeID := p.runtimeID
	p.mu.Unlock()
	fail.Store(true)
	c.ActionCommand = config.ActionCommand{RequestID: "refresh-20261202-2", RuntimeID: runtimeID, Type: "refresh"}
	if handled, err := p.ApplyAction(context.Background(), c); !handled || err != nil {
		t.Fatalf("refresh rejected: %v", err)
	}
	job, raw := waitForWarehouseJob(t, p)
	view, _ := directoryHealth(t, p)
	if job.Status != "failed" || view.Total != nil || len(view.Rows) != 0 || view.LastRead != "" || view.Error == "" || view.Loading {
		t.Fatalf("failed refresh retained stale data: %s", raw)
	}
}

func TestManualDirectoryRefreshCanceledBySettingsChangeCanReadAgain(t *testing.T) {
	var requests atomic.Int32
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 2 {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		writePlatformPage(w, 1, 1, 0, `[]`)
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-key"
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	p.mu.Lock()
	p.ready = true
	runtimeID := p.runtimeID
	p.mu.Unlock()
	command := c
	command.ActionCommand = config.ActionCommand{RequestID: "refresh-20261202-3", RuntimeID: runtimeID, Type: "refresh"}
	if handled, err := p.ApplyAction(context.Background(), command); !handled || err != nil {
		t.Fatalf("refresh rejected: %v", err)
	}
	awaitSignal(t, started, "manual directory refresh")
	// This setting cancels an action without changing the directory connection.
	c.CooldownMinutes++
	p.ApplyConfig(c)
	job, raw := waitForWarehouseJob(t, p)
	view, _ := waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil && !v.Loading })
	if job.Status != "failed" || *view.Total != 0 || requests.Load() != 3 {
		t.Fatalf("canceled refresh left directory permanently loading: %s", raw)
	}
}
