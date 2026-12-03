package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hclog "github.com/hashicorp/go-hclog"
	hcplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"iqguard/internal/combined"
	"iqguard/internal/guard"
)

type hostFixture struct {
	pluginv1.UnimplementedHostServiceServer
	mu             sync.Mutex
	stored         []byte
	other          map[string][]byte
	accounts       []*pluginv1.AccountInfo
	directoryReads int
	adminReads     int
	storageWrites  int
}

func (h *hostFixture) KVGet(_ context.Context, req *pluginv1.KVGetRequest) (*pluginv1.KVGetResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	value := h.stored
	if req.Namespace != "iqguard" {
		value = h.other[req.Namespace+"/"+req.Key]
	}
	return &pluginv1.KVGetResponse{Found: value != nil, Value: append([]byte(nil), value...)}, nil
}

func (h *hostFixture) KVSet(_ context.Context, r *pluginv1.KVSetRequest) (*pluginv1.KVSetResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.storageWrites++
	if r.Namespace == "iqguard" {
		h.stored = append([]byte(nil), r.Value...)
	} else {
		if h.other == nil {
			h.other = map[string][]byte{}
		}
		h.other[r.Namespace+"/"+r.Key] = append([]byte(nil), r.Value...)
	}
	return &pluginv1.KVSetResponse{}, nil
}

func (h *hostFixture) ListAccounts(context.Context, *pluginv1.ListAccountsRequest) (*pluginv1.ListAccountsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.directoryReads++
	return &pluginv1.ListAccountsResponse{Accounts: h.accounts}, nil
}

func TestPluginProcess(t *testing.T) {
	if os.Getenv("IQGUARD_TEST_CHILD") != "1" {
		return
	}
	p := combined.New()
	defer p.Close()
	pluginv1.Serve(p)
	os.Exit(0)
}

