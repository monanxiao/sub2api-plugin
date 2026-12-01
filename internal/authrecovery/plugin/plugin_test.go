package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/authrecovery/config"
)

func TestHealthIsPassiveAndTestConfigOnlyReads(t *testing.T) {
	var reads, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		if r.URL.Path != "/v1/accounts" || r.Header.Get("Authorization") != "Bearer fixture-worker-token-0123456789" || r.Header.Get("X-Host-Origin") != "https://fixture.invalid" {
			t.Errorf("unexpected worker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads.Add(1)
		fmt.Fprint(w, `{"code":0,"data":{"items":[],"total":0}}`)
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	raw, _ := json.Marshal(map[string]any{
		"managed_runtime": false, "admin_base_url": "https://fixture.invalid",
		"login_worker_url": srv.URL, "login_worker_token": "fixture-worker-token-0123456789",
	})
	result, err := p.TestConfig(context.Background(), &pluginv1.TestConfigRequest{ConfigJson: raw})
	if err != nil || !result.Success {
		t.Fatalf("test config %#v %v", result, err)
	}
	for range 3 {
		r, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
		if err != nil || !r.Healthy {
			t.Fatal(err)
		}
		var status map[string]any
		if json.Unmarshal([]byte(r.StatusJson), &status) != nil || status["enabled"] != false {
			t.Fatal("bad status")
		}
	}
	if reads.Load() != 1 || writes.Load() != 0 {
		t.Fatalf("expected a single read-only test-config call: reads=%d writes=%d", reads.Load(), writes.Load())
	}
}

func TestReapplyingSameConfigDoesNotDelayScheduledLogin(t *testing.T) {
	p := New()
	t.Cleanup(p.Close)
	c := config.Default()
	c.Enabled = true
	p.ApplyConfig(c)
	p.mu.Lock()
	due := time.Now().Add(30 * time.Minute)
	p.next = due
	p.mu.Unlock()

	p.ApplyConfig(c)
	p.mu.Lock()
	got := p.next
	p.mu.Unlock()
	if !got.Equal(due) {
		t.Fatal("unchanged login configuration moved its scan time")
	}
}
