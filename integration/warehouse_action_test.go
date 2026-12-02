package integration

import (
	"bufio"
	"context"
	"encoding/json"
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
				job.Result.Profile == nil || job.Result.Profile.ID != 7 || job.Result.Profile.AccountStatus != "authenticated" ||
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
	// A refresh is a live command over the real SDK transport. It must work
	// without an email and must not replay the preceding login operation.
	login.ActionCommand = config.ActionCommand{RequestID: "refresh-20261202-sdk", RuntimeID: initial.Login.RuntimeID, Type: "refresh"}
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
			if status.Login.Enabled || status.Login.Running || job.Action != "refresh" || job.Email != "" || status.Login.Rows[1].Email != selected {
				t.Fatalf("incorrect directory refresh result: %s", raw)
			}
			if len(job.Result.Profiles) != 2 {
				t.Fatalf("refresh did not actively query platform accounts: %s", raw)
			}
			for _, profile := range job.Result.Profiles {
				if profile.PlanType != "pro" || profile.SubscriptionExpiresAt != "" || profile.Usage == nil ||
					profile.Usage.FiveHour == nil || *profile.Usage.FiveHour.Utilization != 0 {
					t.Fatalf("refresh published stored data instead of current upstream quota: %s", raw)
				}
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("directory refresh timed out: %s", raw)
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
			RequestID string                `json:"request_id"`
			Email     string                `json:"email"`
			Action    string                `json:"action"`
			Status    string                `json:"status"`
			Result    recovery.ActionResult `json:"result"`
		} `json:"action_jobs"`
	} `json:"auto_login"`
}
