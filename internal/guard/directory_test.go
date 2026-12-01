package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc"
)

const directoryTestMetadata = "fixture-private-account-metadata"

type directoryTestStatus struct {
	Total   *int                 `json:"directory_total"`
	Error   string               `json:"directory_error"`
	Ready   []AccountView        `json:"accounts"`
	Skipped []SkippedAccountView `json:"skipped_accounts"`
}

func readDirectoryTestStatus(t *testing.T, p *Plugin) directoryTestStatus {
	t.Helper()
	res, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
	if err != nil || !res.GetHealthy() {
		t.Fatalf("read directory status: %v, %v", res, err)
	}
	raw := res.GetStatusJson()
	if strings.Contains(raw, directoryTestMetadata) {
		t.Fatal("account metadata leaked into directory status")
	}
	var status directoryTestStatus
	if err := json.Unmarshal([]byte(raw), &status); err != nil {
		t.Fatalf("decode directory status: %v", err)
	}
	return status
}

func assertDirectoryTestCounts(t *testing.T, got directoryTestStatus, total, ready, skipped int) {
	t.Helper()
	if got.Total == nil {
		t.Fatalf("missing directory count: %+v", got)
	}
	if *got.Total != total || len(got.Ready) != ready || len(got.Skipped) != skipped || got.Error != "" {
		t.Fatalf("directory counts = %d total, %d ready, %d skipped, error %q, want %d, %d, %d without an error",
			*got.Total, len(got.Ready), len(got.Skipped), got.Error, total, ready, skipped)
	}
}

func directoryTestAccounts(recovered bool) ([]*pluginv1.AccountInfo, map[int64]string) {
	const total = 50
	const ready = 6
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	pauses := []struct {
		metadata string
		reason   string
	}{
		{`"RateLimitResetAt":%q`, "账号限流"},
		{`"OverloadUntil":%q`, "账号过载"},
		{`"TempUnschedulableUntil":%q`, "账号临时异常"},
		{`"Extra":{"model_rate_limits":{"AICredits":{"rate_limit_reset_at":%q}}}`, "模型限流或 AICredits"},
	}
	accounts := make([]*pluginv1.AccountInfo, total)
	skips := make(map[int64]string)
	for i := range accounts {
		id := int64(i + 1)
		a := guardTestAccount(id)
		a.Name = fmt.Sprintf("fixture account %d", id)
		metadata := fmt.Sprintf(`{"Proxy":{"Password":%q},"Schedulable":%t`, directoryTestMetadata, id != ready)
		if id == ready {
			a.Schedulable = false
		}
		if id > ready && !recovered {
			pause := pauses[(id-ready-1)%int64(len(pauses))]
			metadata += "," + fmt.Sprintf(pause.metadata, until)
			a.Schedulable = strings.Contains(pause.reason, "AICredits")
			skips[id] = pause.reason
		}
		a.MetadataJson = []byte(metadata + "}")
		accounts[i] = a
	}
	return accounts, skips
}

func TestDirectoryReportsWhySixOfFiftyAccountsAreEligible(t *testing.T) {
	accounts, wantSkipped := directoryTestAccounts(false)
	h := &guardTestHost{accounts: accounts}
	p := guardTestPlugin(newGuardTestHostClient(t, h), guardTestConfig())
	p.refreshDirectory()
	got := readDirectoryTestStatus(t, p)
	assertDirectoryTestCounts(t, got, 50, 6, 44)
	var readyIDs []int64
	for _, ready := range got.Ready {
		readyIDs = append(readyIDs, ready.ID)
		if ready.Schedulable != (ready.ID != 6) {
			t.Errorf("unexpected scheduling switch for account %d: %+v", ready.ID, ready)
		}
	}
	if !slices.Equal(readyIDs, []int64{1, 2, 3, 4, 5, 6}) {
		t.Errorf("ready account IDs = %v", readyIDs)
	}
	for _, skipped := range got.Skipped {
		want, ok := wantSkipped[skipped.ID]
		if !ok || !strings.Contains(skipped.Reason, want) || skipped.Name != accounts[skipped.ID-1].Name {
			t.Errorf("unexpected skipped account or reason: %+v, want %q", skipped, want)
		}
		delete(wantSkipped, skipped.ID)
	}
	if len(wantSkipped) != 0 {
		t.Errorf("missing explanations for skipped accounts: %v", wantSkipped)
	}
	if calls, resolved := h.observedCalls(); !slices.Equal(calls, []string{"ListAccounts"}) || len(resolved) != 0 {
		t.Fatalf("directory status triggered unexpected HostService calls: %v, resolved %v", calls, resolved)
	}
}

type directoryTestClient struct {
	pluginv1.HostServiceClient
	unavailable bool
}

func (c *directoryTestClient) ListAccounts(ctx context.Context, req *pluginv1.ListAccountsRequest, opts ...grpc.CallOption) (*pluginv1.ListAccountsResponse, error) {
	if c.unavailable {
		return nil, errors.New("fixture: host directory unavailable")
	}
	return c.HostServiceClient.ListAccounts(ctx, req, opts...)
}

