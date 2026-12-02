package guard

import (
	"context"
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
	RequestID string `json:"directory_refresh_request_id"`
	Status    string `json:"directory_refresh_status"`
	Loading   bool   `json:"directory_loading"`
	LastRead  string `json:"directory_last_read"`
	LastRun   string `json:"last_run"`
	Running   bool   `json:"running"`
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
	var probes atomic.Int32
	p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		probes.Add(1)
		return "", nil
	}
	p.modelCheck = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config) (string, error) {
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
	const requestID = "refresh-owner-fixture"
	if response := applyDirectoryTestCommand(t, ctx, p, c, requestID, p.runtimeID); !response.GetApplied() {
		t.Fatalf("accepted refresh was refused: %s", response.GetMessage())
	}
	waitDirectoryRefreshSignal(t, blocking.oldCanceled)
	waitDirectoryRefreshSignal(t, blocking.freshStarted)
	if state := currentDirectoryRefreshTestStatus(t, p); state.RequestID != requestID || !state.Loading || state.Status != "running" || state.Rows != nil || state.LastRead != "" {
		t.Fatalf("new request did not clear the old rows while reading: %+v", state)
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
		state.Rows[0].ID != currentAccount.Id || state.Rows[0].CanCheck || state.Rows[0].SkipReason != modelUnavailableReason {
		t.Fatalf("incorrect refreshed directory or model eligibility: %+v", state)
	}
	if response := applyDirectoryTestCommand(t, ctx, p, c, requestID, p.runtimeID); !response.GetApplied() {
		t.Fatalf("replaying a completed refresh was refused: %s", response.GetMessage())
	}
	if next, running := guardTickStatus(p); running || !next.Equal(initialNext) || !reflect.DeepEqual(p.config, c) {
		t.Fatalf("refresh changed saved settings or schedule: next=%v running=%t", next, running)
	}
	if calls, resolved := host.observedCalls(); !reflect.DeepEqual(calls, []string{"ResolveOutboundIdentity"}) || !reflect.DeepEqual(resolved, []int64{currentAccount.Id}) || blocking.reads.Load() != 2 || probes.Load() != 0 {
		t.Fatalf("unexpected HostService calls during refresh: %v identities=%v reads=%d probes=%d", calls, resolved, blocking.reads.Load(), probes.Load())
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
