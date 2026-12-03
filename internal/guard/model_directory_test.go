package guard

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestModelAvailabilityIsCheckedWhenDetectionRuns(t *testing.T) {
	good, unconfirmed := guardTestAccount(41), guardTestAccount(42)
	limited := guardTestAccount(43)
	limited.MetadataJson = mustGuardJSON(t, map[string]any{"RateLimitResetAt": time.Now().Add(time.Hour)})
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{good, unconfirmed, limited}}
	c := guardTestConfig()
	c.DisableOnFailure = false
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	p.runtimeID = "model-confirmation-runtime"
	var checked, probed []int64
	allowAll := false
	p.modelCheck = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config) (string, error) {
		checked = append(checked, identity.AccountId)
		if identity.AccountId == unconfirmed.Id && !allowAll {
			return "", errors.New("fixture model is unavailable")
		}
		return cfg.Model, nil
	}
	p.probe = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		probed = append(probed, identity.AccountId)
		return q.Answer, nil
	}
	applyManual := func(id string, targets ...int64) {
		t.Helper()
		command := c
		command.ManualAccountIDs = targets
		command.ManualRequestID, command.ManualRuntimeID = id, p.runtimeID
		response, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, command)})
		if err != nil || !response.GetApplied() {
			t.Fatalf("start manual detection: %v, %v", response, err)
		}
		waitGuardIdle(t, p)
	}
	assertOperations := func(wantChecked, wantProbed []int64) {
		t.Helper()
		if !reflect.DeepEqual(checked, wantChecked) || !reflect.DeepEqual(probed, wantProbed) {
			t.Fatalf("detection operations: checked=%v probed=%v, want checked=%v probed=%v", checked, probed, wantChecked, wantProbed)
		}
	}

	p.refreshDirectory()
	rows := readDirectoryTestStatus(t, p).Rows
	if len(rows) != 3 || !rows[0].CanCheck || !rows[1].CanCheck || rows[1].State != accountNormal || rows[1].CheckState != accountUnchecked || rows[2].CanCheck || rows[2].State != accountRateLimited {
		t.Fatalf("unexpected host directory states: %+v", rows)
	}
	assertOperations(nil, nil)

	applyManual("without-model-confirmation", unconfirmed.Id)
	assertOperations([]int64{unconfirmed.Id}, nil)
	row := readDirectoryTestStatus(t, p).Rows[1]
	if !row.CanCheck || row.State != accountNormal || row.CheckState != accountCheckSkipped || row.LastResult != "skipped" {
		t.Fatalf("model unavailability should be recorded as a skipped detection: %+v", row)
	}

	applyManual("all-eligible")
	assertOperations([]int64{unconfirmed.Id, good.Id, unconfirmed.Id}, []int64{good.Id})
	allowAll = true
	due := guardTestStart.Add(5 * time.Minute)
	p.mu.Lock()
	p.next = due
	p.mu.Unlock()
	p.tick(due)
	waitGuardIdle(t, p)
	assertOperations([]int64{unconfirmed.Id, good.Id, unconfirmed.Id, good.Id, unconfirmed.Id}, []int64{good.Id, good.Id, unconfirmed.Id})
	row = readDirectoryTestStatus(t, p).Rows[1]
	if !row.CanCheck || row.State != accountNormal || row.CheckState != accountNormal || row.LastResult != "pass" {
		t.Fatalf("a later round did not retry the account with the recovered model: %+v", row)
	}
}

func TestDirectoryReadIsReplacedWhenSettingsChange(t *testing.T) {
	for _, setting := range []string{"model", "connection"} {
		t.Run(setting, func(t *testing.T) {
			oldAccount, currentAccount := guardTestAccount(41), guardTestAccount(42)
			host := &guardTestHost{accounts: []*pluginv1.AccountInfo{oldAccount}}
			client := newGuardTestHostClient(t, host)
			c := guardTestConfig()
			p := guardTestPlugin(client, c)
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

			apply := func(cfg config.Config) {
				t.Helper()
				response, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, cfg)})
				if err != nil || !response.GetApplied() {
					t.Fatalf("save configuration: %v, %v", response, err)
				}
			}
			apply(c)
			select {
			case <-blocking.oldCanceled:
				t.Fatal("saving unchanged settings canceled the directory read")
			default:
			}
			changed := c
			if setting == "model" {
				changed.Model = "fixture-different-model"
			} else {
				changed.AdminBaseURL = "http://127.0.0.1:8123"
			}
			apply(changed)
			waitDirectoryRefreshSignal(t, blocking.oldCanceled)
			waitDirectoryRefreshSignal(t, blocking.freshStarted)
			releaseFresh()
			deadline := time.Now().Add(3 * time.Second)
			for {
				rows := readDirectoryTestStatus(t, p).Rows
				if len(rows) == 1 && rows[0].ID == currentAccount.Id && rows[0].CanCheck {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("replacement directory was not applied: %+v", rows)
				}
				time.Sleep(time.Millisecond)
			}
			releaseOld()
			waitDirectoryRefreshSignal(t, oldDone)
			if rows := readDirectoryTestStatus(t, p).Rows; len(rows) != 1 || rows[0].ID != currentAccount.Id || !rows[0].CanCheck {
				t.Fatalf("old directory response replaced the new directory: %+v", rows)
			}
		})
	}
}

func TestDelayedDirectoryResponseCannotReplaceNewerEligibility(t *testing.T) {
	active := guardTestAccount(42)
	limited := guardTestAccount(active.Id)
	limited.MetadataJson = mustGuardJSON(t, map[string]any{"RateLimitResetAt": time.Now().Add(time.Hour)})
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{active}}
	p := guardTestPlugin(newGuardTestHostClient(t, host), guardTestConfig())
	p.mu.Lock()
	p.applyDirectoryLocked(2, &directorySnapshot{Accounts: []*pluginv1.AccountInfo{limited}}, nil)
	p.applyDirectoryLocked(1, &directorySnapshot{Accounts: []*pluginv1.AccountInfo{active}}, nil)
	p.applyDirectoryLocked(1, nil, errors.New("delayed earlier failed query"))
	p.mu.Unlock()
	got := readDirectoryTestStatus(t, p)
	if len(got.Rows) != 1 || got.Rows[0].CanCheck || got.Rows[0].State != accountRateLimited {
		t.Fatalf("delayed directory response overwritten a newer account state: %+v", got.Rows)
	}
}
