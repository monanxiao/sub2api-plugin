package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func verifyIQRefresh(t *testing.T, ctx context.Context, transport *pluginv1.TransportClient, host *hostFixture, raw []byte, runtimeID, requestID string) {
	t.Helper()
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	before, err := transport.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var previous struct {
		LastRun string `json:"last_run"`
	}
	if err := json.Unmarshal([]byte(before.StatusJson), &previous); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.accounts = []*pluginv1.AccountInfo{{Id: 77, Name: "freshly-added", Platform: "openai", AccountType: "oauth", Status: "inactive", Schedulable: false}}
	host.mu.Unlock()
	defer func() {
		host.mu.Lock()
		host.accounts = nil
		host.mu.Unlock()
	}()
	saved["refresh_request_id"], saved["refresh_runtime_id"] = requestID, runtimeID
	command, _ := json.Marshal(saved)
	for range 2 {
		response, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: command})
		if err != nil || !response.GetApplied() {
			t.Fatalf("IQ refresh rejected across SDK: %v %v", response, err)
		}
	}
	for {
		health, err := transport.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			RequestID string `json:"directory_refresh_request_id"`
			Status    string `json:"directory_refresh_status"`
			Loading   bool   `json:"directory_loading"`
			LastRead  string `json:"directory_last_read"`
			Running   bool   `json:"running"`
			LastRun   string `json:"last_run"`
			Rows      []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"account_rows"`
		}
		if err := json.Unmarshal([]byte(health.StatusJson), &state); err != nil {
			t.Fatal(err)
		}
		if state.RequestID == requestID && state.Status == "failed" {
			t.Fatalf("IQ refresh failed: %s", health.StatusJson)
		}
		if state.RequestID == requestID && state.Status == "done" {
			if state.Loading || state.Running || state.LastRun != previous.LastRun || state.LastRead == "" || len(state.Rows) != 1 || state.Rows[0].ID != 77 || state.Rows[0].Name != "freshly-added" {
				t.Fatalf("IQ refresh did not fetch the current host list independently of detection: %s", health.StatusJson)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("IQ refresh did not complete: %s", health.StatusJson)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