// This launches a separate go-plugin process and negotiates the actual SDK broker.
func TestSubprocessHandshakeBrokerAndForward(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestPluginProcess$")
	cmd.Env = append(os.Environ(), "IQGUARD_TEST_CHILD=1")
	client := hcplugin.NewClient(&hcplugin.ClientConfig{HandshakeConfig: pluginv1.HandshakeConfig, Plugins: pluginv1.ClientPluginMap(), Cmd: cmd, AllowedProtocols: []hcplugin.Protocol{hcplugin.ProtocolGRPC}, StartTimeout: 10 * time.Second, Logger: hclog.NewNullLogger(), SyncStdout: io.Discard, SyncStderr: io.Discard})
	defer client.Kill()
	rpc, err := client.Client()
	if err != nil {
		t.Fatal(err)
	}
	dispensed, err := rpc.Dispense(pluginv1.TransportPluginName)
	if err != nil {
		t.Fatal(err)
	}
	transport := dispensed.(*pluginv1.TransportClient)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	info, err := transport.GetInfo(ctx, &pluginv1.GetInfoRequest{})
	if err != nil || info.PluginId != guard.ID || info.PluginVersion != guard.Version {
		t.Fatal(info, err)
	}
	// Host calls Health before offering HostService; it must already be healthy.
	health, err := transport.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil || !health.Healthy {
		t.Fatal(health, err)
	}
	id := transport.Broker.NextId()
	host := &hostFixture{stored: []byte(`{"history":[{"account_id":42,"question":"previous round"}],"quarantined":[{"account_id":42,"reason":"restore pending","pending":true}],"failures":{"42":2}}`)}
	admin := newIntegrationAccountDirectory(t, host)
	defer admin.Close()
	go transport.Broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
		s := grpc.NewServer(opts...)
		pluginv1.RegisterHostServiceServer(s, host)
		return s
	})
	ready, err := transport.InitHostServices(ctx, &pluginv1.InitHostServicesRequest{HostServiceId: id, HostServiceApiVersion: 2})
	if err != nil || !ready.Ready {
		t.Fatal(ready, err)
	}
	settings, _ := json.Marshal(map[string]any{"disable_on_failure": false,
		"refresh_request_id": "previous-refresh-request", "refresh_runtime_id": "previous-runtime",
		"connection": map[string]any{"admin_base_url": admin.URL, "admin_api_key": "fixture-directory-key"}})
	validation, err := transport.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: settings})
	if err != nil || !validation.Valid {
		t.Fatal(validation, err)
	}
	applied, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: validation.NormalizedConfigJson})
	if err != nil || !applied.Applied {
		t.Fatal(applied, err)
	}
	// Hosts may reapply the unnormalized saved JSON when a plugin reconnects.
	for attempt := 1; attempt <= 2; attempt++ {
		reapplied, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: settings})
		if err != nil || !reapplied.GetApplied() {
			t.Fatalf("saved legacy refresh fields blocked SDK reapply #%d: %s %v", attempt, reapplied.GetMessage(), err)
		}
	}
	health, err = transport.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var initial struct {
		RuntimeID string `json:"runtime_id"`
		Login     struct {
			Ready   bool `json:"host_ready"`
			Enabled bool `json:"enabled"`
		} `json:"auto_login"`
	}
	if err := json.Unmarshal([]byte(health.GetStatusJson()), &initial); err != nil || initial.RuntimeID == "" || !initial.Login.Ready || initial.Login.Enabled {
		t.Fatalf("combined runtime did not preserve legacy IQ configuration with login disabled: %s, %v", health.GetStatusJson(), err)
	}
	t.Run("iq-live-refresh", func(t *testing.T) {
		verifyIQRefresh(t, ctx, transport, host, validation.NormalizedConfigJson)
	})
	var manual map[string]any
	if err := json.Unmarshal(validation.NormalizedConfigJson, &manual); err != nil {
		t.Fatal(err)
	}
	manual["manual_request_id"] = "fixture-run"
	manual["manual_runtime_id"] = initial.RuntimeID
	manualJSON, _ := json.Marshal(manual)
	manualResult, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: manualJSON})
	if err != nil || !manualResult.GetApplied() {
		t.Fatalf("manual detection over saved config command failed: %v, %v", manualResult, err)
	}
	submitted := struct{ JobID string }{JobID: "manual-fixture-run"}
	for {
		health, err := transport.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			ID    string `json:"last_job_id"`
			State string `json:"last_job_status"`
		}
		if err := json.Unmarshal([]byte(health.GetStatusJson()), &status); err != nil {
			t.Fatal(err)
		}
		if status.ID != submitted.JobID {
			t.Fatalf("live runtime reported a different job: %+v, want %s", status, submitted.JobID)
		}
		if status.State == "done" {
			break
		}
		if status.State != "running" {
			t.Fatalf("manual job ended unexpectedly: %+v, status=%s", status, health.GetStatusJson())
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Run("iq-refresh-after-detection", func(t *testing.T) {
		var snapshot map[string]any
		if err := json.Unmarshal(validation.NormalizedConfigJson, &snapshot); err != nil {
			t.Fatal(err)
		}
		snapshot["enabled"] = true
		snapshot["clear_records_request_id"] = "fixture-ignored-clear"
		snapshot["clear_records_runtime_id"] = initial.RuntimeID
		snapshot["clear_records_kind"] = "history"
		raw, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		verifyIQRefresh(t, ctx, transport, host, raw)
	})
	// Exercise the record-clearing commands through the real HostService KV broker.
	health, err = transport.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var live struct {
		RuntimeID string `json:"runtime_id"`
	}
	if err := json.Unmarshal([]byte(health.GetStatusJson()), &live); err != nil || live.RuntimeID == "" {
		t.Fatalf("missing process identity for record clearing: %+v, %v", live, err)
	}
	for _, kind := range []string{"history", "quarantine"} {
		var command map[string]any
		if err := json.Unmarshal(validation.NormalizedConfigJson, &command); err != nil {
			t.Fatal(err)
		}
		requestID := "fixture-clear-" + kind
		command["clear_records_request_id"] = requestID
		command["clear_records_runtime_id"] = live.RuntimeID
		command["clear_records_kind"] = kind
		commandJSON, _ := json.Marshal(command)
		validated, err := transport.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: commandJSON})
		if err != nil || !validated.GetValid() {
			t.Fatalf("validate %s clear command: %v, %v", kind, validated, err)
		}
		applied, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: validated.NormalizedConfigJson})
		if err != nil || !applied.GetApplied() {
			t.Fatalf("clear %s over process broker: %v, %v", kind, applied, err)
		}
		health, err = transport.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var cleared struct {
			RequestID   string             `json:"last_clear_records_request_id"`
			Kind        string             `json:"last_clear_records_kind"`
			History     []guard.Record     `json:"history"`
			Quarantined []guard.Quarantine `json:"quarantined"`
			LastJobID   string             `json:"last_job_id"`
		}
		if err := json.Unmarshal([]byte(health.GetStatusJson()), &cleared); err != nil || cleared.RequestID != requestID || cleared.Kind != kind || len(cleared.History) != 0 || cleared.LastJobID != submitted.JobID {
			t.Fatalf("unverified clear result over process broker: %+v, %v", cleared, err)
		}
		if (kind == "history" && len(cleared.Quarantined) != 1) || (kind == "quarantine" && len(cleared.Quarantined) != 0) {
			t.Fatalf("clearing one record type affected another: %+v", cleared)
		}
		host.mu.Lock()
		var stored guard.State
		decodeErr := json.Unmarshal(host.stored, &stored)
		host.mu.Unlock()
		if decodeErr != nil || len(stored.History) != 0 || len(stored.Quarantined) != 1 || !stored.Quarantined[0].Pending {
			t.Fatalf("clearing display lost the persisted recovery intent: %+v, %v", stored, decodeErr)
		}
		if stored.Quarantined[0].Hidden != (kind == "quarantine") {
			t.Fatalf("stop record visibility was not persisted: %+v", stored.Quarantined)
		}
	}
	var staleCommand map[string]any
	if err := json.Unmarshal(validation.NormalizedConfigJson, &staleCommand); err != nil {
		t.Fatal(err)
	}
	staleCommand["clear_records_request_id"] = "fixture-clear-stale"
	staleCommand["clear_records_runtime_id"] = live.RuntimeID
	staleCommand["clear_records_kind"] = "history"
	staleCommand["model"] = "stale-model"
	staleJSON, _ := json.Marshal(staleCommand)
	staleResult, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: staleJSON})
	if err != nil || staleResult.GetApplied() {
		t.Fatalf("stale clear command would overwrite saved settings: %v, %v", staleResult, err)
	}
	// An active account in a known rate-limit window must be rejected before
	// identity resolution, even through the real manual-detection RPC.
	host.mu.Lock()
	host.accounts = []*pluginv1.AccountInfo{{Id: 43, Status: "active", Platform: "openai", AccountType: "oauth", Schedulable: false, MetadataJson: []byte(`{"Schedulable":true,"RateLimitResetAt":"2099-01-01T00:00:00Z"}`)}}
	host.mu.Unlock()
	var pausedSelection map[string]any
	if err := json.Unmarshal(validation.NormalizedConfigJson, &pausedSelection); err != nil {
		t.Fatal(err)
	}
	pausedSelection["manual_account_ids"] = []int64{43}
	pausedSelection["manual_request_id"] = "fixture-rate-limited"
	pausedSelection["manual_runtime_id"] = live.RuntimeID
	pausedJSON, _ := json.Marshal(pausedSelection)
	pausedResult, err := transport.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: pausedJSON})
	if err != nil || pausedResult.GetApplied() || !strings.Contains(pausedResult.GetMessage(), "#43") {
		t.Fatalf("rate-limited account was accepted for manual detection: %v, %v", pausedResult, err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("X-Fixture", "first")
		w.Header().Add("X-Fixture", "second")
		w.WriteHeader(429)
		io.WriteString(w, "fixture-response")
	}))
	defer s.Close()
	stream, err := transport.Forward(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.Send(&pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_Start{Start: &pluginv1.ForwardRequestStart{Method: "GET", Url: s.URL, ContentLength: 0}}}); err != nil {
		t.Fatal(err)
	}
	if err = stream.Send(&pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_BodyEnd{BodyEnd: true}}); err != nil {
		t.Fatal(err)
	}
	stream.CloseSend()
	var body string
	var ended bool
	var status int32
	for {
		r, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if x := r.GetStart(); x != nil {
			status = x.StatusCode
			if len(x.Headers["X-Fixture"].Values) != 2 {
				t.Fatal("duplicate headers lost")
			}
		}
		if x := r.GetError(); x != nil {
			t.Fatal(x)
		}
		body += string(r.GetBodyChunk())
		if r.GetEnd() != nil {
			ended = true
		}
	}
	if status != 429 || body != "fixture-response" || !ended {
		t.Fatal(status, body, ended)
	}
	t.Run("warehouse-login", func(t *testing.T) { verifyWarehouseLogin(t, transport) })
}
