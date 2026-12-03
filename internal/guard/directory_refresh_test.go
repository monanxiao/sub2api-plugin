package guard

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc"
	"iqguard/internal/config"
)

const directoryRefreshTestRuntime = "directory-runtime"

func applyDirectoryTestCommand(t *testing.T, ctx context.Context, p *Plugin, c config.Config, id, runtime string) *pluginv1.ApplyConfigResponse {
	t.Helper()
	c.RefreshRequestID, c.RefreshRuntimeID = id, runtime
	response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, c)})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

type directoryRefreshTestStatus struct {
	directoryTestStatus
	RequestID   string       `json:"directory_refresh_request_id"`
	Status      string       `json:"directory_refresh_status"`
	Loading     bool         `json:"directory_loading"`
	LastRead    string       `json:"directory_last_read"`
	LastRun     string       `json:"last_run"`
	Running     bool         `json:"running"`
	History     []Record     `json:"history"`
	Quarantined []Quarantine `json:"quarantined"`
}

func currentDirectoryRefreshTestStatus(t *testing.T, p *Plugin) directoryRefreshTestStatus {
	t.Helper()
	res, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var status directoryRefreshTestStatus
	if err := json.Unmarshal([]byte(res.GetStatusJson()), &status); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.GetStatusJson(), "directory-private-error") {
		t.Fatal("refresh exposed a host or model response detail")
	}
	return status
}

func waitDirectoryRefreshTestStatus(t *testing.T, p *Plugin, want string) directoryRefreshTestStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := currentDirectoryRefreshTestStatus(t, p)
		if status.Status == want {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("directory refresh did not reach %s: %+v", want, status)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitDirectoryRefreshSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("directory refresh did not reach the expected stage")
	}
}

type racingDirectoryRefreshHost struct {
	pluginv1.HostServiceClient
	reads                                                           atomic.Int32
	oldStarted, oldCanceled, oldRelease, freshStarted, freshRelease chan struct{}
	oldList, freshList                                              []*pluginv1.AccountInfo
}

func (h *racingDirectoryRefreshHost) ListAccounts(ctx context.Context, _ *pluginv1.ListAccountsRequest, _ ...grpc.CallOption) (*pluginv1.ListAccountsResponse, error) {
	switch h.reads.Add(1) {
	case 1:
		close(h.oldStarted)
		<-ctx.Done()
		close(h.oldCanceled)
		<-h.oldRelease
		return &pluginv1.ListAccountsResponse{Accounts: h.oldList}, nil
	case 2:
		close(h.freshStarted)
		select {
		case <-h.freshRelease:
			return &pluginv1.ListAccountsResponse{Accounts: h.freshList}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	default:
		return nil, errors.New("directory-private-error")
	}
}

func TestExplicitDirectoryRefreshSupersedesLateRead(t *testing.T) {
	oldAccount, currentAccount := guardTestAccount(41), guardTestAccount(42)
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{oldAccount}}
	client := newGuardTestHostClient(t, host)
	c := guardTestConfig()
	p := guardTestPlugin(client, c)
	initialNext := guardTestStart.Add(time.Hour)
	p.next, p.state.LastRun = initialNext, "previous-run"
	p.configured, p.runtimeID = true, directoryRefreshTestRuntime
	p.directoryRefresh = time.Now()
	var modelChecks, probes atomic.Int32
	p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		probes.Add(1)
		return "", nil
	}
	p.modelCheck = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config) (string, error) {
		modelChecks.Add(1)
		return "", errors.New("directory-private-error")
	}
	blocking := &racingDirectoryRefreshHost{
		HostServiceClient: client,
		oldStarted:        make(chan struct{}), oldCanceled: make(chan struct{}), oldRelease: make(chan struct{}),
		freshStarted: make(chan struct{}), freshRelease: make(chan struct{}),
		oldList: []*pluginv1.AccountInfo{oldAccount}, freshList: []*pluginv1.AccountInfo{currentAccount},
	}
	p.host = blocking
	var releaseOldOnce, releaseFreshOnce sync.Once
	releaseOld := func() { releaseOldOnce.Do(func() { close(blocking.oldRelease) }) }
	releaseFresh := func() { releaseFreshOnce.Do(func() { close(blocking.freshRelease) }) }
	defer releaseOld()
	defer releaseFresh()
	oldDone := make(chan struct{})
	go func() { p.refreshDirectory(); close(oldDone) }()
	waitDirectoryRefreshSignal(t, blocking.oldStarted)
	ctx := context.Background()
	if response := p.RequestDirectoryRefresh(ctx); !response.GetApplied() {
		t.Fatalf("accepted refresh was refused: %s", response.GetMessage())
	}
	waitDirectoryRefreshSignal(t, blocking.oldCanceled)
	waitDirectoryRefreshSignal(t, blocking.freshStarted)
	pending := currentDirectoryRefreshTestStatus(t, p)
	requestID := pending.RequestID
	if id, err := hex.DecodeString(requestID); err != nil || len(id) != 16 {
		t.Fatalf("refresh generated an invalid request ID: %q", requestID)
	}
	if !pending.Loading || pending.Status != "running" || pending.Rows != nil || pending.LastRead != "" {
		t.Fatalf("new request did not clear the old rows while reading: %+v", pending)
	}
	if response := p.RequestDirectoryRefresh(ctx); !response.GetApplied() {
		t.Fatalf("joining a pending refresh was refused: %s", response.GetMessage())
	}
	if state := currentDirectoryRefreshTestStatus(t, p); state.RequestID != requestID || state.Status != "running" || blocking.reads.Load() != 2 {
		t.Fatalf("concurrent refresh did not reuse the running request: %+v, reads=%d", state, blocking.reads.Load())
	}
	if response := applyDirectoryTestCommand(t, ctx, p, c, requestID, p.runtimeID); !response.GetApplied() {
		t.Fatalf("replaying a pending refresh was refused: %s", response.GetMessage())
	}
	releaseOld()
	waitDirectoryRefreshSignal(t, oldDone)
	if state := currentDirectoryRefreshTestStatus(t, p); !state.Loading || state.Status != "running" || state.Rows != nil {
		t.Fatalf("late read released or overwrote the current request: %+v", state)
	}
	releaseFresh()
	state := waitDirectoryRefreshTestStatus(t, p, "done")
	if state.Loading || state.Running || state.LastRead == "" || state.LastRun != "previous-run" || len(state.Rows) != 1 ||
		state.Rows[0].ID != currentAccount.Id || !state.Rows[0].CanCheck || state.Rows[0].State != accountNormal || state.Rows[0].SkipReason != "" {
		t.Fatalf("incorrect refreshed directory or host eligibility: %+v", state)
	}
	if response := applyDirectoryTestCommand(t, ctx, p, c, requestID, p.runtimeID); !response.GetApplied() {
		t.Fatalf("replaying a completed refresh was refused: %s", response.GetMessage())
	}
	if next, running := guardTickStatus(p); running || !next.Equal(initialNext) || !reflect.DeepEqual(p.config, c) {
		t.Fatalf("refresh changed saved settings or schedule: next=%v running=%t", next, running)
	}
	if calls, resolved := host.observedCalls(); len(calls) != 0 || len(resolved) != 0 || blocking.reads.Load() != 2 || modelChecks.Load() != 0 || probes.Load() != 0 {
		t.Fatalf("explicit and superseded directory refresh or Health did more than read the directory: calls=%v identities=%v reads=%d model checks=%d probes=%d", calls, resolved, blocking.reads.Load(), modelChecks.Load(), probes.Load())
	}
}

