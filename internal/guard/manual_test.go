package guard

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

type manualTestStatus struct {
	RuntimeID     string      `json:"runtime_id"`
	ManualJobs    []ManualJob `json:"manual_jobs"`
	JobID         string      `json:"job_id"`
	CurrentJobID  string      `json:"current_job_id"`
	LastJobID     string      `json:"last_job_id"`
	LastJobSource string      `json:"last_job_source"`
	LastJobStatus string      `json:"last_job_status"`
	LastError     string      `json:"last_error"`
	RunSource     string      `json:"run_source"`
	Running       bool        `json:"running"`
}

func decodeManualTestStatus(t *testing.T, data string) manualTestStatus {
	t.Helper()
	var s manualTestStatus
	if err := json.Unmarshal([]byte(data), &s); err != nil {
		t.Fatalf("decode job status: %v", err)
	}
	return s
}

func acceptManualTestJob(t *testing.T, p *Plugin, ctx context.Context, c config.Config) string {
	t.Helper()
	request := &pluginv1.TestConfigRequest{ConfigJson: mustGuardJSON(t, c)}
	r, err := p.TestConfig(ctx, request)
	if err != nil || !r.GetSuccess() {
		t.Fatalf("start manual detection: %v, %v", r, err)
	}
	s := decodeManualTestStatus(t, r.GetStatusJson())
	if !strings.HasPrefix(s.JobID, "manual-") || s.CurrentJobID != s.JobID || !s.Running || s.RunSource != "manual" {
		t.Fatalf("invalid manual job acknowledgement: %+v", s)
	}
	return s.JobID
}

func manualTestHealth(t *testing.T, p *Plugin) manualTestStatus {
	t.Helper()
	r, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
	if err != nil || !r.GetHealthy() {
		t.Fatalf("read job health: %v, %v", r, err)
	}
	return decodeManualTestStatus(t, r.GetStatusJson())
}

func receiveManualTestSignal[T any](t *testing.T, signal <-chan T) T {
	t.Helper()
	select {
	case value := <-signal:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the detection task")
		var empty T
		return empty
	}
}

func TestManualStartsImmediatelyWithoutMovingScheduleOrDependingOnRPC(t *testing.T) {
	stopped := guardTestAccount(42)
	stopped.Schedulable = false
	stopped.MetadataJson = []byte(`{"Schedulable":false}`)
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(41), stopped, guardTestAccount(43)}}
	admin, adminURL := newGuardTestAdmin(t, stopped.Id, nil)
	c := guardTestConfig()
	c.Enabled = false
	c.DisableOnFailure = false
	c.AdminBaseURL = adminURL
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	p.started = time.Now()
	next := time.Now().Add(time.Hour)
	p.next = next
	const previousWindow = "2026-11-29T07:00:00Z"
	p.state.LastWindow = previousWindow

	entered := make(chan struct{})
	release := make(chan struct{}, 1)
	t.Cleanup(func() { close(release) })
	p.probe = func(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		if identity.AccountId == 41 {
			close(entered)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-release:
				if err := ctx.Err(); err != nil {
					return "", err
				}
			}
		}
		return q.Answer, nil
	}
	rpcCtx, cancelRPC := context.WithCancel(context.Background())
	defer cancelRPC()
	jobID := acceptManualTestJob(t, p, rpcCtx, c)
	receiveManualTestSignal(t, entered)
	cancelRPC()
	if s := manualTestHealth(t, p); s.CurrentJobID != jobID || s.LastJobStatus != "running" || !s.Running {
		t.Fatalf("live status lost the manual job after its RPC ended: %+v", s)
	}
	release <- struct{}{}
	waitGuardIdle(t, p)

	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{41, 42, 43}) {
		t.Fatalf("manual round did not cover exactly the eligible accounts: %v", resolved)
	}
	if requests := admin.observedRequests(); len(requests) != 0 {
		t.Fatalf("detection with automatic scheduling changes disabled reached management API: %v", requests)
	}
	if s := manualTestHealth(t, p); s.LastJobID != jobID || s.LastJobSource != "manual" || s.LastJobStatus != "done" || s.CurrentJobID != "" || s.Running {
		t.Fatalf("unexpected finished job status: %+v", s)
	}
	s := h.persisted(t)
	if s.LastJobID != jobID || s.LastJobSource != "manual" || s.LastJobStatus != "done" || len(s.History) != 3 {
		t.Fatalf("manual job result was not persisted: %+v", s)
	}
	for _, record := range s.History {
		if !record.Passed || record.RoundID != jobID {
			t.Fatalf("wrong or canceled result after ending the RPC: %+v", record)
		}
	}
	if got, _ := guardTickStatus(p); !got.Equal(next) || s.LastWindow != previousWindow {
		t.Fatalf("manual round moved scheduled cursor: Next=%s, LastWindow=%s", got, s.LastWindow)
	}
}

