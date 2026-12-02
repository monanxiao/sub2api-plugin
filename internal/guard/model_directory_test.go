package guard

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestUnconfirmedModelBlocksManualAndScheduledDetection(t *testing.T) {
	good, unconfirmed := guardTestAccount(41), guardTestAccount(42)
	limited := guardTestAccount(43)
	limited.MetadataJson = mustGuardJSON(t, map[string]any{"RateLimitResetAt": time.Now().Add(time.Hour)})
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{good, unconfirmed, limited}}
	c := guardTestConfig()
	c.DisableOnFailure = false
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	p.modelConfirmations = nil
	p.runtimeID = "model-confirmation-runtime"
	var catalogCalls atomic.Int32
	var allowAll atomic.Bool
	p.modelCheck = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config) (string, error) {
		catalogCalls.Add(1)
		if identity.AccountId != good.Id && !allowAll.Load() {
			return "", errors.New("model response included test-only-secret")
		}
		return cfg.Model, nil
	}
	var probed []int64
	p.probe = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		probed = append(probed, identity.AccountId)
		return q.Answer, nil
	}

	selected := c
	selected.ManualAccountIDs = []int64{unconfirmed.Id}
	selected.ManualRequestID, selected.ManualRuntimeID = "unconfirmed", p.runtimeID
	pending := readDirectoryTestStatus(t, p).Rows[1]
	if pending.CanCheck || pending.State != accountModelUnavailable || pending.SkipReason != modelPendingReason {
		t.Fatalf("expected a disabled pending row before preflight, got %+v", pending)
	}
	if got, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, selected)}); err != nil || got.GetApplied() || !strings.Contains(got.GetMessage(), "#42") {
		t.Fatalf("manual RPC accepted an unconfirmed account: %v, %v", got, err)
	}
	p.refreshDirectory()
	beforeCalls, beforeResolved := host.observedCalls()
	rows := readDirectoryTestStatus(t, p).Rows
	afterCalls, afterResolved := host.observedCalls()
	if !reflect.DeepEqual(beforeCalls, afterCalls) || !reflect.DeepEqual(beforeResolved, afterResolved) || catalogCalls.Load() != 2 || len(probed) != 0 {
		t.Fatalf("expected only eligible catalog queries at refresh and no Health I/O: before=%v after=%v catalog=%d probes=%v", beforeCalls, afterCalls, catalogCalls.Load(), probed)
	}
	if !rows[0].CanCheck || rows[0].State != accountNormal || rows[0].CheckState != accountUnchecked || rows[1].CanCheck || rows[1].State != accountModelUnavailable || rows[1].SkipReason != modelUnavailableReason || rows[2].CanCheck || rows[2].State != accountRateLimited {
		t.Fatalf("unexpected directory model states %+v", rows)
	}
	status, _ := p.Health(context.Background(), &pluginv1.HealthRequest{})
	if strings.Contains(status.GetStatusJson(), "test-only-secret") {
		t.Fatal("health leaked a model response detail")
	}
	if got, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, selected)}); err != nil || got.GetApplied() || !strings.Contains(got.GetMessage(), "#42") {
		t.Fatalf("manual RPC accepted a model failure: %v, %v", got, err)
	}

	all := c
	all.ManualRequestID, all.ManualRuntimeID = "all-confirmed", p.runtimeID
	if got, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, all)}); err != nil || !got.GetApplied() {
		t.Fatalf("start manual bulk detection: %v, %v", got, err)
	}
	waitGuardIdle(t, p)
	due := guardTestStart.Add(5 * time.Minute)
	p.next = due
	p.tick(due)
	waitGuardIdle(t, p)
	if !reflect.DeepEqual(probed, []int64{good.Id, good.Id}) || catalogCalls.Load() != 4 {
		t.Fatalf("bulk/scheduled detection called an unconfirmed account: probes=%v catalogs=%d", probed, catalogCalls.Load())
	}
	allowAll.Store(true)
	p.refreshDirectory()
	if a := readDirectoryTestStatus(t, p).Rows[1]; !a.CanCheck || a.State != accountNormal {
		t.Fatalf("restored model availability did not enable detection: %+v", a)
	}
}

func TestModelConfigurationCancelsPreviousConfirmation(t *testing.T) {
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	c := guardTestConfig()
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	oldStarted := make(chan struct{})
	oldCanceled := make(chan struct{})
	newStarted := make(chan struct{})
	newRelease := make(chan struct{})
	var signalNewStart sync.Once
	t.Cleanup(func() {
		p.mu.Lock()
		p.resetModelDirectoryLocked()
		p.mu.Unlock()
	})
	p.modelCheck = func(ctx context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config) (string, error) {
		if cfg.Model == c.Model {
			close(oldStarted)
			<-ctx.Done()
			close(oldCanceled)
			return cfg.Model, nil // A canceled callback must not certify this model.
		}
		signalNewStart.Do(func() { close(newStarted) })
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-newRelease:
			return cfg.Model, nil
		}
	}
	oldDone := make(chan struct{})
	go func() { p.refreshDirectory(); close(oldDone) }()
	waitSignal := func(signal <-chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(3 * time.Second):
			t.Fatal("directory model confirmation did not reach expected stage")
		}
	}
	waitSignal(oldStarted)
	if a := readDirectoryTestStatus(t, p).Rows[0]; !a.CanCheck {
		t.Fatalf("fixture lost positive confirmation for the current model: %+v", a)
	}
	newConfig := c
	newConfig.Model = "fixture-different-model"
	apply := func(cfg config.Config) {
		t.Helper()
		res, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, cfg)})
		if err != nil || !res.GetApplied() {
			t.Fatalf("save model configuration: %v, %v", res, err)
		}
	}
	apply(c)
	select {
	case <-oldCanceled:
		t.Fatal("a save of the same model canceled the current confirmation")
	default:
	}
	apply(newConfig)
	waitSignal(oldCanceled)
	waitSignal(oldDone)
	if a := readDirectoryTestStatus(t, p).Rows[0]; a.CanCheck || a.State != accountModelUnavailable {
		t.Fatalf("previous model confirmation remained usable: %+v", a)
	}
	// If the replacement request raced with cancellation, the recurring refresh
	// starts it on the next tick. Drive that refresh explicitly in this fixture.
	go p.refreshDirectory()
	waitSignal(newStarted)
	close(newRelease)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a := readDirectoryTestStatus(t, p).Rows[0]; a.CanCheck && a.State == accountNormal {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("replacement model did not become ready")
}

func TestDelayedDirectoryResponseCannotReplaceNewerEligibility(t *testing.T) {
	active := guardTestAccount(42)
	limited := guardTestAccount(active.Id)
	limited.MetadataJson = mustGuardJSON(t, map[string]any{"RateLimitResetAt": time.Now().Add(time.Hour)})
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{active}}
	p := guardTestPlugin(newGuardTestHostClient(t, host), guardTestConfig())
	p.mu.Lock()
	p.applyDirectoryLocked(2, &pluginv1.ListAccountsResponse{Accounts: []*pluginv1.AccountInfo{limited}}, nil)
	p.applyDirectoryLocked(1, &pluginv1.ListAccountsResponse{Accounts: []*pluginv1.AccountInfo{active}}, nil)
	p.applyDirectoryLocked(1, nil, errors.New("delayed earlier failed query"))
	p.mu.Unlock()
	got := readDirectoryTestStatus(t, p)
	if len(got.Rows) != 1 || got.Rows[0].CanCheck || got.Rows[0].State != accountRateLimited {
		t.Fatalf("delayed directory response overwritten a newer account state: %+v", got.Rows)
	}
}
