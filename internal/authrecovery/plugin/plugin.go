package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/managed"
	"iqguard/internal/authrecovery/recovery"
)

const startDelay = 15 * time.Second

type Plugin struct {
	mu                   sync.Mutex
	cfg                  config.Config
	host                 pluginv1.HostServiceClient
	runner               *recovery.Runner
	state                recovery.State
	ready, running       bool
	closed, initializing bool
	lastError            string
	next                 time.Time
	stop                 chan struct{}
	once                 sync.Once
	cancel               context.CancelFunc
	managed              *managed.Manager
	directory            platformDirectory
	platformRefreshedAt  string
	runtimeID            string
	configured           bool
	actionJobs           []*warehouseJob
	actionReceipts       map[string]config.ActionCommand
}

func New() *Plugin {
	p := &Plugin{cfg: config.Default(), stop: make(chan struct{}), state: recovery.State{History: []recovery.Record{}}, managed: managed.New(), runtimeID: newWarehouseRuntimeID(), actionJobs: []*warehouseJob{}, actionReceipts: make(map[string]config.ActionCommand)}
	p.runner = recovery.NewRunner(&hostStore{p: p})
	go p.loop()
	return p
}
func (p *Plugin) Close() {
	p.once.Do(func() {
		p.mu.Lock()
		p.closed = true
		close(p.stop)
		p.directory.invalidate()
		if p.cancel != nil {
			p.cancel()
		}
		p.mu.Unlock()
		p.managed.Close()
	})
}

// BindHostServices loads automatic-login state using the combined runtime's HostService connection.
func (p *Plugin) BindHostServices(ctx context.Context, host pluginv1.HostServiceClient) error {
	p.mu.Lock()
	if p.closed || p.running || p.initializing || host == nil {
		p.mu.Unlock()
		return errors.New("宿主存储未就绪或恢复任务正在运行")
	}
	p.initializing = true
	p.ready = false
	p.host = host
	p.mu.Unlock()

	err := p.runner.Load(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.initializing = false
	if err != nil {
		p.lastError = err.Error()
		return err
	}
	if p.closed {
		return errors.New("自动登录已停止")
	}
	p.state = p.runner.State
	p.lastError = ""
	p.ready = true
	if p.cfg.Enabled {
		p.next = time.Now().Add(startDelay)
	}
	return nil
}

func (p *Plugin) ValidateConfig(_ context.Context, r *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	c, err := config.Parse(r.ConfigJson)
	if err != nil {
		return &pluginv1.ValidateConfigResponse{Message: err.Error()}, nil
	}
	b, _ := json.Marshal(c)
	return &pluginv1.ValidateConfigResponse{Valid: true, NormalizedConfigJson: b, Message: "配置有效"}, nil
}

// ApplyConfig replaces the independently validated login settings. Reapplying the
// same settings, including during IQ actions, leaves the scheduled scan in place.
func (p *Plugin) ApplyConfig(c config.Config) {
	c.ActionCommand = config.ActionCommand{}
	p.mu.Lock()
	wasConfigured := p.configured
	p.configured = true
	if p.closed || reflect.DeepEqual(p.cfg, c) {
		p.mu.Unlock()
		return
	}
	wasEnabled := p.cfg.Enabled
	connectionChanged := p.cfg.AdminBaseURL != c.AdminBaseURL || p.cfg.AdminAPIKey != c.AdminAPIKey
	directoryChanged := directoryConfigChanged(p.cfg, c)
	if p.cancel != nil {
		p.cancel()
	}
	p.cfg = c
	if connectionChanged {
		p.actionJobs = []*warehouseJob{}
		p.platformRefreshedAt = ""
		if wasConfigured || p.state.AccountScope != recovery.ConnectionFingerprint(c) {
			p.state.Accounts = nil
		}
	}
	if directoryChanged {
		p.directory.invalidate()
		p.startDirectoryReadLocked(time.Now())
	}
	if c.Enabled {
		p.next = time.Now().Add(startDelay)
	} else {
		p.next = time.Time{}
	}
	p.mu.Unlock()

	if wasEnabled && !c.Enabled {
		p.managed.Close()
	}
}

func (p *Plugin) TestConfig(ctx context.Context, r *pluginv1.TestConfigRequest) (*pluginv1.TestConfigResponse, error) {
	c, err := config.Parse(r.ConfigJson)
	if err != nil {
		return &pluginv1.TestConfigResponse{Message: err.Error()}, nil
	}
	started := time.Now()
	if c.ManagedRuntime {
		return &pluginv1.TestConfigResponse{Success: true, Message: "批量格式有效；内置登录环境在启用巡检后自动启动，不需要额外服务"}, nil
	}
	api := recovery.NewLoginDirectory(c.LoginWorkerURL, c.LoginWorkerToken, c.AdminBaseURL, time.Duration(c.TimeoutSeconds)*time.Second)
	defer api.Close()
	if _, err := api.List(ctx); err != nil {
		return &pluginv1.TestConfigResponse{Message: err.Error(), LatencyMs: time.Since(started).Milliseconds()}, nil
	}
	return &pluginv1.TestConfigResponse{Success: true, Message: "账号目录读取成功；此测试不发起登录或修改凭据", LatencyMs: time.Since(started).Milliseconds()}, nil
}
func (p *Plugin) Health(context.Context, *pluginv1.HealthRequest) (*pluginv1.HealthResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, _ := os.Hostname()
	x := map[string]any{"enabled": p.cfg.Enabled, "running": p.running, "host_ready": p.ready, "hostname": h, "last_run": p.state.LastRun, "last_error": p.lastError, "checked": p.state.Checked, "candidates": p.state.Candidates, "history": p.state.History}
	if !p.next.IsZero() {
		x["next_run"] = p.next.Format(time.RFC3339)
	}
	x["runtime_status"] = p.managed.Status()
	x["runtime_id"] = p.runtimeID
	x["action_jobs"] = p.actionJobs
	x["platform_refreshed_at"] = p.platformRefreshedAt
	x["accounts"] = []recovery.AccountProfile(nil)
	if p.configured && p.state.AccountScope == recovery.ConnectionFingerprint(p.cfg) {
		x["accounts"] = p.state.Accounts
	}
	p.directory.appendStatus(x)
	b, _ := json.Marshal(x)
	return &pluginv1.HealthResponse{Healthy: true, Message: "插件进程运行中；授权恢复状态见配置页", StatusJson: string(b)}, nil
}
func (p *Plugin) loop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case now := <-t.C:
			p.tick(now)
		}
	}
}
func (p *Plugin) tick(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.startDirectoryReadLocked(now)
	c := p.cfg
	if p.closed || !p.ready || p.running || !c.Enabled || now.Before(p.next) {
		return
	}
	p.next = now.Add(time.Duration(c.IntervalSeconds) * time.Second)
	p.running = true
	p.lastError = ""
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	go func() {
		defer cancel()
		if c.ManagedRuntime {
			prepared, err := p.managed.Prepare(ctx, c)
			if err != nil {
				p.mu.Lock()
				p.running = false
				p.cancel = nil
				if ctx.Err() == nil {
					p.lastError = err.Error()
					p.next = time.Now().Add(time.Duration(c.CooldownMinutes) * time.Minute)
				}
				p.mu.Unlock()
				return
			}
			c = prepared
		}
		err := p.runner.Run(ctx, c)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.running = false
		p.cancel = nil
		if ctx.Err() != nil || p.closed {
			return
		}
		// Publish an immutable copy; the next run may trim or append history.
		p.state = p.runner.State
		p.state.History = append([]recovery.Record{}, p.runner.State.History...)
		if err != nil {
			p.lastError = err.Error()
		}
		if p.cfg.Enabled && p.next.Before(time.Now()) {
			p.next = time.Now().Add(time.Duration(p.cfg.IntervalSeconds) * time.Second)
		}
	}()
}

