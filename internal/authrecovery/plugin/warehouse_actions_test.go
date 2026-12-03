package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/authrecovery/config"
)

func TestWarehouseActionUsesSavedAccountAndRunsOnce(t *testing.T) {
	const accountJSON = `{"id":7,"platform":"openai","type":"oauth","status":"active","schedulable":true,"credentials":{"email":"one@example.test","chatgpt_account_id":"acct-one","chatgpt_user_id":"user-one","plan_type":"free","subscription_expires_at":"2027-01-02","access_token":"fixture-account-access"},"extra":{"codex_5h_used_percent":42,"codex_7d_used_percent":0,"codex_usage_updated_at":"2026-11-01T03:04:05Z","secret":"fixture-platform-secret"}}`
	var usageRequests atomic.Int32
	var manualRead atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-API-Key") != "fixture-key" {
			t.Errorf("unexpected request method or authentication: %s", r.Method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			if !manualRead.Load() {
				writePlatformPage(w, 1, 1, 1, "["+accountJSON+"]")
				return
			}
			usageRequests.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				writePlatformPage(w, 1, 1, 1, "["+accountJSON+"]")
			case <-r.Context().Done():
			}
		default:
			t.Errorf("unexpected host route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	base := config.Default()
	base.AdminBaseURL, base.AdminAPIKey = srv.URL, "fixture-key"
	base.LoginAccounts = []config.LoginAccount{{Email: "ONE@example.test", Password: "fixture-password"}, {Email: "two@example.test"}}
	p.ApplyConfig(base)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil && !v.Loading })
	manualRead.Store(true)
	p.mu.Lock()
	p.ready = true
	p.mu.Unlock()
	status, _ := p.Health(context.Background(), &pluginv1.HealthRequest{})
	var initial struct {
		RuntimeID string `json:"runtime_id"`
	}
	if err := json.Unmarshal([]byte(status.StatusJson), &initial); err != nil || initial.RuntimeID == "" {
		t.Fatalf("runtime ID missing: %v", err)
	}
	cmd := base
	cmd.ActionCommand = config.ActionCommand{RequestID: "login-20261202-7-1", RuntimeID: initial.RuntimeID, Email: "one@example.test", Type: "usage"}
	apply := func(c config.Config, accepted bool) {
		t.Helper()
		handled, err := p.ApplyAction(context.Background(), c)
		if !handled || (err == nil) != accepted {
			t.Fatalf("action handled=%v error=%v, expected acceptance=%v", handled, err, accepted)
		}
	}
	wrongRuntime := cmd
	wrongRuntime.RuntimeID = "old-runtime-instance"
	apply(wrongRuntime, false)
	changed := cmd
	changed.IntervalSeconds++
	apply(changed, false)
	missing := cmd
	missing.Email = "missing@example.test"
	apply(missing, false)
	apply(cmd, true)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("usage query didn't run with scheduled inspection disabled")
	}
	apply(cmd, true)
	other := cmd
	other.RequestID += "-other"
	apply(other, false)
	close(release)

	job, statusJSON := waitForWarehouseJob(t, p)
	if job.RequestID != cmd.RequestID || job.Email != cmd.Email || job.Action != "usage" || job.Status != "done" ||
		job.Result == nil || job.Result.Profile == nil || job.Result.Profile.PlanType != "" || job.Result.Profile.SubscriptionExpiresAt != "" ||
		job.Result.Profile.StatusSource != "host_usage" || job.Result.Profile.AccountStatus != "" ||
		job.Result.Usage == nil || job.Result.Usage.FiveHour == nil || *job.Result.Usage.FiveHour.Utilization != 42 ||
		job.Result.Usage.SevenDay == nil || *job.Result.Usage.SevenDay.Utilization != 0 || job.Result.Usage.CheckedAt != "2026-11-01T03:04:05Z" {
		t.Fatalf("unexpected action result: %s", statusJSON)
	}
	for _, secret := range []string{"fixture-platform-secret", "fixture-account-access", "fixture-password", "fixture-key"} {
		if strings.Contains(statusJSON, secret) {
			t.Fatal("account action published a credential")
		}
	}
	apply(cmd, true)
	other = cmd
	other.Type = "plan"
	apply(other, false)
	if usageRequests.Load() != 1 {
		t.Fatalf("action replayed %d times", usageRequests.Load())
	}
}

func waitForWarehouseJob(t *testing.T, p *Plugin) (warehouseJob, string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		health, _ := p.Health(context.Background(), &pluginv1.HealthRequest{})
		var status struct {
			Running bool           `json:"running"`
			Jobs    []warehouseJob `json:"action_jobs"`
		}
		if err := json.Unmarshal([]byte(health.StatusJson), &status); err != nil {
			t.Fatal(err)
		}
		if len(status.Jobs) == 1 && !status.Running {
			return status.Jobs[0], health.StatusJson
		}
		if time.Now().After(deadline) {
			t.Fatalf("warehouse job didn't settle: %s", health.StatusJson)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