func TestManualAndScheduledDetectionShareOneJobGate(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	c := guardTestConfig()
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	due := time.Date(2026, time.November, 29, 7, 5, 0, 0, time.UTC)
	p.next = due
	probeEntered := make(chan struct{}, 8)
	release := make(chan struct{}, 8)
	t.Cleanup(func() { close(release) })
	p.probe = func(ctx context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		probeEntered <- struct{}{}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return q.Answer, nil
		}
	}
	request := &pluginv1.TestConfigRequest{ConfigJson: mustGuardJSON(t, c)}
	type result struct {
		res *pluginv1.TestConfigResponse
		err error
	}
	const attempts = 8
	responses := make(chan result, attempts)
	start := make(chan struct{})
	for i := 0; i < attempts; i++ {
		go func() {
			<-start
			res, err := p.TestConfig(context.Background(), request)
			responses <- result{res, err}
		}()
	}
	close(start)
	var manualJob string
	var activeIDs []string
	for i := 0; i < attempts; i++ {
		result := receiveManualTestSignal(t, responses)
		if result.err != nil {
			t.Fatal(result.err)
		}
		s := decodeManualTestStatus(t, result.res.GetStatusJson())
		if result.res.GetSuccess() {
			if manualJob != "" || s.JobID == "" || s.JobID != s.CurrentJobID {
				t.Fatalf("more than one manual job submitted or an invalid job ID: %+v", s)
			}
			manualJob = s.JobID
		} else {
			if !strings.Contains(result.res.GetMessage(), "已有检测任务") {
				t.Fatalf("manual request was not refused as busy: %v", result.res)
			}
			activeIDs = append(activeIDs, s.CurrentJobID)
		}
	}
	if manualJob == "" || len(activeIDs) != attempts-1 {
		t.Fatalf("expected one accepted manual job, got accepted=%s rejected=%v", manualJob, activeIDs)
	}
	for _, id := range activeIDs {
		if id != manualJob {
			t.Fatalf("competing job reported a different active job ID: %s, want %s", id, manualJob)
		}
	}
	receiveManualTestSignal(t, probeEntered)
	p.tick(due)
	if next, running := guardTickStatus(p); !next.Equal(due) || !running {
		t.Fatalf("scheduled tick consumed its window during the manual run: next=%s, running=%t", next, running)
	}
	release <- struct{}{}
	waitGuardIdle(t, p)

	p.tick(due.Add(time.Second))
	receiveManualTestSignal(t, probeEntered)
	busy, err := p.TestConfig(context.Background(), request)
	if err != nil || busy.GetSuccess() || !strings.Contains(busy.GetMessage(), "已有检测任务") {
		t.Fatalf("manual request was not blocked by the scheduled job: %v, %v", busy, err)
	}
	s := manualTestHealth(t, p)
	if s.RunSource != "scheduled" || s.CurrentJobID != due.Format(time.RFC3339) {
		t.Fatalf("expected scheduled job with its due-window ID: %+v", s)
	}
	release <- struct{}{}
	waitGuardIdle(t, p)
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{42, 42}) {
		t.Fatalf("job gate allowed unexpected probes: %v", resolved)
	}
}

