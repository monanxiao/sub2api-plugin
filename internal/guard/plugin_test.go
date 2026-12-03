package guard

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"iqguard/internal/config"
)

const guardTestAdminKey = "test-only-admin-key"

var guardTestStart = time.Date(2026, time.November, 29, 7, 0, 1, 0, time.UTC)

type guardTestHost struct {
	pluginv1.UnimplementedHostServiceServer
	mu          sync.Mutex
	accounts    []*pluginv1.AccountInfo
	stored      []byte
	calls       []string
	resolved    []int64
	kvSets      int
	failKVSetAt int
}

func (h *guardTestHost) KVGet(_ context.Context, r *pluginv1.KVGetRequest) (*pluginv1.KVGetResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "KVGet")
	if r.Namespace != "iqguard" || r.Key != "state.v1" {
		return nil, status.Error(codes.InvalidArgument, "unexpected storage key")
	}
	return &pluginv1.KVGetResponse{Found: h.stored != nil, Value: append([]byte(nil), h.stored...)}, nil
}

func (h *guardTestHost) KVSet(_ context.Context, r *pluginv1.KVSetRequest) (*pluginv1.KVSetResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "KVSet")
	h.kvSets++
	if h.kvSets == h.failKVSetAt {
		return nil, status.Error(codes.Unavailable, "test storage unavailable")
	}
	if r.Namespace != "iqguard" || r.Key != "state.v1" {
		return nil, status.Error(codes.InvalidArgument, "unexpected storage key")
	}
	h.stored = append([]byte(nil), r.Value...)
	return &pluginv1.KVSetResponse{}, nil
}

func (h *guardTestHost) ListAccounts(_ context.Context, r *pluginv1.ListAccountsRequest) (*pluginv1.ListAccountsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "ListAccounts")
	if r.Platform != "openai" || r.AccountType != "oauth" {
		return nil, status.Error(codes.InvalidArgument, "unexpected account filters")
	}
	return &pluginv1.ListAccountsResponse{Accounts: h.accounts}, nil
}

func (h *guardTestHost) ResolveOutboundIdentity(_ context.Context, r *pluginv1.ResolveOutboundIdentityRequest) (*pluginv1.ResolveOutboundIdentityResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "ResolveOutboundIdentity")
	h.resolved = append(h.resolved, r.AccountId)
	return &pluginv1.ResolveOutboundIdentityResponse{
		Found: true, AccountId: r.AccountId, Platform: "openai", AccountType: "oauth", Token: "test-only-oauth-token",
	}, nil
}

func (h *guardTestHost) observedCalls() ([]string, []int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...), append([]int64(nil), h.resolved...)
}

func (h *guardTestHost) persisted(t *testing.T) State {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var s State
	if err := json.Unmarshal(h.stored, &s); err != nil {
		t.Fatalf("decode saved state: %v", err)
	}
	return s
}

