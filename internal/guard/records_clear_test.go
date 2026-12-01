package guard

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc"
	"iqguard/internal/config"
)

const clearTestRuntime = "fixture-records-runtime"

func clearTestRequest(t *testing.T, c config.Config, id, runtimeID, kind string) *pluginv1.ApplyConfigRequest {
	t.Helper()
	c.ClearRecordsRequestID = id
	c.ClearRecordsRuntimeID = runtimeID
	c.ClearRecordsKind = kind
	return &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, c)}
}

type clearTestStatus struct {
	RequestID   string       `json:"last_clear_records_request_id"`
	Kind        string       `json:"last_clear_records_kind"`
	History     []Record     `json:"history"`
	Quarantined []Quarantine `json:"quarantined"`
}

func readClearTestStatus(t *testing.T, p *Plugin) clearTestStatus {
	t.Helper()
	res, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var status clearTestStatus
	if err := json.Unmarshal([]byte(res.GetStatusJson()), &status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestClearRecordsPreservesControlStateAndDoesNotReplay(t *testing.T) {
	ctx := context.Background()
	c := guardTestConfig()
	host := &guardTestHost{}
	client := newGuardTestHostClient(t, host)
	p := guardTestPlugin(client, c)
	p.runtimeID = clearTestRuntime
	p.next = guardTestStart.Add(time.Hour)
	p.state = State{
		LastRun: "last-run", LastWindow: "last-window", Digest: "settings-digest",
		History:     []Record{{AccountID: 42, Question: "old question"}},
		Quarantined: []Quarantine{{AccountID: 42, Reason: "restore pending", Pending: true}},
		Failures:    map[int64]int{42: 2}, LastJobID: "job-previous", LastJobStatus: "done",
		ManualJobs: []ManualJob{{JobID: "job-previous", Status: "done"}},
	}
	original := p.state
	history := clearTestRequest(t, c, "clear-history-first", clearTestRuntime, "history")
	quarantine := clearTestRequest(t, c, "clear-quarantine-first", clearTestRuntime, "quarantine")
	if res, err := p.ApplyConfig(ctx, history); err != nil || !res.GetApplied() {
		t.Fatalf("clear history: %v, %v", res, err)
	}
	if status := readClearTestStatus(t, p); status.RequestID != "clear-history-first" || status.Kind != "history" || len(status.History) != 0 || !reflect.DeepEqual(status.Quarantined, original.Quarantined) {
		t.Fatalf("history clear affected unrelated records: %+v", status)
	}
	p.state.History = []Record{{AccountID: 42, Question: "new question"}}
	if res, err := p.ApplyConfig(ctx, quarantine); err != nil || !res.GetApplied() {
		t.Fatalf("clear quarantine display: %v, %v", res, err)
	}
	if status := readClearTestStatus(t, p); status.RequestID != "clear-quarantine-first" || status.Kind != "quarantine" || len(status.History) != 1 || len(status.Quarantined) != 0 {
		t.Fatalf("quarantine clear affected unrelated records: %+v", status)
	}
	if res, err := p.ApplyConfig(ctx, history); err != nil || !res.GetApplied() {
		t.Fatalf("apply duplicate clear command: %v, %v", res, err)
	}
	if status := readClearTestStatus(t, p); len(status.History) != 1 || status.History[0].Question != "new question" {
		t.Fatalf("duplicate clear removed newer records: %+v", status)
	}
	if res, err := p.TestConfig(ctx, &pluginv1.TestConfigRequest{ConfigJson: history.ConfigJson}); err != nil || !res.GetSuccess() {
		t.Fatalf("read receipt using TestConfig: %v, %v", res, err)
	}
	if calls, resolved := host.observedCalls(); !reflect.DeepEqual(calls, []string{"KVSet", "KVSet"}) || len(resolved) > 0 {
		t.Fatalf("unexpected calls from record clear or receipt query: %v, %v", calls, resolved)
	}
	if next, running := guardTickStatus(p); running || !next.Equal(guardTestStart.Add(time.Hour)) || !reflect.DeepEqual(p.config, c) {
		t.Fatalf("clearing changed detection controls: next=%v, running=%t", next, running)
	}
	stored := host.persisted(t)
	if stored.LastWindow != original.LastWindow || stored.LastRun != original.LastRun || stored.Digest != original.Digest || stored.LastJobID != original.LastJobID || stored.LastJobStatus != original.LastJobStatus || !reflect.DeepEqual(stored.ManualJobs, original.ManualJobs) || !reflect.DeepEqual(stored.Failures, original.Failures) {
		t.Fatalf("clearing changed unrelated persisted state: %+v", stored)
	}
	if len(stored.Quarantined) != 1 || !stored.Quarantined[0].Hidden || !stored.Quarantined[0].Pending {
		t.Fatalf("clear removed the persisted restore intent: %+v", stored.Quarantined)
	}

	restarted := guardTestPlugin(client, config.Default())
	restarted.runtimeID = "fixture-new-runtime"
	if err := restarted.load(ctx); err != nil {
		t.Fatal(err)
	}
	if res, err := restarted.ApplyConfig(ctx, history); err != nil || !res.GetApplied() || !reflect.DeepEqual(restarted.config, c) {
		t.Fatalf("load saved configuration containing old clear command: %v, %v", res, err)
	}
	if status := readClearTestStatus(t, restarted); len(status.History) != 1 || len(status.Quarantined) != 0 {
		t.Fatalf("restart lost records or replayed a command: %+v", status)
	}
	if calls, _ := host.observedCalls(); !reflect.DeepEqual(calls, []string{"KVSet", "KVSet", "KVGet"}) {
		t.Fatalf("restarting caused another write: %v", calls)
	}
}

type blockingClearTestHost struct {
	pluginv1.HostServiceClient
	started chan struct{}
	release chan struct{}
}

func (h *blockingClearTestHost) KVSet(ctx context.Context, req *pluginv1.KVSetRequest, opts ...grpc.CallOption) (*pluginv1.KVSetResponse, error) {
	close(h.started)
	select {
	case <-h.release:
		return h.HostServiceClient.KVSet(ctx, req, opts...)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestClearRecordsWaitsForPersistenceAndGatesDetection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := guardTestConfig()
	host := &guardTestHost{failKVSetAt: 1}
	blocking := &blockingClearTestHost{HostServiceClient: newGuardTestHostClient(t, host), started: make(chan struct{}), release: make(chan struct{})}
	p := guardTestPlugin(blocking, c)
	p.runtimeID = clearTestRuntime
	p.state.History = []Record{{AccountID: 42, Question: "retain on failed write"}}
	p.next = guardTestStart.Add(time.Minute)
	req := clearTestRequest(t, c, "clear-persistence-test", clearTestRuntime, "history")
	p.running = true
	if res, err := p.ApplyConfig(ctx, req); err != nil || res.GetApplied() {
		t.Fatalf("clear while detection is running: %v, %v", res, err)
	}
	p.running = false
	result := make(chan *pluginv1.ApplyConfigResponse, 1)
	go func() {
		res, _ := p.ApplyConfig(ctx, req)
		result <- res
	}()
	receiveManualTestSignal(t, blocking.started)
	if status := readClearTestStatus(t, p); status.RequestID != "" || len(status.History) != 1 {
		t.Fatalf("Health acknowledged an unfinished write: %+v", status)
	}
	p.tick(p.next)
	if _, running := guardTickStatus(p); running {
		t.Fatal("scheduled detection started during record clearing")
	}
	if res, err := p.TestConfig(ctx, &pluginv1.TestConfigRequest{ConfigJson: mustGuardJSON(t, c)}); err != nil || res.GetSuccess() {
		t.Fatalf("manual detection started during record clearing: %v, %v", res, err)
	}
	close(blocking.release)
	if res := receiveManualTestSignal(t, result); res.GetApplied() || !strings.Contains(res.GetMessage(), "保存巡检状态失败") {
		t.Fatalf("failed write reported as successful clearing: %v", res)
	}
	if status := readClearTestStatus(t, p); status.RequestID != "" || len(status.History) != 1 {
		t.Fatalf("failed write changed the in-memory state: %+v", status)
	}
	if calls, _ := host.observedCalls(); !reflect.DeepEqual(calls, []string{"KVSet"}) {
		t.Fatalf("more than the attempted clear write reached the host: %v", calls)
	}
}

func TestClearQuarantineLeavesTrackedStopEligibleForRestore(t *testing.T) {
	c := guardTestConfig()
	account := guardTestAccount(42)
	account.MetadataJson = []byte(`{"schedulable":true}`)
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
	admin, url := newGuardTestAdmin(t, account.Id, nil)
	admin.schedulable = false
	c.AdminBaseURL = url
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	p.runtimeID = clearTestRuntime
	p.state.Quarantined = []Quarantine{{AccountID: account.Id, Pending: true, Reason: "stop pending"}}
	req := clearTestRequest(t, c, "clear-before-restore", clearTestRuntime, "quarantine")
	if res, err := p.ApplyConfig(context.Background(), req); err != nil || !res.GetApplied() {
		t.Fatalf("clear quarantine display: %v, %v", res, err)
	}
	if len(admin.observedRequests()) != 0 {
		t.Fatal("clearing records made a scheduling API request")
	}
	runGuardWindow(t, p, c, "restore-after-clear")
	stored := host.persisted(t)
	if len(stored.Quarantined) != 0 || len(stored.History) != 1 || !strings.Contains(stored.History[0].Action, "已恢复调度") {
		t.Fatalf("hidden stop did not restore after passing: %+v", stored)
	}
}
