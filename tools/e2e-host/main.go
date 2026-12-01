// Runs the merged executable through the real SDK; used by e2e-merged.cjs.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hclog "github.com/hashicorp/go-hclog"
	hcplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

type fixtureHost struct {
	pluginv1.UnimplementedHostServiceServer
	mu     sync.Mutex
	values map[string][]byte
}

func (h *fixtureHost) KVGet(_ context.Context, r *pluginv1.KVGetRequest) (*pluginv1.KVGetResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.values[r.Namespace+"/"+r.Key]
	return &pluginv1.KVGetResponse{Found: ok, Value: append([]byte(nil), v...)}, nil
}
func (h *fixtureHost) KVSet(_ context.Context, r *pluginv1.KVSetRequest) (*pluginv1.KVSetResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.values[r.Namespace+"/"+r.Key] = append([]byte(nil), r.Value...)
	return &pluginv1.KVSetResponse{}, nil
}
func (h *fixtureHost) ListAccounts(context.Context, *pluginv1.ListAccountsRequest) (*pluginv1.ListAccountsResponse, error) {
	return &pluginv1.ListAccountsResponse{}, nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	binary := flag.String("binary", "", "merged development executable")
	input := flag.String("config", "", "synthetic config fixture")
	output := flag.String("status", "", "result snapshot")
	directoryOnly := flag.Bool("directory-only", false, "read platform accounts with automatic login disabled")
	flag.Parse()
	if *binary == "" || *input == "" || *output == "" {
		return fmt.Errorf("binary, config and status are required")
	}
	bin, err := filepath.Abs(*binary)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*input)
	if err != nil {
		return err
	}
	client := hcplugin.NewClient(&hcplugin.ClientConfig{
		HandshakeConfig: pluginv1.HandshakeConfig, Plugins: pluginv1.ClientPluginMap(),
		Cmd: exec.Command(bin), AllowedProtocols: []hcplugin.Protocol{hcplugin.ProtocolGRPC},
		StartTimeout: 10 * time.Second, Logger: hclog.NewNullLogger(), SyncStdout: io.Discard, SyncStderr: io.Discard,
	})
	defer client.Kill()
	rpc, err := client.Client()
	if err != nil {
		return err
	}
	obj, err := rpc.Dispense(pluginv1.TransportPluginName)
	if err != nil {
		return err
	}
	p := obj.(*pluginv1.TransportClient)
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	info, err := p.GetInfo(ctx, &pluginv1.GetInfoRequest{})
	if err != nil || info.GetPluginId() != "local.iq-guard" || len(info.GetCapabilities()) != 1 || info.Capabilities[0] != "openai.oauth.outbound_transport.v1" {
		return fmt.Errorf("merged SDK identity mismatch: %v", err)
	}
	host := &fixtureHost{values: map[string][]byte{}}
	id := p.Broker.NextId()
	go p.Broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
		s := grpc.NewServer(opts...)
		pluginv1.RegisterHostServiceServer(s, host)
		return s
	})
	ready, err := p.InitHostServices(ctx, &pluginv1.InitHostServicesRequest{HostServiceId: id, HostServiceApiVersion: 2})
	if err != nil || !ready.GetReady() {
		return fmt.Errorf("merged host broker failed: %v %v", ready, err)
	}
	valid, err := p.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: raw})
	if err != nil || !valid.GetValid() {
		return fmt.Errorf("merged config rejected: %v %v", valid, err)
	}
	var normalized map[string]json.RawMessage
	if err := json.Unmarshal(valid.NormalizedConfigJson, &normalized); err != nil {
		return err
	}
	var connection map[string]string
	if json.Unmarshal(normalized["connection"], &connection) != nil || connection["admin_api_key"] == "" {
		return fmt.Errorf("shared connection missing from normalized settings")
	}
	var loginSettings map[string]json.RawMessage
	if err := json.Unmarshal(normalized["auto_login"], &loginSettings); err != nil {
		return err
	}
	for _, field := range []string{"admin_base_url", "admin_api_key", "runner_hostname"} {
		if _, duplicate := normalized[field]; duplicate {
			return fmt.Errorf("IQ settings duplicated shared connection field %s", field)
		}
		if _, duplicate := loginSettings[field]; duplicate {
			return fmt.Errorf("login settings duplicated shared connection field %s", field)
		}
	}
	applied, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: valid.NormalizedConfigJson})
	if err != nil || !applied.GetApplied() {
		return fmt.Errorf("merged config apply failed: %v %v", applied, err)
	}
	tested, err := p.TestConfig(ctx, &pluginv1.TestConfigRequest{ConfigJson: valid.NormalizedConfigJson})
	if err != nil || !tested.GetSuccess() {
		return fmt.Errorf("merged validation failed: %v %v", tested, err)
	}
	if *directoryOnly {
		for {
			health, err := p.Health(ctx, &pluginv1.HealthRequest{})
			if err != nil {
				return err
			}
			var snapshot struct {
				Login struct {
					Enabled  bool   `json:"enabled"`
					Running  bool   `json:"running"`
					Runtime  string `json:"runtime_status"`
					Total    *int   `json:"platform_total"`
					Error    string `json:"platform_error"`
					LastRead string `json:"platform_last_read"`
				} `json:"auto_login"`
			}
			if err := json.Unmarshal([]byte(health.StatusJson), &snapshot); err != nil {
				return err
			}
			if snapshot.Login.Error != "" {
				return fmt.Errorf("platform directory failed: %s", snapshot.Login.Error)
			}
			if snapshot.Login.Total != nil && snapshot.Login.LastRead != "" {
				if snapshot.Login.Enabled || snapshot.Login.Running || snapshot.Login.Runtime != "尚未启动" {
					return fmt.Errorf("read-only directory unexpectedly initialized automatic login")
				}
				if err := os.WriteFile(*output, []byte(health.StatusJson), 0600); err != nil {
					return err
				}
				fmt.Println("PLATFORM DIRECTORY SDK PASS: list before import with automatic login disabled and no browser initialization")
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("platform directory timeout: %w", ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	// Run an empty IQ directory through its existing authenticated command while
	// automatic login remains independently enabled in the same process.
	health, err := p.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil {
		return err
	}
	var initial map[string]any
	if json.Unmarshal([]byte(health.StatusJson), &initial) != nil || initial["runtime_id"] == "" || initial["runtime_id"] == nil {
		return fmt.Errorf("missing IQ runtime identity")
	}
	if value, _ := initial["last_job_id"].(string); value != "" {
		return fmt.Errorf("config test unexpectedly launched IQ detection")
	}
	var command map[string]any
	if err := json.Unmarshal(valid.NormalizedConfigJson, &command); err != nil {
		return err
	}
	command["manual_request_id"] = "merged-fixture"
	command["manual_runtime_id"] = initial["runtime_id"]
	commandJSON, _ := json.Marshal(command)
	applied, err = p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: commandJSON})
	if err != nil || !applied.GetApplied() {
		return fmt.Errorf("IQ command failed alongside automatic login: %v %v", applied, err)
	}
	for {
		health, err := p.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			return err
		}
		var snapshot struct {
			JobStatus string `json:"last_job_status"`
			Login     struct {
				Running  bool              `json:"running"`
				LastRun  string            `json:"last_run"`
				Error    string            `json:"last_error"`
				Checked  int               `json:"checked"`
				Accounts []json.RawMessage `json:"accounts"`
			} `json:"auto_login"`
		}
		if err := json.Unmarshal([]byte(health.StatusJson), &snapshot); err != nil {
			return err
		}
		if snapshot.Login.Error != "" {
			return fmt.Errorf("automatic login failed: %s", snapshot.Login.Error)
		}
		if snapshot.JobStatus == "done" && snapshot.Login.LastRun != "" && !snapshot.Login.Running && snapshot.Login.Checked > 0 && len(snapshot.Login.Accounts) > 0 {
			host.mu.Lock()
			_, iqStored := host.values["iqguard/state.v1"]
			_, loginStored := host.values["authrecovery/state.v1"]
			host.mu.Unlock()
			if !iqStored || !loginStored {
				return fmt.Errorf("module state was not stored in separate KV namespaces")
			}
			if err := os.WriteFile(*output, []byte(health.StatusJson), 0600); err != nil {
				return err
			}
			fmt.Println("MERGED SDK PASS: original plugin identity, independent IQ task and managed login, separate durable states")
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("merged workflow timeout: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}