func newGuardTestHostClient(t *testing.T, h *guardTestHost) pluginv1.HostServiceClient {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	pluginv1.RegisterHostServiceServer(server, h)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	conn, err := grpc.NewClient("passthrough:///iq-guard-test-host",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatalf("connect test HostService: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &guardTestHostClient{HostServiceClient: pluginv1.NewHostServiceClient(conn), fixture: h}
}

type guardTestHostClient struct {
	pluginv1.HostServiceClient
	fixture *guardTestHost
}

func seedGuardTestDirectory(p *Plugin) {
	client, ok := p.host.(*guardTestHostClient)
	if !ok {
		return
	}
	client.fixture.mu.Lock()
	accounts := append([]*pluginv1.AccountInfo(nil), client.fixture.accounts...)
	client.fixture.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cacheDirectoryLocked(&directorySnapshot{Accounts: accounts}, time.Now())
}

func guardTestAccount(id int64) *pluginv1.AccountInfo {
	return &pluginv1.AccountInfo{Id: id, Name: "test account", Status: "active", Platform: "openai", AccountType: "oauth", Schedulable: true}
}

type guardTestAdmin struct {
	mu          sync.Mutex
	requests    []string
	schedulable bool
}

func newGuardTestAdmin(t *testing.T, id int64, onDisable func()) (*guardTestAdmin, string) {
	t.Helper()
	a := &guardTestAdmin{schedulable: true}
	base := "/api/v1/admin/accounts/" + strconv.FormatInt(id, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.requests = append(a.requests, r.Method+" "+r.URL.Path)
		if r.Header.Get("X-API-Key") != guardTestAdminKey || r.Header.Get("Authorization") != "" {
			t.Error("management request did not use the expected dedicated API key")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		data := map[string]any{"id": id, "status": "active"}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base:
			data["platform"] = "openai"
			data["type"] = "oauth"
			data["schedulable"] = a.schedulable
		case r.Method == http.MethodPost && r.URL.Path == base+"/schedulable":
			var body map[string]bool
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
				t.Errorf("unexpected scheduling body: %v, %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, ok := body["schedulable"]; !ok {
				t.Error("missing scheduling switch")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if onDisable != nil && !body["schedulable"] {
				onDisable()
			}
			a.schedulable = body["schedulable"]
		default:
			t.Errorf("unexpected management request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(server.Close)
	return a, server.URL
}

func (a *guardTestAdmin) observedRequests() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.requests...)
}

func guardTestConfig() config.Config {
	c := config.Default()
	c.Enabled = true
	c.Schedule = "*/5 * * * *"
	c.Timezone = "UTC"
	c.TimeoutSeconds = 5
	c.AdminAPIKey = guardTestAdminKey
	return c
}

func guardTestPlugin(h pluginv1.HostServiceClient, c config.Config) *Plugin {
	p := &Plugin{
		host: h, loaded: true, config: c, started: guardTestStart,
		modelCheck: func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config) (string, error) {
			return cfg.Model, nil
		},
		state: State{Failures: map[int64]int{}, History: []Record{}, Quarantined: []Quarantine{}},
		probe: func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
			return q.Answer, nil
		},
	}
	p.readAccounts = func(ctx context.Context, _ config.Config) (*directorySnapshot, error) {
		p.mu.Lock()
		client := p.host
		p.mu.Unlock()
		if client == nil {
			return nil, errors.New("test HostService is unavailable")
		}
		list, err := client.ListAccounts(ctx, &pluginv1.ListAccountsRequest{Platform: "openai", AccountType: "oauth"})
		if err != nil {
			return nil, err
		}
		return &directorySnapshot{Accounts: list.GetAccounts()}, nil
	}
	seedGuardTestDirectory(p)
	return p
}

func mustGuardJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal test data: %v", err)
	}
	return b
}

func runGuardWindow(t *testing.T, p *Plugin, c config.Config, window string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.run(ctx, c, window); err != nil {
		t.Fatalf("run window %s: %v", window, err)
	}
}

func guardTickStatus(p *Plugin) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.next, p.running
}

func waitGuardIdle(t *testing.T, p *Plugin) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	interval := time.NewTicker(time.Millisecond)
	defer interval.Stop()
	for {
		if _, running := guardTickStatus(p); !running {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("scheduled run did not finish")
		case <-interval.C:
		}
	}
}

func TestTickHonorsStartupAndConfiguredSchedule(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	c := guardTestConfig()
	c.Enabled = false
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	var probes atomic.Int32
	p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		probes.Add(1)
		return q.Answer, nil
	}

	p.tick(guardTestStart.Add(2 * time.Minute))
	if next, running := guardTickStatus(p); !next.IsZero() || running {
		t.Fatalf("disabled plugin scheduled a run: %v, %t", next, running)
	}
	c.Enabled = true
	if r, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, c)}); err != nil || !r.GetApplied() {
		t.Fatalf("enable scheduled detection: %v, %v", r, err)
	}
	p.tick(guardTestStart.Add(60*time.Second - time.Nanosecond))
	if next, running := guardTickStatus(p); !next.IsZero() || running {
		t.Fatalf("startup gate let through a tick: %v, %t", next, running)
	}
	p.tick(guardTestStart.Add(60 * time.Second))
	due := time.Date(2026, time.November, 29, 7, 5, 0, 0, time.UTC)
	if next, running := guardTickStatus(p); !next.Equal(due) || running {
		t.Fatalf("first eligible tick must schedule %s, got %s, running=%t", due, next, running)
	}
	p.tick(due.Add(-time.Nanosecond))
	if _, running := guardTickStatus(p); running {
		t.Fatal("run started before its cron time")
	}
	if calls, _ := h.observedCalls(); len(calls) != 0 || probes.Load() != 0 {
		t.Fatalf("disabled or early ticks caused side effects: %v, probes=%d", calls, probes.Load())
	}

	p.tick(due)
	waitGuardIdle(t, p)
	p.tick(due.Add(time.Second))
	if probes.Load() != 1 {
		t.Fatalf("scheduled window should probe once, got %d", probes.Load())
	}
	s := h.persisted(t)
	if s.LastWindow != due.Format(time.RFC3339) || len(s.History) != 1 || !s.History[0].Passed {
		t.Fatalf("unexpected persisted schedule result: %+v", s)
	}
}