func TestManualReportsAndPersistsJobFailure(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}, failKVSetAt: 1}
	c := guardTestConfig()
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	id := acceptManualTestJob(t, p, context.Background(), c)
	waitGuardIdle(t, p)
	if s := manualTestHealth(t, p); s.LastJobID != id || s.LastJobSource != "manual" || s.LastJobStatus != "error" || !strings.Contains(s.LastError, "保存巡检状态失败") {
		t.Fatalf("manual job failure was not reported: %+v", s)
	}
	if s := h.persisted(t); s.LastJobID != id || s.LastJobStatus != "error" || len(s.History) != 0 {
		t.Fatalf("manual job failure was not saved: %+v", s)
	}
	if calls, _ := h.observedCalls(); !reflect.DeepEqual(calls, []string{"KVSet", "KVSet"}) {
		t.Fatalf("job continued after initial persistence failed: %v", calls)
	}
}

func TestApplyConfigCancelsManualJob(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	admin, adminURL := newGuardTestAdmin(t, 42, nil)
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	entered := make(chan struct{})
	probeErr := make(chan error, 1)
	p.probe = func(ctx context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, _ config.Question) (string, error) {
		close(entered)
		<-ctx.Done()
		probeErr <- ctx.Err()
		return "wrong", nil
	}
	id := acceptManualTestJob(t, p, context.Background(), c)
	receiveManualTestSignal(t, entered)
	c.Model = "changed-model"
	applied, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, c)})
	if err != nil || !applied.GetApplied() {
		t.Fatalf("apply new model: %v, %v", applied, err)
	}
	if err := receiveManualTestSignal(t, probeErr); err != context.Canceled {
		t.Fatalf("manual job context did not cancel: %v", err)
	}
	waitGuardIdle(t, p)
	if s := manualTestHealth(t, p); s.LastJobID != id || s.LastJobStatus != "error" || s.Running {
		t.Fatalf("manual cancellation was not reported: %+v", s)
	}
	if requests := admin.observedRequests(); len(requests) != 0 {
		t.Fatalf("canceled manual job attempted to stop an account: %v", requests)
	}
}

func TestManualRefusesMissingHostOrAdminKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ready   bool
		key     string
		message string
	}{
		{name: "initialization is incomplete", key: guardTestAdminKey, message: "HostService 未就绪"},
		{name: "automatic stop is enabled without key", ready: true, message: "管理密钥"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &guardTestHost{}
			c := guardTestConfig()
			c.Enabled = false
			c.AdminAPIKey = tc.key
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			p.loaded = tc.ready
			r, err := p.TestConfig(context.Background(), &pluginv1.TestConfigRequest{ConfigJson: mustGuardJSON(t, c)})
			if err != nil || r.GetSuccess() || !strings.Contains(r.GetMessage(), tc.message) {
				t.Fatalf("invalid manual run was not refused clearly: %v, %v", r, err)
			}
			if s := manualTestHealth(t, p); s.Running || s.CurrentJobID != "" || s.LastJobID != "" {
				t.Fatalf("invalid request created a job: %+v", s)
			}
			if calls, _ := h.observedCalls(); len(calls) != 0 {
				t.Fatalf("invalid request reached HostService: %v", calls)
			}
		})
	}
}

func TestManualAccountSelectionDoesNotRestrictScheduledRounds(t *testing.T) {
	stopped := guardTestAccount(43)
	stopped.Schedulable = false
	stopped.MetadataJson = []byte(`{"Schedulable":false}`)
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(41), guardTestAccount(42), stopped}}
	c := guardTestConfig()
	c.DisableOnFailure = false
	c.ManualAccountIDs = []int64{stopped.Id}
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	due := time.Date(2026, time.November, 29, 7, 5, 0, 0, time.UTC)
	p.next = due
	manualID := acceptManualTestJob(t, p, context.Background(), c)
	waitGuardIdle(t, p)
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{43}) {
		t.Fatalf("manual job did not limit probes to the selected account: %v", resolved)
	}
	if saved := h.persisted(t); saved.LastJobStatus != "done" || len(saved.History) != 1 || saved.History[0].RoundID != manualID || saved.History[0].AccountID != 43 {
		t.Fatalf("manual result did not identify the selected account: %+v", saved)
	}

	p.tick(due)
	waitGuardIdle(t, p)
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{43, 41, 42, 43}) {
		t.Fatalf("scheduled job did not probe all eligible accounts: %v", resolved)
	}
	if saved := h.persisted(t); saved.LastWindow != due.Format(time.RFC3339) || saved.LastJobSource != "scheduled" || len(saved.History) != 4 {
		t.Fatalf("scheduled outcome was not saved separately: %+v", saved)
	}
}

