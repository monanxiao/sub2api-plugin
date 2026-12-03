package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"iqguard/internal/authrecovery/config"
)

func TestRequestDirectoryRefreshReusesInFlightRead(t *testing.T) {
	var reads atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("X-API-Key") != "fixture-key" {
			t.Errorf("unexpected request to %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch reads.Add(1) {
		case 1:
			writePlatformPage(w, 1, 1, 0, `[]`)
		case 2:
			close(started)
			select {
			case <-r.Context().Done():
				return
			case <-finish:
				writePlatformPage(w, 1, 1, 1, `[{"id":42,"platform":"openai","type":"oauth"}]`)
			}
		default:
			t.Error("duplicate directory read")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	p := New()
	defer p.Close()
	cfg := config.Default()
	cfg.AdminBaseURL, cfg.AdminAPIKey, cfg.IntervalSeconds = srv.URL, "fixture-key", 86400
	p.ApplyConfig(cfg)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	p.mu.Lock()
	p.ready = true
	p.mu.Unlock()

	ctx := context.Background()
	if err := p.RequestDirectoryRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, started, "directory refresh request")
	if err := p.RequestDirectoryRefresh(ctx); err != nil {
		t.Fatalf("refresh already running: %v", err)
	}
	close(finish)
	job, raw := waitForWarehouseJob(t, p)
	view, _ := directoryHealth(t, p)
	if job.Action != "refresh" || job.Status != "done" || job.RequestID == "" || reads.Load() != 2 || len(view.Rows) != 1 || view.Rows[0].ID != 42 {
		t.Fatalf("unexpected refresh state: %s", raw)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !reflect.DeepEqual(p.cfg, cfg) || len(p.actionReceipts) != 1 {
		t.Fatal("refresh wrote settings or issued a second command")
	}
}

func TestRequestDirectoryRefreshRejectsUnavailableRuntime(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Plugin)
		want string
	}{
		{"missing configuration", func(p *Plugin) { p.configured = false }, "尚未连接宿主服务"},
		{"closed", func(p *Plugin) { p.closed = true }, "尚未连接宿主服务"},
		{"missing runtime ID", func(p *Plugin) { p.runtimeID = "" }, "无法识别掉线巡检运行实例"},
		{"other task running", func(p *Plugin) { p.running = true }, "正在运行"},
		{"missing host key", func(p *Plugin) { p.cfg.AdminAPIKey = "" }, "请先配置宿主管理密钥"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.AdminAPIKey = "fixture-key"
			p := &Plugin{cfg: cfg, ready: true, configured: true, runtimeID: "fixture-runtime"}
			tc.set(p)
			if err := p.RequestDirectoryRefresh(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if len(p.actionJobs) != 0 || len(p.actionReceipts) != 0 {
				t.Fatal("rejected request started an action")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &Plugin{}
	if err := p.RequestDirectoryRefresh(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled context", err)
	}
}