func TestRunDisablesAfterPersistedThresholdAcrossRestart(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	client := newGuardTestHostClient(t, h)
	admin, adminURL := newGuardTestAdmin(t, 42, func() {
		// A storage failure must never leave an unaudited account mutation.
		h.mu.Lock()
		defer h.mu.Unlock()
		var s State
		if err := json.Unmarshal(h.stored, &s); err != nil || s.Failures[42] != 2 || len(s.History) != 2 {
			t.Errorf("evidence was not persisted before the account update: %+v, %v", s, err)
		}
	})
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	c.ConsecutiveFailures = 2
	probe := func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		if identity.AccountId != 42 || q.Prompt != c.Questions[0].Prompt {
			t.Errorf("unexpected directed probe target %d or question %q", identity.AccountId, q.Prompt)
		}
		return "322", nil
	}
	original := guardTestPlugin(client, c)
	original.probe = probe
	runGuardWindow(t, original, c, "window-1")
	if requests := admin.observedRequests(); len(requests) != 0 {
		t.Fatalf("early disable before reaching the threshold: %v", requests)
	}
	if s := h.persisted(t); s.Failures[42] != 1 || len(s.History) != 1 || s.History[0].Answer != "322" {
		t.Fatalf("first wrong answer was not recorded: %+v", s)
	}

	restarted := guardTestPlugin(client, c)
	restarted.loaded = false
	restarted.probe = probe
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := restarted.load(ctx); err != nil {
		t.Fatalf("load saved state: %v", err)
	}
	if !restarted.loaded || restarted.state.Failures[42] != 1 || len(restarted.state.History) != 1 {
		t.Fatalf("restart lost detection history: %+v", restarted.state)
	}
	runGuardWindow(t, restarted, c, "window-2")
	want := []string{"GET /api/v1/admin/accounts/42", "POST /api/v1/admin/accounts/42/schedulable", "GET /api/v1/admin/accounts/42"}
	if got := admin.observedRequests(); !reflect.DeepEqual(got, want) {
		t.Fatalf("stop scheduling must check identity, POST false, and verify with GET: %v", got)
	}
	if s := h.persisted(t); len(s.Quarantined) != 1 || s.Quarantined[0].AccountID != 42 || len(s.History) != 2 || !strings.Contains(s.History[1].Action, "已核验") {
		t.Fatalf("stop scheduling result was not recorded: %+v", s)
	}
}

