package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/guard"
)

func verifyIQRefresh(t *testing.T, ctx context.Context, transport *pluginv1.TransportClient, host *hostFixture, raw []byte) {
	t.Helper()
	type status struct {
		RequestID   string             `json:"directory_refresh_request_id"`
		Status      string             `json:"directory_refresh_status"`
		Loading     bool               `json:"directory_loading"`
		LastRead    string             `json:"directory_last_read"`
		Running     bool               `json:"running"`
		Enabled     bool               `json:"enabled"`
		LastRun     string             `json:"last_run"`
		LastJobID   string             `json:"last_job_id"`
		History     []guard.Record     `json:"history"`
		Quarantined []guard.Quarantine `json:"quarantined"`
		Rows        []guard.AccountRow `json:"account_rows"`
		Login       struct {
			Loading bool `json:"platform_loading"`
			Rows    []struct {
				ID int64 `json:"id"`
			} `json:"platform_accounts"`
			Jobs []struct {
				Action string `json:"action"`
				Status string `json:"status"`
			} `json:"action_jobs"`
		} `json:"auto_login"`
	}
	decode := func(raw string) status {
		t.Helper()
		var s status
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	read := func() status {
		t.Helper()
		health, err := transport.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return decode(health.GetStatusJson())
	}
	wait := func() {
		t.Helper()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	before := read()
	for before.LastRead == "" || before.Loading || before.Login.Loading {
		wait()
		before = read()
	}
	host.mu.Lock()
	stored := bytes.Clone(host.stored)
	reads, writes, hostReads := host.adminReads, host.storageWrites, host.directoryReads
	host.accounts = []*pluginv1.AccountInfo{
		{Id: 77, Name: "freshly-added", Platform: "openai", AccountType: "oauth", Status: "active", Schedulable: true},
		{Id: 78, Name: "inactive-account", Platform: "openai", AccountType: "oauth", Status: "inactive", Schedulable: false},
		{Id: 79, Name: "error-account", Platform: "openai", AccountType: "oauth", Status: "error", Schedulable: false},
	}
	host.mu.Unlock()
	defer func() {
		host.mu.Lock()
		host.accounts = nil
		host.mu.Unlock()
	}()
	if passive := read(); passive.RequestID != before.RequestID || passive.LastRead != before.LastRead || !reflect.DeepEqual(passive.Rows, before.Rows) {
		t.Fatalf("Health changed the directory snapshot before an explicit refresh: %+v", passive)
	}
	response, err := transport.TestConfig(ctx, &pluginv1.TestConfigRequest{ConfigJson: raw})
	if err != nil || !response.GetSuccess() {
		t.Fatalf("IQ refresh rejected across SDK: %v, %v", response, err)
	}
	var receipt struct {
		Accepted *bool `json:"directory_refresh_accepted"`
		Login    struct {
			Accepted *bool  `json:"directory_refresh_accepted"`
			Error    string `json:"directory_refresh_error"`
		} `json:"auto_login"`
	}
	if err := json.Unmarshal([]byte(response.GetStatusJson()), &receipt); err != nil || receipt.Accepted == nil || !*receipt.Accepted ||
		receipt.Login.Accepted == nil || !*receipt.Login.Accepted || receipt.Login.Error != "" {
		t.Fatalf("both account pages must accept refresh using the shared connection: %s, %v", response.GetStatusJson(), err)
	}
	state := decode(response.GetStatusJson())
	requestID := state.RequestID
	if requestID == "" || requestID == before.RequestID {
		t.Fatalf("config test did not start a new IQ directory read: %+v", state)
	}
	for state.RequestID == requestID && (state.Status == "running" || state.Login.Loading) {
		wait()
		state = read()
	}
	if state.RequestID != requestID || state.Status != "done" || state.LastRead == "" || state.Loading || len(state.Rows) != 3 ||
		state.Rows[0].ID != 77 || state.Rows[0].Name != "freshly-added" || !state.Rows[0].CanCheck {
		t.Fatalf("config test did not read the current host directory: %+v", state)
	}
	if len(state.Login.Rows) != len(state.Rows) {
		t.Fatalf("account pages received different directory sizes: %+v", state)
	}
	for i, row := range state.Rows {
		if row.ID != state.Login.Rows[i].ID || (row.ID != 77 && row.CanCheck) {
			t.Fatalf("account pages differ or allow an unavailable account: %+v", state)
		}
	}
	if state.Running || state.Enabled != before.Enabled || state.LastRun != before.LastRun || state.LastJobID != before.LastJobID ||
		!reflect.DeepEqual(state.History, before.History) || !reflect.DeepEqual(state.Quarantined, before.Quarantined) {
		t.Fatalf("config test changed detection settings or records: before=%+v after=%+v", before, state)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.adminReads != reads+2 || host.directoryReads != hostReads || host.storageWrites != writes || !bytes.Equal(host.stored, stored) {
		t.Fatalf("both modules must use the admin directory without HostService.ListAccounts or state writes: admin reads %d to %d, host reads %d to %d, writes %d to %d", reads, host.adminReads, hostReads, host.directoryReads, writes, host.storageWrites)
	}
}