type hostStore struct{ p *Plugin }

func (s *hostStore) client() pluginv1.HostServiceClient {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return s.p.host
}
func (s *hostStore) Load(ctx context.Context) (recovery.State, error) {
	var state recovery.State
	h := s.client()
	if h == nil {
		return state, errors.New("宿主存储未连接")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "authrecovery", Key: "state.v1"})
	if err != nil {
		return state, errors.New("读取恢复状态失败")
	}
	if res.Found && (len(res.Value) > 240*1024 || json.Unmarshal(res.Value, &state) != nil) {
		return state, errors.New("恢复状态损坏，已暂停自动恢复")
	}
	return state, nil
}
func (s *hostStore) Save(ctx context.Context, state recovery.State) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(state)
	if len(b) > 240*1024 {
		snapshot := state
		snapshot.Accounts = nil
		b, err = json.Marshal(snapshot)
	}
	if err != nil || len(b) > 240*1024 {
		return errors.New("恢复状态超过存储上限")
	}
	h := s.client()
	if h == nil {
		return errors.New("宿主存储未连接")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = h.KVSet(ctx, &pluginv1.KVSetRequest{Namespace: "authrecovery", Key: "state.v1", Value: b})
	if err != nil {
		return errors.New("保存恢复状态失败")
	}
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if ctx.Err() != nil || s.p.closed || state.AccountScope != recovery.ConnectionFingerprint(s.p.cfg) {
		return context.Canceled
	}
	s.p.state = state
	s.p.state.History = append([]recovery.Record{}, state.History...)
	return nil
}