func TestRunPreservesPendingStopAcrossRestartWhenVerificationUnavailable(t *testing.T) {
	const accountID = 42
	account := guardTestAccount(accountID)
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account}}
	var stopped atomic.Bool
	var failedVerifications atomic.Int32
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != guardTestAdminKey {
			t.Error("management request did not include the expected key")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		data := map[string]any{"id": accountID, "status": "active"}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts/42":
			if stopped.Load() {
				failedVerifications.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			data["platform"] = "openai"
			data["type"] = "oauth"
			data["schedulable"] = true
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/accounts/42/schedulable":
			var body map[string]bool
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, map[string]bool{"schedulable": false}) {
				t.Errorf("unexpected stop payload: %v, %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			stopped.Store(true)
		default:
			t.Errorf("unexpected management request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(admin.Close)

	client := newGuardTestHostClient(t, h)
	c := guardTestConfig()
	c.AdminBaseURL = admin.URL
	p := guardTestPlugin(client, c)
	p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		return "322", nil
	}
	runGuardWindow(t, p, c, "unverified-stop")
	if !stopped.Load() || failedVerifications.Load() != 1 {
		t.Fatalf("fixture did not apply the stop and fail its verification: stopped=%t, failed verifications=%d", stopped.Load(), failedVerifications.Load())
	}
	assertPending := func(s State) {
		t.Helper()
		if len(s.History) != 1 || !strings.Contains(s.History[0].Action, "待核验") {
			t.Fatalf("history did not record the unverified stop: %+v", s.History)
		}
		if len(s.Quarantined) != 1 || s.Quarantined[0].AccountID != accountID || !s.Quarantined[0].Pending {
			t.Fatalf("stop intent did not remain pending: %+v", s.Quarantined)
		}
	}
	assertPending(h.persisted(t))

	// The directory now reflects that the POST took effect.
	h.mu.Lock()
	// Publish a new snapshot instead of mutating a protobuf already served by gRPC.
	paused := guardTestAccount(accountID)
	paused.Schedulable = false
	paused.MetadataJson = []byte(`{"schedulable":false}`)
	h.accounts = []*pluginv1.AccountInfo{paused}
	h.mu.Unlock()
	restarted := guardTestPlugin(client, c)
	restarted.loaded = false
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := restarted.load(ctx); err != nil {
		t.Fatalf("load pending stop after restart: %v", err)
	}
	assertPending(restarted.state)
	// Recheck stopped accounts after restart, keeping pending actions on errors.
	restarted.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		return "", errors.New("test upstream unavailable")
	}
	runGuardWindow(t, restarted, c, "after-unverified-stop")
	if _, resolved := h.observedCalls(); !reflect.DeepEqual(resolved, []int64{accountID, accountID}) {
		t.Fatalf("restarted plugin did not recheck the stopped OAuth account: %v", resolved)
	}
	if failedVerifications.Load() != 1 {
		t.Fatalf("restarted plugin contacted the management API for a stopped account: %d verifications", failedVerifications.Load())
	}
	saved := h.persisted(t)
	if len(saved.History) != 2 || !strings.Contains(saved.History[0].Action, "待核验") || saved.History[1].RoundResult != "error" || len(saved.Quarantined) != 1 || !saved.Quarantined[0].Pending {
		t.Fatalf("rechecking the stopped account lost the pending operation: %+v", saved)
	}
}

func TestRunClearsFailuresOnCorrectAnswerOrRequestError(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	admin, adminURL := newGuardTestAdmin(t, 42, nil)
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	c.ConsecutiveFailures = 2
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)

	cases := []struct {
		window string
		answer string
		err    error
		count  int
	}{
		{window: "wrong-1", answer: "322", count: 1},
		{window: "correct", answer: "323"},
		{window: "wrong-2", answer: "322", count: 1},
		{window: "network-error", err: errors.New("test upstream timeout")},
		{window: "wrong-3", answer: "322", count: 1},
	}
	for _, tc := range cases {
		p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, _ config.Question) (string, error) {
			return tc.answer, tc.err
		}
		runGuardWindow(t, p, c, tc.window)
		s := h.persisted(t)
		if got := s.Failures[42]; got != tc.count {
			t.Fatalf("%s: consecutive failures = %d, want %d", tc.window, got, tc.count)
		}
		if tc.err != nil && s.History[len(s.History)-1].Error == "" {
			t.Fatalf("request failure was not recorded: %+v", s)
		}
	}
	if got := admin.observedRequests(); len(got) != 0 {
		t.Fatalf("correct answers or network failures caused a stop: %v", got)
	}
}

func TestRunFailsClosedWhenKVWriteFails(t *testing.T) {
	for _, cse := range []struct {
		name       string
		failSave   int
		wantProbes int
	}{
		{name: "before discovery", failSave: 1, wantProbes: 0},
		{name: "before account mutation", failSave: 2, wantProbes: 1},
	} {
		t.Run(cse.name, func(t *testing.T) {
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}, failKVSetAt: cse.failSave}
			admin, adminURL := newGuardTestAdmin(t, 42, nil)
			c := guardTestConfig()
			c.AdminBaseURL = adminURL
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			probes := 0
			p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
				probes++
				return "322", nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := p.run(ctx, c, "window-kv-unavailable"); err == nil {
				t.Fatal("failed state persistence must fail the run")
			}
			if probes != cse.wantProbes {
				t.Fatalf("probe count after storage failure = %d, want %d", probes, cse.wantProbes)
			}
			if calls, _ := h.observedCalls(); cse.failSave == 1 && !reflect.DeepEqual(calls, []string{"KVSet"}) {
				t.Fatalf("run continued after losing the initial write: %v", calls)
			}
			if got := admin.observedRequests(); len(got) != 0 {
				t.Fatalf("management API called despite missing persisted audit: %v", got)
			}
		})
	}
}

