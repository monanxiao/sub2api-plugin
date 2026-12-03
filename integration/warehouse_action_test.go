package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/recovery"
)

func verifyWarehouseLogin(t *testing.T, transport *pluginv1.TransportClient) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is needed for the warehouse worker integration fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/warehouse-worker.cjs", t.TempDir())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	scan := bufio.NewScanner(stdout)
	if !scan.Scan() {
		t.Fatalf("Node worker fixture did not start: %v", scan.Err())
	}
	var urls struct{ Host, Worker string }
	if err := json.Unmarshal(scan.Bytes(), &urls); err != nil || urls.Host == "" || urls.Worker == "" {
		t.Fatalf("Node worker fixture did not report its addresses: %v", err)
	}

	login := config.Default()
	login.ManagedRuntime = false
	login.AdminBaseURL, login.AdminAPIKey = urls.Host, "fixture-admin-key"
	login.LoginWorkerURL, login.LoginWorkerToken = urls.Worker, "fixture-worker-token-0123456789"
	const selected = "chosen@example.test"
	for _, email := range []string{"other@example.test", selected} {
		login.LoginAccounts = append(login.LoginAccounts, config.LoginAccount{Email: email,
			Password: "fixture-login-password", TOTPSecret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
			Proxy: config.LoginProxy{Protocol: "http", Host: "192.0.2.7", Port: 8080, Username: "fixture-proxy-user", Password: "fixture-proxy-password"}})
	}
	apply := func(c config.Config) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"auto_login": c, "disable_on_failure": false})
		if err != nil {
			t.Fatal(err)
		}
		validated, err := transport.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: raw})
		if err != nil || !validated.GetValid() {
			t.Fatalf("warehouse config validation failed: %s, %v", validated.GetMessage(), err)
		}
		applied, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: validated.GetNormalizedConfigJson()})
		if err != nil || !applied.GetApplied() {
			t.Fatalf("warehouse config apply failed: %s, %v", applied.GetMessage(), err)
		}
	}
	readStatus := func() (status warehouseIntegrationStatus, raw string) {
		t.Helper()
		health, err := transport.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		raw = health.GetStatusJson()
		if err := json.Unmarshal([]byte(raw), &status); err != nil {
			t.Fatal(err)
		}
		return status, raw
	}
	apply(login)
	initial, _ := readStatus()
	if initial.Login.Enabled || initial.Login.RuntimeID == "" {
		t.Fatal("warehouse fixture must have its live runtime ID with inspection stopped")
	}
	const requestID = "login-20261202-48-7"
	login.ActionCommand = config.ActionCommand{RequestID: requestID, RuntimeID: initial.Login.RuntimeID, Email: selected, Type: "login"}
	apply(login)
	apply(login)
	for {
		status, raw := readStatus()
		if len(status.Login.Jobs) != 1 {
			t.Fatalf("expected one warehouse action despite repeated command: %s", raw)
		}
		job := status.Login.Jobs[0]
		if job.Status == "failed" {
			t.Fatalf("warehouse login failed across the Go and Node boundary: %s", raw)
		}
		if job.Status == "done" && len(status.Login.Rows) == 2 {
			if status.Login.Enabled || status.Login.Running || job.RequestID != requestID || job.Email != selected || job.Action != "login" ||
				job.Result == nil || job.Result.Profile == nil || job.Result.Profile.ID != 7 || job.Result.Profile.AccountStatus != "authenticated" ||
				job.Result.Profile.PlanType != "plus" || job.Result.Profile.SubscriptionExpiresAt != "2027-12-01T00:00:00Z" ||
				status.Login.Rows[0].ID != 3 || status.Login.Rows[1].Email != selected {
				t.Fatalf("incorrect warehouse result or account association: %s", raw)
			}
			for _, secret := range []string{"fixture-login-password", "fixture-access-token", "fixture-refresh-token", "fixture-worker-token"} {
				if strings.Contains(raw, secret) {
					t.Fatal("warehouse health leaked a fixture credential")
				}
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("warehouse action timed out: %s", raw)
		case <-time.After(10 * time.Millisecond):
		}
	}
	readFixtureRequests := func() []string {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, urls.Host+"/__fixture/requests", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var requests []string
		if err := json.NewDecoder(response.Body).Decode(&requests); response.StatusCode != http.StatusOK || err != nil {
			t.Fatalf("cannot read fixture requests: HTTP %d, %v", response.StatusCode, err)
		}
		return requests
	}
	assertDirectoryOnly := func(operation string, before []string) {
		t.Helper()
		requests := readFixtureRequests()
		if len(requests) != len(before)+1 || requests[len(before)] != "GET /api/v1/admin/accounts" {
			t.Fatalf("%s should only read the host directory: before=%v after=%v", operation, before, requests)
		}
	}
	isPlatformUsage := func(usage *recovery.AccountUsage) bool {
		return usage != nil && usage.StatusSource == "host_usage" && usage.CheckedAt == "2020-01-02T03:04:05Z" &&
			usage.FiveHour != nil && usage.FiveHour.Utilization != nil && *usage.FiveHour.Utilization == 42.5 &&
			usage.SevenDay != nil && usage.SevenDay.Utilization != nil && *usage.SevenDay.Utilization == 0
	}
	// Refresh over the SDK transport reads the host directory once, even if the command is submitted twice.
	beforeRefresh := readFixtureRequests()
	const refreshID = "refresh-20261202-sdk"
	login.ActionCommand = config.ActionCommand{RequestID: refreshID, RuntimeID: initial.Login.RuntimeID, Type: "refresh"}
	apply(login)
	apply(login)
	for {
		status, raw := readStatus()
		if len(status.Login.Jobs) != 2 {
			t.Fatalf("expected a single directory refresh after login: %s", raw)
		}
		job := status.Login.Jobs[1]
		if job.Status == "failed" {
			t.Fatalf("directory refresh failed across SDK transport: %s", raw)
		}
		if job.Status == "done" && len(status.Login.Rows) == 2 {
			row := status.Login.Rows[1]
			if status.Login.Enabled || status.Login.Running || job.RequestID != refreshID || job.Action != "refresh" || job.Email != "" || job.Result != nil ||
				row.Email != selected || row.PlanType != "plus" || row.SubscriptionExpiresAt != "2027-12-01T00:00:00Z" ||
				row.StatusSource != "host_saved_credentials" || !isPlatformUsage(row.Usage) || strings.Contains(raw, "fixture-private-usage-metadata") {
				t.Fatalf("incorrect directory refresh result: %s", raw)
			}
			assertDirectoryOnly("refresh", beforeRefresh)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("directory refresh timed out: %s", raw)
		case <-time.After(10 * time.Millisecond):
		}
	}
	beforeUsage := readFixtureRequests()
	const usageID = "usage-platform-sdk"
	login.ActionCommand = config.ActionCommand{RequestID: usageID, RuntimeID: initial.Login.RuntimeID, Email: selected, Type: "usage"}
	apply(login)
	apply(login)
	for {
		status, raw := readStatus()
		if len(status.Login.Jobs) != 3 {
			t.Fatalf("expected a single usage action across SDK transport: %s", raw)
		}
		job := status.Login.Jobs[2]
		if job.Status == "failed" {
			t.Fatalf("platform usage read failed across SDK transport: %s", raw)
		}
		if job.Status == "done" {
			if status.Login.Enabled || status.Login.Running || job.RequestID != usageID || job.Action != "usage" || job.Email != selected ||
				job.Result == nil || job.Result.Profile == nil || job.Result.Profile.ID != 7 || job.Result.Profile.Email != selected ||
				job.Result.Profile.AccountStatus != "" || job.Result.Profile.PlanType != "" || !isPlatformUsage(job.Result.Usage) || strings.Contains(raw, "fixture-private-usage-metadata") {
				t.Fatalf("incorrect saved platform usage result: %s", raw)
			}
			assertDirectoryOnly("usage", beforeUsage)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("platform usage read timed out: %s", raw)
		case <-time.After(10 * time.Millisecond):
		}
	}
	beforePlan := readFixtureRequests()
	const planID = "plan-platform-sdk"
	login.ActionCommand = config.ActionCommand{RequestID: planID, RuntimeID: initial.Login.RuntimeID, Email: selected, Type: "plan"}
	apply(login)
	apply(login)
	for {
		status, raw := readStatus()
		if len(status.Login.Jobs) != 4 {
			t.Fatalf("expected a single plan read across SDK transport: %s", raw)
		}
		job := status.Login.Jobs[3]
		if job.Status == "failed" {
			t.Fatalf("platform plan read failed across SDK transport: %s", raw)
		}
		if job.Status == "done" {
			if status.Login.Enabled || status.Login.Running || job.RequestID != planID || job.Action != "plan" || job.Email != selected ||
				job.Result == nil || job.Result.Profile == nil || job.Result.Usage != nil || len(status.Login.Rows) != 2 {
				t.Fatalf("incorrect platform plan read result: %s", raw)
			}
			profile, row := job.Result.Profile, status.Login.Rows[1]
			if profile.ID != 7 || profile.Email != selected || profile.StatusSource != "host_saved_credentials" ||
				profile.PlanType != "plus" || profile.SubscriptionExpiresAt != "2027-12-01T00:00:00Z" || profile.AccountStatus != "" ||
				row.ID != profile.ID || row.Email != profile.Email || row.PlanType != profile.PlanType ||
				row.SubscriptionExpiresAt != profile.SubscriptionExpiresAt || !isPlatformUsage(row.Usage) {
				t.Fatalf("plan read must report the saved platform plan and expiry: %s", raw)
			}
			assertDirectoryOnly("plan", beforePlan)
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("platform plan read timed out: %s", raw)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

type warehouseIntegrationStatus struct {
	Login struct {
		Enabled   bool                       `json:"enabled"`
		Running   bool                       `json:"running"`
		RuntimeID string                     `json:"runtime_id"`
		Rows      []recovery.PlatformAccount `json:"platform_accounts"`
		Jobs      []struct {
			RequestID string                 `json:"request_id"`
			Email     string                 `json:"email"`
			Action    string                 `json:"action"`
			Status    string                 `json:"status"`
			Result    *recovery.ActionResult `json:"result"`
		} `json:"action_jobs"`
	} `json:"auto_login"`
}