func TestDirectoryRefreshFailureClearsPreviousCounts(t *testing.T) {
	a := guardTestAccount(1)
	a.Schedulable = false
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{a}}
	client := &directoryTestClient{HostServiceClient: newGuardTestHostClient(t, h)}
	p := guardTestPlugin(client, guardTestConfig())
	p.refreshDirectory()
	assertDirectoryTestCounts(t, readDirectoryTestStatus(t, p), 1, 0, 1)

	client.unavailable = true
	p.refreshDirectory()
	got := readDirectoryTestStatus(t, p)
	if got.Total != nil || got.Ready != nil || got.Skipped != nil || got.Error == "" {
		t.Fatalf("failed refresh presented a stale or successful snapshot: %+v", got)
	}

	client.unavailable = false
	h.mu.Lock()
	h.accounts = nil
	h.mu.Unlock()
	p.refreshDirectory()
	got = readDirectoryTestStatus(t, p)
	assertDirectoryTestCounts(t, got, 0, 0, 0)
	if got.Ready == nil || got.Skipped == nil {
		t.Fatalf("successful empty directory should return empty arrays: %+v", got)
	}
}

func TestDirectoryManualAndScheduledRoundsCoverAllRecoveredAccounts(t *testing.T) {
	accounts, _ := directoryTestAccounts(false)
	h := &guardTestHost{accounts: accounts}
	c := guardTestConfig()
	c.DisableOnFailure = false
	c.AdminAPIKey = ""
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	p.runtimeID = "fixture-directory-runtime"

	var wantResolved []int64
	assertJob := func(id, source string, covered []*pluginv1.AccountInfo) {
		t.Helper()
		waitGuardIdle(t, p)
		if got := manualTestHealth(t, p); got.LastJobID != id || got.LastJobSource != source || got.LastJobStatus != "done" {
			t.Fatalf("unexpected %s detection result: %+v", source, got)
		}
		for _, a := range covered {
			wantResolved = append(wantResolved, a.Id)
		}
		if _, resolved := h.observedCalls(); !slices.Equal(resolved, wantResolved) {
			t.Fatalf("detection resolved %v, want %v", resolved, wantResolved)
		}
		checked := 0
		for _, row := range h.persisted(t).History {
			if row.RoundID == id && row.Passed {
				checked++
			}
		}
		if checked != len(covered) {
			t.Fatalf("%s detection wrote %d passed results, want %d", source, checked, len(covered))
		}
	}
	manualAll := func(requestID string, covered []*pluginv1.AccountInfo) {
		t.Helper()
		command := c
		command.ManualRequestID = requestID
		command.ManualRuntimeID = p.runtimeID
		res, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, command)})
		if err != nil || !res.GetApplied() {
			t.Fatalf("apply full detection command: %v, %v", res, err)
		}
		assertJob("manual-"+requestID, "manual", covered)
	}

	manualAll("fixture-directory-limited", accounts[:6])
	assertDirectoryTestCounts(t, readDirectoryTestStatus(t, p), 50, 6, 44)

	recovered, _ := directoryTestAccounts(true)
	h.mu.Lock()
	h.accounts = recovered
	h.mu.Unlock()
	manualAll("fixture-directory-recovered", recovered)
	assertDirectoryTestCounts(t, readDirectoryTestStatus(t, p), 50, 50, 0)

	p.tick(guardTestStart.Add(2 * time.Minute))
	due, _ := guardTickStatus(p)
	if due.IsZero() {
		t.Fatal("scheduled detection did not establish its next due time")
	}
	p.tick(due)
	assertJob(due.UTC().Format(time.RFC3339), "scheduled", recovered)
}

func TestDirectorySkipReasonsCoverUnsupportedAndUncertainAccounts(t *testing.T) {
	now := time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		change func(*pluginv1.AccountInfo)
		reason string
	}{
		{"empty", nil, "空账号"},
		{"shadow", func(a *pluginv1.AccountInfo) { a.IsShadow = true }, "shadow"},
		{"inactive", func(a *pluginv1.AccountInfo) { a.Status = "inactive" }, "active"},
		{"wrong platform", func(a *pluginv1.AccountInfo) { a.Platform = "anthropic" }, "OpenAI OAuth"},
		{"wrong type", func(a *pluginv1.AccountInfo) { a.AccountType = "apikey" }, "OpenAI OAuth"},
		{"missing metadata", func(a *pluginv1.AccountInfo) { a.Schedulable = false }, "缺少状态元数据"},
		{"malformed metadata", func(a *pluginv1.AccountInfo) { a.MetadataJson = []byte(`{"schedulable":`) }, "元数据无法解析"},
		{"conflicting aliases", func(a *pluginv1.AccountInfo) { a.MetadataJson = []byte(`{"schedulable":true,"Schedulable":false}`) }, "元数据存在冲突"},
		{"unparseable status field", func(a *pluginv1.AccountInfo) { a.MetadataJson = []byte(`{"RateLimitResetAt":"invalid"}`) }, "状态字段无法解析"},
		{"auto-paused on expiry", func(a *pluginv1.AccountInfo) {
			a.MetadataJson = []byte(`{"AutoPauseOnExpired":true,"ExpiresAt":"2026-12-01T08:00:00Z"}`)
		}, "到期自动暂停"},
		{"aggregate unavailable with switch open", func(a *pluginv1.AccountInfo) {
			a.Schedulable = false
			a.MetadataJson = []byte(`{"Schedulable":true}`)
		}, "无法确认仅停止调度"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var a *pluginv1.AccountInfo
			if tc.change != nil {
				a = guardTestAccount(1)
				tc.change(a)
			}
			eligible, _, reason := accountEligibilityReason(a, now)
			if eligible || !strings.Contains(reason, tc.reason) {
				t.Errorf("eligible = %t, reason = %q, want excluded with %q", eligible, reason, tc.reason)
			}
		})
	}
}