func TestManualAndScheduledFullRoundsSkipUnhealthyAccountsUntilCooldownEnds(t *testing.T) {
	stopped := guardTestAccount(42)
	stopped.Schedulable = false
	stopped.MetadataJson = []byte(`{"Schedulable":false}`)
	limited := guardTestAccount(43)
	limited.Schedulable = false
	limited.MetadataJson = mustGuardJSON(t, map[string]any{"Schedulable": false, "RateLimitResetAt": time.Now().Add(time.Hour)})
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(41), stopped, limited}}
	c := guardTestConfig()
	c.DisableOnFailure = false
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	p.runtimeID = "fixture-health-filter"
	due := guardTestStart.Add(5 * time.Minute)
	p.next = due

	// The UI submits a full manual round with no account IDs.
	manual := c
	manual.ManualRequestID = "fixture-health-all"
	manual.ManualRuntimeID = p.runtimeID
	res, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, manual)})
	if err != nil || !res.GetApplied() {
		t.Fatalf("start full manual round: %v, %v", res, err)
	}
	waitGuardIdle(t, p)
	p.tick(due)
	waitGuardIdle(t, p)
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{41, 42, 41, 42}) {
		t.Fatalf("manual and scheduled rounds did not use the same eligibility: %v", resolved)
	}
	if saved := h.persisted(t); len(saved.History) != 4 || saved.LastJobSource != "scheduled" || saved.LastJobStatus != "done" {
		t.Fatalf("unexpected full-round result while cooldown is active: %+v", saved)
	}

	// The switch stays closed, but the cooldown is over by the next round.
	recovered := guardTestAccount(limited.Id)
	recovered.Schedulable = false
	recovered.MetadataJson = mustGuardJSON(t, map[string]any{"Schedulable": false, "RateLimitResetAt": time.Now().Add(-time.Hour)})
	h.mu.Lock()
	h.accounts = []*pluginv1.AccountInfo{guardTestAccount(41), stopped, recovered}
	h.mu.Unlock()
	seedGuardTestModelConfirmations(p)
	next, _ := guardTickStatus(p)
	p.tick(next)
	waitGuardIdle(t, p)
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{41, 42, 41, 42, 41, 42, 43}) {
		t.Fatalf("next round did not reconsider the recovered account: %v", resolved)
	}
	if saved := h.persisted(t); len(saved.History) != 7 || saved.History[6].AccountID != limited.Id || !saved.History[6].Passed {
		t.Fatalf("recovered account did not receive a detection result: %+v", saved)
	}
}

func TestManualSelectionRejectsUnavailableAccountsBeforeStarting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		targets []int64
		message string
		limited bool
	}{
		{name: "unknown", targets: []int64{99}, message: "#99"},
		{name: "inactive", targets: []int64{43}, message: "#43"},
		{name: "active but temporarily limited", targets: []int64{43}, message: "#43", limited: true},
		{name: "stale selection mixed with active account", targets: []int64{42, 43}, message: "#43"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unavailable := guardTestAccount(43)
			if tc.limited {
				unavailable.Schedulable = false
				unavailable.MetadataJson = []byte(`{"Schedulable":true}`)
			} else {
				unavailable.Status = "inactive"
			}
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42), unavailable}}
			c := guardTestConfig()
			c.ManualAccountIDs = tc.targets
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			request := &pluginv1.TestConfigRequest{ConfigJson: mustGuardJSON(t, c)}
			r, err := p.TestConfig(context.Background(), request)
			if err != nil || r.GetSuccess() || !strings.Contains(r.GetMessage(), tc.message) || !strings.Contains(r.GetMessage(), "未启动立即检测") {
				t.Fatalf("invalid selection did not identify the unavailable account: %v, %v", r, err)
			}
			if s := manualTestHealth(t, p); s.Running || s.CurrentJobID != "" || s.LastJobID != "" {
				t.Fatalf("an unavailable selection created a job: %+v", s)
			}
			if calls, resolved := h.observedCalls(); !reflect.DeepEqual(calls, []string{"ListAccounts"}) || len(resolved) != 0 {
				t.Fatalf("unavailable selection proceeded beyond inspection: calls=%v, resolved=%v", calls, resolved)
			}
		})
	}
}

