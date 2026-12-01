package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/recovery"
)

type platformHealthView struct {
	Enabled  bool                       `json:"enabled"`
	Running  bool                       `json:"running"`
	Rows     []recovery.PlatformAccount `json:"platform_accounts"`
	Total    *int                       `json:"platform_total"`
	Loading  bool                       `json:"platform_loading"`
	Error    string                     `json:"platform_error"`
	LastRead string                     `json:"platform_last_read"`
}

func directoryHealth(t *testing.T, p *Plugin) (platformHealthView, string) {
	t.Helper()
	response, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
	if err != nil || !response.GetHealthy() {
		t.Fatalf("health unavailable: %v", err)
	}
	var view platformHealthView
	if err := json.Unmarshal([]byte(response.StatusJson), &view); err != nil {
		t.Fatal(err)
	}
	return view, response.StatusJson
}

func waitForPlatformHealth(t *testing.T, p *Plugin, ready func(platformHealthView) bool) (platformHealthView, string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		view, raw := directoryHealth(t, p)
		if ready(view) {
			return view, raw
		}
		if time.Now().After(deadline) {
			t.Fatalf("directory status did not settle: %s", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func writePlatformPage(w http.ResponseWriter, page, pages, total int, items string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"code":0,"data":{"page":%d,"pages":%d,"total":%d,"items":%s}}`, page, pages, total, items)
}

func TestPlatformDirectoryReadsCompleteHostListWithRecoveryDisabled(t *testing.T) {
	var requests atomic.Int32
	page2Started := make(chan struct{}, 1)
	page2Release := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("X-API-Key") != "fixture-directory-admin-key" ||
			q.Get("platform") != "openai" || q.Get("type") != "oauth" || q.Get("sort_by") != "id" || q.Get("sort_order") != "asc" || q.Get("page_size") != "100" || q.Has("status") {
			t.Error("unexpected platform request; expected only an unfiltered authenticated directory GET")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if q.Get("page") == "1" {
			writePlatformPage(w, 1, 2, 4, `[{"id":1,"platform":"openai","type":"oauth","status":"disabled","schedulable":false,"credentials":{"email":"one@example.test"}},{"id":2,"platform":"openai","type":"oauth","status":"active","is_shadow":true}]`)
			return
		}
		if q.Get("page") != "2" {
			t.Error("unexpected platform directory page")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page2Started <- struct{}{}
		select {
		case <-page2Release:
			writePlatformPage(w, 2, 2, 4, `[{"id":3,"name":"平台旧号","platform":"openai","type":"oauth","status":"error","schedulable":true,"error_message":"OAuth 401 invalid_grant echoed-error","proxy_id":7,"credentials":{"email":" OLD@EXAMPLE.TEST ","access_token":"never-display-access-token","refresh_token":"never-display-refresh-token","plan_type":"plus","subscription_expires_at":"2027-02-01","expires_at":2000000000},"extra":{"email":"old@example.test"}},{"id":4,"platform":"grok","type":"oauth","status":"active"}]`)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-directory-admin-key"
	p.ApplyConfig(c)
	select {
	case <-page2Started:
	case <-time.After(3 * time.Second):
		t.Fatal("second page was not requested while recovery was disabled and account library was empty")
	}
	for range 5 {
		view, _ := directoryHealth(t, p)
		if !view.Loading || view.Total != nil || len(view.Rows) != 0 || view.Running || view.Enabled {
			t.Fatal("partial page published or recovery was started during a read-only platform scan")
		}
	}
	page2Release <- struct{}{}
	view, raw := waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	if *view.Total != 2 || len(view.Rows) != 2 || view.Loading || view.Error != "" {
		t.Fatalf("unexpected filtered directory: %s", raw)
	}
	if view.Rows[0].ID != 1 || view.Rows[0].Status != "disabled" || view.Rows[0].AuthStatus != "paused" {
		t.Fatal("disabled account disappeared or was misclassified")
	}
	row := view.Rows[1]
	if row.ID != 3 || row.Email != "old@example.test" || row.AuthStatus != "auth_error" || row.LoginAvailable || row.LoginIssue != "credentials_missing" ||
		row.PlanType != "plus" || row.SubscriptionExpiresAt != "2027-02-01" || row.TokenExpiresAt == "" || row.ProxyID == nil || *row.ProxyID != 7 || row.StatusSource != "host_saved_credentials" {
		t.Fatalf("unexpected account state: %+v", row)
	}
	if _, err := time.Parse(time.RFC3339, view.LastRead); err != nil || row.CheckedAt != view.LastRead {
		t.Fatal("directory read timestamp is missing or inconsistent")
	}
	for _, sensitive := range []string{"fixture-directory-admin-key", "never-display-access-token", "never-display-refresh-token", "echoed-error"} {
		if strings.Contains(raw, sensitive) {
			t.Fatal("directory snapshot leaked secret data")
		}
	}
	for range 5 {
		directoryHealth(t, p)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("passive Health triggered network requests: got %d", got)
	}
}

func TestPlatformDirectoryFailureClearsRowsAndDistinguishesEmptySuccess(t *testing.T) {
	var scanPhase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch scanPhase.Load() {
		case 0:
			writePlatformPage(w, 1, 1, 1, `[{"id":1,"platform":"openai","type":"oauth","status":"active","schedulable":true}]`)
		case 1:
			if r.URL.Query().Get("page") == "1" {
				writePlatformPage(w, 1, 2, 2, `[{"id":2,"platform":"openai","type":"oauth","status":"active","schedulable":true}]`)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, "private-error-body fixture-admin-token")
		case 2:
			writePlatformPage(w, 1, 1, 0, `[]`)
		}
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-admin-token"
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })

	scanPhase.Store(1)
	p.tick(time.Now().Add(2 * time.Minute))
	failed, raw := waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Error != "" })
	if failed.Total != nil || failed.Loading || len(failed.Rows) != 0 || !strings.Contains(failed.Error, "403") || strings.Contains(raw, "private-error-body") || strings.Contains(raw, c.AdminAPIKey) {
		t.Fatalf("failed page did not clear stale rows or exposed raw details: %s", raw)
	}

	scanPhase.Store(2)
	p.tick(time.Now().Add(2 * time.Minute))
	empty, raw := waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	if *empty.Total != 0 || empty.Rows == nil || len(empty.Rows) != 0 || empty.Error != "" {
		t.Fatalf("successful empty directory was not reported as zero: %s", raw)
	}
}

func TestPlatformDirectoryConfigurationChangeCancelsAndDiscardsOldReads(t *testing.T) {
	oldStarted := make(chan struct{}, 1)
	oldCanceled := make(chan struct{}, 1)
	newStarted := make(chan struct{}, 1)
	newRelease := make(chan struct{}, 1)
	var oldRequests atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oldRequests.Add(1) == 1 {
			writePlatformPage(w, 1, 1, 1, `[{"id":11,"platform":"openai","type":"oauth"}]`)
			return
		}
		oldStarted <- struct{}{}
		<-r.Context().Done()
		oldCanceled <- struct{}{}
		writePlatformPage(w, 1, 1, 1, `[{"id":12,"platform":"openai","type":"oauth"}]`)
	}))
	defer old.Close()
	current := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		newStarted <- struct{}{}
		select {
		case <-newRelease:
			writePlatformPage(w, 1, 1, 1, `[{"id":13,"platform":"openai","type":"oauth"}]`)
		case <-r.Context().Done():
		}
	}))
	defer current.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = old.URL, "fixture-admin-key"
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })

	p.tick(time.Now().Add(2 * time.Minute))
	awaitSignal(t, oldStarted, "old refresh")
	c.AdminBaseURL, c.AdminAPIKey = current.URL, "fixture-replacement-key"
	p.ApplyConfig(c)
	awaitSignal(t, oldCanceled, "cancellation of previous host request")
	awaitSignal(t, newStarted, "new host request")
	loading, _ := directoryHealth(t, p)
	if !loading.Loading || loading.Total != nil || len(loading.Rows) != 0 || loading.LastRead != "" {
		t.Fatal("previous connection's directory remained visible after configuration change")
	}
	newRelease <- struct{}{}
	view, raw := waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	if len(view.Rows) != 1 || view.Rows[0].ID != 13 || view.Error != "" {
		t.Fatalf("old asynchronous read overwrote replacement directory: %s", raw)
	}
}

func TestPlatformDirectoryCloseCancelsRead(t *testing.T) {
	started, cancelled := make(chan struct{}, 1), make(chan struct{}, 1)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		started <- struct{}{}
		<-r.Context().Done()
		cancelled <- struct{}{}
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-close-key"
	p.ApplyConfig(c)
	awaitSignal(t, started, "platform read")
	p.Close()
	awaitSignal(t, cancelled, "platform read cancellation")
	p.tick(time.Now().Add(2 * time.Minute))
	view, _ := directoryHealth(t, p)
	if view.Loading || view.Total != nil || requests.Load() != 1 {
		t.Fatal("stopping plugin left platform reads running")
	}
}

func awaitSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for %s", what)
	}
}

func TestPlatformDirectoryRejectsDuplicateOrInconsistentPagination(t *testing.T) {
	for _, tc := range []struct {
		name              string
		lastTotal, lastID int
	}{
		{name: "duplicate ID", lastTotal: 2, lastID: 1},
		{name: "changed count", lastTotal: 3, lastID: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					writePlatformPage(w, 1, 2, 2, `[{"id":1,"platform":"openai","type":"oauth"}]`)
					return
				}
				writePlatformPage(w, 2, 2, tc.lastTotal, `[{"id":`+strconv.Itoa(tc.lastID)+`,"platform":"openai","type":"oauth"}]`)
			}))
			defer srv.Close()
			c := config.Default()
			c.AdminBaseURL = srv.URL
			rows, _, err := recovery.ReadPlatformAccounts(context.Background(), c)
			if err == nil || rows != nil {
				t.Fatal("published incomplete host pagination")
			}
		})
	}
}