func TestExplicitDirectoryRefreshRejectsUnsavedSettingsAndClearsFailure(t *testing.T) {
	c := guardTestConfig()
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	client := newGuardTestHostClient(t, host)
	p := guardTestPlugin(client, c)
	p.runtimeID = directoryRefreshTestRuntime
	ctx := context.Background()
	if response := applyDirectoryTestCommand(t, ctx, p, c, "refresh-startup-fixture", "previous-runtime"); !response.GetApplied() || p.config.RefreshRequestID != "" {
		t.Fatalf("startup refresh command was not inert: %s", response.GetMessage())
	}
	if response := applyDirectoryTestCommand(t, ctx, p, c, "refresh-other-fixture", "previous-runtime"); response.GetApplied() {
		t.Fatal("another runtime's active refresh request was accepted")
	}
	changed := c
	changed.Model = "unsaved-model"
	if response := applyDirectoryTestCommand(t, ctx, p, changed, "refresh-unsaved-fixture", p.runtimeID); response.GetApplied() {
		t.Fatal("refresh accepted unsaved settings")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if response := applyDirectoryTestCommand(t, canceled, p, c, "refresh-canceled-fixture", p.runtimeID); response.GetApplied() {
		t.Fatal("a canceled request was accepted")
	}
	if calls, _ := host.observedCalls(); len(calls) != 0 {
		t.Fatalf("rejected commands called HostService: %v", calls)
	}
	p.host = &directoryTestClient{HostServiceClient: client, unavailable: true}
	if response := applyDirectoryTestCommand(t, ctx, p, c, "refresh-failing-fixture", p.runtimeID); !response.GetApplied() {
		t.Fatalf("legitimate refresh was refused: %s", response.GetMessage())
	}
	state := waitDirectoryRefreshTestStatus(t, p, "failed")
	if state.Loading || state.Rows != nil || state.Total != nil || state.Error == "" || state.LastRead != "" {
		t.Fatalf("failed refresh retained old rows or successful timestamp: %+v", state)
	}
}

func TestExplicitDirectoryRefreshPreservesDetectionRecords(t *testing.T) {
	degraded, passed, removed := guardTestAccount(41), guardTestAccount(42), guardTestAccount(43)
	degraded.Name, passed.Name, removed.Name = "original account", "passing account", "removed account"
	degradedAt := "2026-12-02T08:00:00Z"
	passedAt := "2026-12-02T08:01:00Z"
	removedAt := "2026-12-02T08:02:00Z"
	wantState := State{
		LastRun: removedAt,
		History: []Record{
			{Time: degradedAt, AccountID: degraded.Id, AccountName: degraded.Name, RoundID: "degraded-round", RoundResult: "fail"},
			{Time: passedAt, AccountID: passed.Id, AccountName: passed.Name, RoundID: "passed-round", RoundResult: "pass", Passed: true},
			{Time: removedAt, AccountID: removed.Id, AccountName: removed.Name, RoundID: "error-round", RoundResult: "error", Error: "fixture request failed"},
		},
		Quarantined: []Quarantine{
			{AccountID: degraded.Id, AccountName: degraded.Name, Time: degradedAt, Reason: "fixture stop"},
			{AccountID: removed.Id, AccountName: removed.Name, Time: removedAt, Reason: "fixture pending restore", Pending: true},
		},
		Failures: map[int64]int{degraded.Id: 3, removed.Id: 1},
	}
	host := &guardTestHost{
		accounts: []*pluginv1.AccountInfo{degraded, passed, removed},
		stored:   mustGuardJSON(t, wantState),
	}
	hostClient := newGuardTestHostClient(t, host)
	client := &directoryTestClient{HostServiceClient: hostClient}
	c := guardTestConfig()
	p := guardTestPlugin(hostClient, c)
	ctx := context.Background()
	if err := p.load(ctx); err != nil {
		t.Fatalf("load stored detection records: %v", err)
	}
	p.configured, p.runtimeID, p.host = true, directoryRefreshTestRuntime, client
	assertDirectoryTestCounts(t, readDirectoryTestStatus(t, p), 3, 3, 0)

	updated := guardTestAccount(degraded.Id)
	updated.Name, updated.Status, updated.Schedulable = "renamed account", "inactive", false
	added := guardTestAccount(44)
	added.Name = removed.Name // Results must follow account IDs even when names match.
	host.mu.Lock()
	host.accounts = []*pluginv1.AccountInfo{updated, passed, added}
	host.mu.Unlock()

	var previousRequestID string
	refresh := func(id, wantStatus string) directoryRefreshTestStatus {
		t.Helper()
		if response := p.RequestDirectoryRefresh(ctx); !response.GetApplied() {
			t.Fatalf("refresh %q was refused: %s", id, response.GetMessage())
		}
		status := waitDirectoryRefreshTestStatus(t, p, wantStatus)
		if status.RequestID == "" || status.RequestID == previousRequestID {
			t.Fatalf("refresh %q did not get a new request ID: %+v", id, status)
		}
		previousRequestID = status.RequestID
		if status.LastRun != removedAt || !reflect.DeepEqual(status.History, wantState.History) ||
			!reflect.DeepEqual(status.Quarantined, wantState.Quarantined) {
			t.Fatalf("refresh %q changed the published detection or scheduling records: %+v", id, status)
		}
		p.mu.Lock()
		gotState := p.state
		p.mu.Unlock()
		if !reflect.DeepEqual(gotState, wantState) {
			t.Fatalf("refresh %q changed in-memory detection state: %+v", id, gotState)
		}
		if stored := host.persisted(t); !reflect.DeepEqual(stored, wantState) {
			t.Fatalf("refresh %q changed saved detection state: %+v", id, stored)
		}
		return status
	}
	assertUpdatedRows := func(status directoryRefreshTestStatus) {
		t.Helper()
		assertDirectoryTestCounts(t, status.directoryTestStatus, 3, 2, 1)
		changedRow, passingRow, addedRow := status.Rows[0], status.Rows[1], status.Rows[2]
		if changedRow.ID != updated.Id || changedRow.Name != updated.Name || changedRow.State != accountPaused || changedRow.CanCheck ||
			changedRow.CheckState != accountDegraded || changedRow.LastResult != "fail" || changedRow.LastCheckedAt != degradedAt {
			t.Fatalf("updated host row lost the completed detection: %+v", changedRow)
		}
		if passingRow.ID != passed.Id || passingRow.CheckState != accountNormal || passingRow.LastResult != "pass" || passingRow.LastCheckedAt != passedAt {
			t.Fatalf("passing account lost the completed detection: %+v", passingRow)
		}
		if addedRow.ID != added.Id || addedRow.Name != removed.Name || addedRow.CheckState != accountUnchecked || addedRow.LastResult != "" || addedRow.LastCheckedAt != "" {
			t.Fatalf("new account inherited detection history from a removed account: %+v", addedRow)
		}
	}

	assertUpdatedRows(refresh("record-preservation-updated", "done"))
	client.unavailable = true
	if status := refresh("record-preservation-failed", "failed"); status.Rows != nil || status.Error == "" {
		t.Fatalf("failed refresh retained the previous account list: %+v", status)
	}
	client.unavailable = false
	assertUpdatedRows(refresh("record-preservation-recovered", "done"))
	if calls, resolved := host.observedCalls(); !reflect.DeepEqual(calls, []string{"KVGet", "ListAccounts", "ListAccounts"}) || len(resolved) != 0 {
		t.Fatalf("account refresh unexpectedly accessed detection storage or identities: calls=%v identities=%v", calls, resolved)
	}
}