func TestManualWorkerRechecksEligibilityAfterAccountSelection(t *testing.T) {
	inactive := guardTestAccount(43)
	inactive.Status = "inactive"
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(41), guardTestAccount(42), inactive}}
	c := guardTestConfig()
	c.ManualAccountIDs = []int64{42, 43}
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	// A selected account can become inactive between the preflight lookup and the worker lookup.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.run(ctx, c, "manual-directory-changed"); err == nil || !strings.Contains(err.Error(), "#43") {
		t.Fatalf("stale selection did not stop the whole round: %v", err)
	}
	if _, resolved := h.observedCalls(); len(resolved) != 0 {
		t.Fatalf("worker probed accounts after a selected target became unavailable: %v", resolved)
	}
	if saved := h.persisted(t); len(saved.History) != 0 {
		t.Fatalf("worker wrote question results for rejected targets: %+v", saved.History)
	}
}

func TestChangingOnlyManualAccountSelectionPreservesCurrentJobAndSchedule(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(41), guardTestAccount(42)}}
	c := guardTestConfig()
	c.ManualAccountIDs = []int64{42}
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	next := time.Now().Add(time.Hour)
	p.next = next
	entered := make(chan context.Context, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	p.probe = func(ctx context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		entered <- ctx
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return q.Answer, nil
		}
	}
	id := acceptManualTestJob(t, p, context.Background(), c)
	probeCtx := receiveManualTestSignal(t, entered)
	c.ManualAccountIDs = []int64{41}
	r, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, c)})
	if err != nil || !r.GetApplied() {
		t.Fatalf("save manual selection: %v, %v", r, err)
	}
	if err := probeCtx.Err(); err != nil {
		t.Fatalf("updating manual selection canceled an already-running probe: %v", err)
	}
	if got, running := guardTickStatus(p); !got.Equal(next) || !running {
		t.Fatalf("updating a manual selection affected the active job or scheduled cursor: next=%s, running=%t", got, running)
	}
	if s := manualTestHealth(t, p); s.CurrentJobID != id {
		t.Fatalf("new account selection replaced the active job: %+v", s)
	}
	// Allow the current probe to finish before the fixture shuts down.
	select {
	case release <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("manual probe ended before it could be released")
	}
	waitGuardIdle(t, p)
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{42}) {
		t.Fatalf("new selection changed an already-running job: %v", resolved)
	}
}