func TestApplyConfigCancelsAnActiveScheduledProbe(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	admin, adminURL := newGuardTestAdmin(t, 42, nil)
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	entered := make(chan struct{})
	canceled := make(chan struct{})
	p.probe = func(ctx context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, _ config.Question) (string, error) {
		close(entered)
		<-ctx.Done()
		if errors.Is(ctx.Err(), context.Canceled) {
			close(canceled)
		}
		return "322", nil
	}
	due := time.Date(2026, time.November, 29, 7, 5, 0, 0, time.UTC)
	p.tick(guardTestStart.Add(60 * time.Second))
	p.tick(due)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled probe did not start")
	}
	c.Questions = append([]config.Question(nil), c.Questions...)
	c.Questions[0].Answer = "322"
	if r, err := p.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: mustGuardJSON(t, c)}); err != nil || !r.GetApplied() {
		t.Fatalf("apply a new answer: %v, %v", r, err)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("configured answer change did not cancel the old probe")
	}
	waitGuardIdle(t, p)
	if next, _ := guardTickStatus(p); !next.IsZero() {
		t.Fatalf("configuration change did not reset the cron cursor: %s", next)
	}
	if got := admin.observedRequests(); len(got) != 0 {
		t.Fatalf("canceled run mutated account scheduling: %v", got)
	}
}

func TestHealthReportsWithoutStartingDetection(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	client := newGuardTestHostClient(t, h)
	c := guardTestConfig()
	p := guardTestPlugin(nil, c)
	p.loaded = false
	var probes atomic.Int32
	p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		probes.Add(1)
		return "322", nil
	}
	for _, ready := range []bool{false, true} {
		if ready {
			p.host = client
			p.loaded = true
		}
		r, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
		if err != nil || !r.GetHealthy() {
			t.Fatalf("healthy process with ready=%t: %v, %v", ready, r, err)
		}
		var state struct {
			HostReady bool `json:"host_ready"`
			Running   bool `json:"running"`
		}
		if err := json.Unmarshal([]byte(r.GetStatusJson()), &state); err != nil || state.HostReady != ready || state.Running {
			t.Fatalf("unexpected status payload for ready=%t: %+v, %v", ready, state, err)
		}
		if strings.Contains(r.GetStatusJson(), guardTestAdminKey) {
			t.Fatal("management key leaked to the health status")
		}
	}
	if calls, _ := h.observedCalls(); len(calls) != 0 || probes.Load() != 0 {
		t.Fatalf("health reads caused side effects: %v, probes=%d", calls, probes.Load())
	}
}

func TestRunProbesAllEligibleOAuthAccountsWithoutAnIDFilter(t *testing.T) {
	stopped := guardTestAccount(1)
	stopped.Schedulable = false
	stopped.MetadataJson = []byte(`{"Schedulable":false}`)
	shadow := guardTestAccount(3)
	shadow.IsShadow = true
	wrongPlatform := guardTestAccount(4)
	wrongPlatform.Platform = "other"
	inactive := guardTestAccount(5)
	inactive.Status = "error"
	wrongType := guardTestAccount(7)
	wrongType.AccountType = "apikey"
	unknownUnavailable := guardTestAccount(8)
	unknownUnavailable.Schedulable = false
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{stopped, guardTestAccount(2), shadow, wrongPlatform, inactive, guardTestAccount(6), wrongType, unknownUnavailable}}
	c := guardTestConfig()
	c.DisableOnFailure = false
	// The former account selection must not restrict the new all-OAuth policy.
	c.Scope = "selected"
	c.AccountIDs = []int64{2}
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	runGuardWindow(t, p, c, "filter-test")
	want := []int64{1, 2, 6}
	if _, got := h.observedCalls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("identity lookups did not cover all eligible OAuth accounts: got %v, want %v", got, want)
	}
	s := h.persisted(t)
	if len(s.History) != len(want) {
		t.Fatalf("unexpected filtered detection history: %+v", s.History)
	}
	for i, r := range s.History {
		if r.AccountID != want[i] || !r.Passed {
			t.Fatalf("expected a passing record for account %d, got %+v", want[i], r)
		}
	}
}