func TestApplyConfigStartsManualJobForTheSubmittedTargetsExactlyOnce(t *testing.T) {
	const runtimeID = "test-runtime"
	const requestID = "fixture-001"
	const jobID = "manual-" + requestID
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(41), guardTestAccount(42)}}
	client := newGuardTestHostClient(t, h)
	c := guardTestConfig()
	p := guardTestPlugin(client, c)
	p.runtimeID = runtimeID
	next := time.Now().Add(time.Hour)
	p.next = next
	probeEntered := make(chan int64, 2)
	release := make(chan struct{}, 1)
	t.Cleanup(func() { close(release) })
	p.probe = func(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		probeEntered <- identity.AccountId
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return q.Answer, nil
		}
	}
	commandConfig := c
	commandConfig.ManualAccountIDs = []int64{42}
	commandConfig.ManualRequestID = requestID
	commandConfig.ManualRuntimeID = runtimeID
	commandJSON := mustGuardJSON(t, commandConfig)
	command := &pluginv1.ApplyConfigRequest{ConfigJson: commandJSON}
	applied, err := p.ApplyConfig(context.Background(), command)
	if err != nil || !applied.GetApplied() || !strings.Contains(applied.GetMessage(), "任务已提交") {
		t.Fatalf("submit manual request: %v, %v", applied, err)
	}
	if id := receiveManualTestSignal(t, probeEntered); id != 42 {
		t.Fatalf("manual command targeted the wrong account: %d", id)
	}

	competingConfig := commandConfig
	competingConfig.ManualRequestID = "fixture-002"
	competingConfig.ManualAccountIDs = []int64{41}
	competing := &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, competingConfig)}
	r, err := p.ApplyConfig(context.Background(), competing)
	if err != nil || r.GetApplied() || !strings.Contains(r.GetMessage(), "已有检测任务") {
		t.Fatalf("second manual request was not refused as busy: %v, %v", r, err)
	}

	ordinaryConfig := c
	ordinaryConfig.ManualAccountIDs = []int64{41}
	ordinaryJSON := mustGuardJSON(t, ordinaryConfig)
	if r, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: ordinaryJSON}); err != nil || !r.GetApplied() {
		t.Fatalf("save a different account selection for a future job: %v, %v", r, err)
	}
	if s := manualTestHealth(t, p); s.RuntimeID != runtimeID || s.CurrentJobID != jobID || !s.Running || !reflect.DeepEqual(s.ManualJobs, []ManualJob{{JobID: jobID, Status: "running"}}) {
		t.Fatalf("expected one running manual job from the submitted command: %+v", s)
	}
	if got, _ := guardTickStatus(p); !got.Equal(next) {
		t.Fatalf("saving a future selection moved the next scheduled run to %s", got)
	}
	release <- struct{}{}
	waitGuardIdle(t, p)

	if r, err := p.ApplyConfig(context.Background(), command); err != nil || !r.GetApplied() {
		t.Fatalf("retry the already-applied manual command: %v, %v", r, err)
	}
	completed := []ManualJob{{JobID: jobID, Status: "done"}}
	if s := h.persisted(t); len(s.History) != 1 || s.History[0].AccountID != 42 || s.History[0].RoundID != jobID || !s.History[0].Passed || !reflect.DeepEqual(s.ManualJobs, completed) {
		t.Fatalf("expected one completed command for its original account: %+v", s)
	}
	if r, err := p.TestConfig(context.Background(), &pluginv1.TestConfigRequest{ConfigJson: commandJSON}); err != nil || !r.GetSuccess() || !reflect.DeepEqual(decodeManualTestStatus(t, r.GetStatusJson()).ManualJobs, completed) {
		t.Fatalf("read the completed command without restarting it: %v, %v", r, err)
	}
	if s := manualTestHealth(t, p); s.Running || !reflect.DeepEqual(s.ManualJobs, completed) {
		t.Fatalf("retrying a completed manual command started another task: %+v", s)
	}
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{42}) {
		t.Fatalf("manual request retry repeated or retargeted the probe: %v", resolved)
	}

	restarted := guardTestPlugin(client, c)
	restarted.runtimeID = "second-runtime"
	restarted.loaded = false
	if err := restarted.load(context.Background()); err != nil {
		t.Fatalf("load persisted commands after restart: %v", err)
	}
	if r, err := restarted.ApplyConfig(context.Background(), command); err != nil || !r.GetApplied() {
		t.Fatalf("apply saved configuration containing an older runtime's command: %v, %v", r, err)
	}
	if s := manualTestHealth(t, restarted); s.RuntimeID != "second-runtime" || s.Running || !reflect.DeepEqual(s.ManualJobs, completed) {
		t.Fatalf("loading a previous runtime's command changed its execution status: %+v", s)
	}
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{42}) {
		t.Fatalf("restarting the runtime repeated the previous command: %v", resolved)
	}
}

func TestApplyConfigDoesNotStartUnseenCommandForAnotherRuntime(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	c := guardTestConfig()
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	p.runtimeID = "test-runtime"
	c.ManualAccountIDs = []int64{42}
	c.ManualRequestID = "unseen-fixture"
	c.ManualRuntimeID = "other-runtime"
	data := mustGuardJSON(t, c)
	if r, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: data}); err != nil || !r.GetApplied() {
		t.Fatalf("save configuration with a non-matching runtime ID: %v, %v", r, err)
	}
	if r, err := p.TestConfig(context.Background(), &pluginv1.TestConfigRequest{ConfigJson: data}); err != nil || r.GetSuccess() {
		t.Fatalf("querying an unseen nonce started or confirmed a job: %v, %v", r, err)
	}
	if s := manualTestHealth(t, p); s.Running || s.LastJobID != "" || len(s.ManualJobs) != 0 {
		t.Fatalf("a command issued to another runtime created a job: %+v", s)
	}
	if calls, _ := h.observedCalls(); len(calls) != 0 {
		t.Fatalf("mismatched runtime command reached HostService: %v", calls)
	}
}
