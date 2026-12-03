package guard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hcplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"iqguard/internal/accountdirectory"
	"iqguard/internal/check"
	"iqguard/internal/config"
	"iqguard/internal/transport"
)

const ID = "local.iq-guard"
const Version = "0.3.23"
const Capability = "openai.oauth.outbound_transport.v1"

type Record struct {
	Time        string `json:"time"`
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Question    string `json:"question"`
	Answer      string `json:"answer"`
	Expected    string `json:"expected"`
	Passed      bool   `json:"passed"`
	Error       string `json:"error"`
	Action      string `json:"action"`
	LatencyMS   int64  `json:"latency_ms"`
	RoundID     string `json:"round_id"`
	RoundResult string `json:"round_result"`
	Skipped     bool   `json:"skipped,omitempty"`
}
type Quarantine struct {
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Reason      string `json:"reason"`
	Time        string `json:"time"`
	Pending     bool   `json:"pending"`
	Hidden      bool   `json:"hidden,omitempty"`
}
type State struct {
	LastRun        string         `json:"last_run"`
	LastWindow     string         `json:"last_window"`
	Digest         string         `json:"digest"`
	History        []Record       `json:"history"`
	Quarantined    []Quarantine   `json:"quarantined"`
	Failures       map[int64]int  `json:"failures"`
	LastJobID      string         `json:"last_job_id"`
	LastJobSource  string         `json:"last_job_source"`
	LastJobStatus  string         `json:"last_job_status"`
	ManualJobs     []ManualJob    `json:"manual_jobs"`
	ClearedRecords []recordsClear `json:"cleared_records,omitempty"`
}

type ManualJob struct {
	JobID  string `json:"job_id"`
	Status string `json:"status"`
	Error  string `json:"error"`
}
type Plugin struct {
	pluginv1.UnimplementedTransportPluginServer
	mu                        sync.Mutex
	config                    config.Config
	state                     State
	broker                    *hcplugin.GRPCBroker
	conn                      *grpc.ClientConn
	host                      pluginv1.HostServiceClient
	loaded                    bool
	running                   bool
	clearing                  bool
	configured                bool
	next                      time.Time
	started                   time.Time
	lastError                 string
	cancel                    context.CancelFunc
	stop                      chan struct{}
	stopOnce                  sync.Once
	transport                 *transport.Transport
	probe                     func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error)
	modelCheck                func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config) (string, error)
	readAccounts              func(context.Context, config.Config) (*directorySnapshot, error)
	accountRows               []AccountRow
	directoryTotal            *int
	directoryError            string
	directoryRefresh          time.Time
	directoryLastRead         time.Time
	directoryRefreshRequestID string
	directoryRefreshStatus    string
	directoryRefreshReceipts  map[string]struct{}
	directoryRunning          bool
	directoryCancel           context.CancelFunc
	modelDirectoryRevision    uint64
	modelConfirmations        map[int64]modelConfirmation
	directorySignatures       map[int64][32]byte
	directorySequence         uint64
	directoryApplied          uint64
	currentJobID              string
	runSource                 string
	runtimeID                 string
}

type AccountView struct {
	accountdirectory.DisplayFacts
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Platform    string `json:"platform"`
	AccountType string `json:"account_type"`
	Status      string `json:"status"`
	Schedulable bool   `json:"schedulable"`
}

type SkippedAccountView struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type Outcome struct {
	Passed bool
	Error  bool
}

// Evaluate applies the user-selected rule to a complete round, not to its first answer.
func Evaluate(policy, errorPolicy string, outcomes []Outcome) string {
	if len(outcomes) == 0 {
		return "error"
	}
	passed, wrong, unknown := 0, 0, 0
	for _, o := range outcomes {
		if o.Error {
			if errorPolicy == "fail_round" {
				wrong++
			} else {
				unknown++
			}
		} else if o.Passed {
			passed++
		} else {
			wrong++
		}
	}
	if policy == "any" {
		if passed > 0 {
			return "pass"
		}
		if unknown > 0 {
			return "error"
		}
		return "fail"
	}
	if wrong > 0 {
		return "fail"
	}
	if unknown > 0 {
		return "error"
	}
	return "pass"
}

func New() *Plugin {
	p := &Plugin{config: config.Default(), state: State{Failures: map[int64]int{}, History: []Record{}, Quarantined: []Quarantine{}}, started: time.Now(), stop: make(chan struct{}), transport: transport.New(), probe: check.Probe, modelCheck: check.CheckModel, readAccounts: readAdminAccounts}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic("generate runtime id")
	}
	p.runtimeID = hex.EncodeToString(id[:])
	go p.loop()
	return p
}
func (p *Plugin) Close() {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		close(p.stop)
		p.resetModelDirectoryLocked()
		if p.cancel != nil {
			p.cancel()
		}
		if p.conn != nil {
			p.conn.Close()
		}
		p.mu.Unlock()
		p.transport.Close()
	})
}
func (p *Plugin) SetHostBroker(b *hcplugin.GRPCBroker) { p.mu.Lock(); p.broker = b; p.mu.Unlock() }
func (p *Plugin) GetInfo(context.Context, *pluginv1.GetInfoRequest) (*pluginv1.GetInfoResponse, error) {
	return &pluginv1.GetInfoResponse{PluginId: ID, PluginVersion: Version, ProtocolVersion: 1, TransportApiVersion: 1, Capabilities: []string{Capability}}, nil
}
func (p *Plugin) InitHostServices(ctx context.Context, r *pluginv1.InitHostServicesRequest) (*pluginv1.InitHostServicesResponse, error) {
	p.mu.Lock()
	b := p.broker
	p.mu.Unlock()
	if b == nil || r.HostServiceApiVersion < 2 {
		return &pluginv1.InitHostServicesResponse{Ready: false, Message: "需要 HostService API v2"}, nil
	}
	conn, err := b.Dial(r.HostServiceId)
	if err != nil {
		return &pluginv1.InitHostServicesResponse{Ready: false, Message: "宿主服务连接失败"}, nil
	}
	p.mu.Lock()
	if p.conn != nil {
		p.conn.Close()
	}
	p.conn = conn
	p.mu.Unlock()
	if err = p.BindHostServices(ctx, pluginv1.NewHostServiceClient(conn)); err != nil {
		return &pluginv1.InitHostServicesResponse{Ready: false, Message: err.Error()}, nil
	}
	return &pluginv1.InitHostServicesResponse{Ready: true, Message: "账号目录和持久存储已连接"}, nil
}

// BindHostServices initializes IQ state on the connection owned by the plugin runtime.
func (p *Plugin) BindHostServices(ctx context.Context, host pluginv1.HostServiceClient) error {
	p.mu.Lock()
	p.host = host
	p.loaded = false
	p.resetModelDirectoryLocked()
	p.clearDirectoryLocked()
	p.mu.Unlock()
	if err := p.load(ctx); err != nil {
		p.setError(err.Error())
		return err
	}
	go p.refreshDirectory()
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
func (p *Plugin) ApplyConfig(ctx context.Context, r *pluginv1.ApplyConfigRequest) (*pluginv1.ApplyConfigResponse, error) {
	c, err := config.Parse(r.ConfigJson)
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
	}
	if c.RefreshRequestID != "" && c.RefreshRuntimeID == p.runtimeID {
		return p.applyDirectoryRefresh(ctx, c), nil
	}
	if c.ClearRecordsRequestID != "" && c.ClearRecordsRuntimeID == p.runtimeID {
		return p.applyRecordsClear(ctx, c), nil
	}
	jobID := "manual-" + c.ManualRequestID
	p.mu.Lock()
	submit := c.ManualRequestID != "" && p.runtimeID != "" && c.ManualRuntimeID == p.runtimeID && !p.manualJobSeenLocked(jobID)
	p.mu.Unlock()
	if submit {
		if err := p.checkManualRequest(ctx, c); err != nil {
			return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.RefreshRequestID != "" {
		if p.configured {
			return &pluginv1.ApplyConfigResponse{Message: "账号目录刷新请求不属于当前运行实例，请刷新页面后重试"}, nil
		}
		// A command saved by a previous process is inert at startup.
		c.RefreshRequestID, c.RefreshRuntimeID = "", ""
	}
	if p.clearing {
		return &pluginv1.ApplyConfigResponse{Message: "正在清空检测记录，请稍后重试"}, nil
	}
	if c.ClearRecordsRequestID != "" {
		if p.configured {
			if p.recordsClearSeenLocked(c) && sameClearConfig(c, p.config) {
				return &pluginv1.ApplyConfigResponse{Applied: true, Message: "检测记录已清空"}, nil
			}
			return &pluginv1.ApplyConfigResponse{Message: "清空记录请求不属于当前运行实例，请刷新后重试"}, nil
		}
		// Load saved settings from a previous process without executing its command.
		c.ClearRecordsRequestID, c.ClearRecordsRuntimeID, c.ClearRecordsKind = "", "", ""
	}
	// Targets and the run command arrive in one authenticated save operation.
	// A later administrator's save can never change this command's snapshot.
	submit = submit && !p.manualJobSeenLocked(jobID)
	if submit && c.Model != p.config.Model {
		return &pluginv1.ApplyConfigResponse{Message: "请先保存检测模型"}, nil
	}
	if submit && (p.running || p.directoryRefreshStatus == "running" || ctx.Err() != nil) {
		return &pluginv1.ApplyConfigResponse{Message: "已有检测任务或账号目录刷新正在运行，或请求已取消，未启动新任务"}, nil
	}
	previous := p.config
	previous.ManualAccountIDs = nil
	previous.ManualRequestID = ""
	previous.ManualRuntimeID = ""
	current := c
	current.ManualAccountIDs = nil
	current.ManualRequestID = ""
	current.ManualRuntimeID = ""
	a, _ := json.Marshal(previous)
	b, _ := json.Marshal(current)
	if string(a) != string(b) {
		if p.cancel != nil {
			p.cancel()
		}
		p.next = time.Time{}
	}
	connectionChanged := previous.AdminBaseURL != current.AdminBaseURL || previous.AdminAPIKey != current.AdminAPIKey
	if previous.Model != current.Model || connectionChanged {
		p.resetModelDirectoryLocked()
		if connectionChanged {
			p.clearDirectoryLocked()
		}
		go p.refreshDirectory()
	}
	p.config = c
	p.configured = true
	if submit {
		p.startJobLocked(c, jobID, "manual")
		return &pluginv1.ApplyConfigResponse{Applied: true, Message: "立即检测任务已提交"}, nil
	}
	return &pluginv1.ApplyConfigResponse{Applied: true, Message: "已保存；按计划自动检测"}, nil
}

func (p *Plugin) manualJobSeenLocked(id string) bool {
	for _, j := range p.state.ManualJobs {
		if j.JobID == id {
			return true
		}
	}
	return false
}

func (p *Plugin) checkManualRequest(ctx context.Context, c config.Config) error {
	p.mu.Lock()
	host, ready, busy := p.host, p.loaded, p.running || p.clearing || p.directoryRefreshStatus == "running"
	revision := p.modelDirectoryRevision
	p.mu.Unlock()
	if host == nil || !ready {
		return errors.New("HostService 未就绪，请先启用插件")
	}
	if busy {
		return errors.New("已有检测任务或账号目录刷新正在运行，请等待完成")
	}
	if c.DisableOnFailure && c.AdminAPIKey == "" {
		return errors.New("请先保存自动停调度所需的管理密钥，或关闭自动停调度")
	}
	if len(c.ManualAccountIDs) == 0 {
		return nil
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := p.readAccounts(qctx, c)
	if err != nil || r == nil {
		return errors.New("读取账号列表失败，未启动立即检测")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.modelDirectoryRevision != revision || c.Model != p.config.Model {
		return errors.New("账号目录或检测模型已变更，请刷新后重试")
	}
	return p.checkManualTargetsLocked(r.Accounts, c, "未启动立即检测")
}

func (p *Plugin) checkManualTargetsLocked(accounts []*pluginv1.AccountInfo, c config.Config, suffix string) error {
	available := make(map[int64]bool, len(accounts))
	now := time.Now()
	for _, a := range accounts {
		if eligible, _ := accountEligibility(a, now); eligible {
			available[a.Id] = true
		}
	}
	for _, id := range c.ManualAccountIDs {
		if !available[id] {
			return fmt.Errorf("账号 #%d 不存在或当前不可检测，%s", id, suffix)
		}
	}
	return nil
}

func (p *Plugin) TestConfig(ctx context.Context, r *pluginv1.TestConfigRequest) (*pluginv1.TestConfigResponse, error) {
	c, err := config.Parse(r.ConfigJson)
	if err != nil {
		return &pluginv1.TestConfigResponse{Message: err.Error()}, nil
	}
	if c.RefreshRequestID != "" {
		p.mu.Lock()
		defer p.mu.Unlock()
		_, accepted := p.directoryRefreshReceipts[c.RefreshRequestID]
		return &pluginv1.TestConfigResponse{
			Success: accepted && c.RefreshRuntimeID == p.runtimeID,
			Message: "账号目录刷新状态见平台账号", StatusJson: p.statusJSONLocked(""),
		}, nil
	}
	if c.ClearRecordsRequestID != "" {
		p.mu.Lock()
		defer p.mu.Unlock()
		return &pluginv1.TestConfigResponse{
			Success: p.recordsClearSeenLocked(c), Message: "清空记录请求的状态请查看检测记录",
			StatusJson: p.statusJSONLocked(""),
		}, nil
	}
	if c.ManualRequestID != "" {
		p.mu.Lock()
		defer p.mu.Unlock()
		id := "manual-" + c.ManualRequestID
		seen := p.manualJobSeenLocked(id)
		return &pluginv1.TestConfigResponse{Success: seen, Message: "立即检测请求的状态请查看巡检面板", StatusJson: p.statusJSONLocked(id)}, nil
	}
	// Validate selected targets so an unavailable account cannot silently turn
	// into an all-account operation. Stopped accounts remain eligible for checks.
	if err := p.checkManualRequest(ctx, c); err != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		return &pluginv1.TestConfigResponse{Message: err.Error(), StatusJson: p.statusJSONLocked("")}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.host == nil || !p.loaded {
		return &pluginv1.TestConfigResponse{Message: "HostService 未就绪，请检查宿主版本与插件绑定"}, nil
	}
	if c.DisableOnFailure && c.AdminAPIKey == "" {
		return &pluginv1.TestConfigResponse{Message: "自动停调度已开启，请先保存管理密钥，或关闭自动停调度后再检测"}, nil
	}
	if p.running || p.clearing || p.directoryRefreshStatus == "running" {
		return &pluginv1.TestConfigResponse{Message: "已有检测任务或账号目录刷新正在运行，请等待当前任务完成", StatusJson: p.statusJSONLocked("")}, nil
	}
	var nonce [16]byte
	if ctx.Err() != nil {
		return &pluginv1.TestConfigResponse{Message: "检测请求已取消，未启动任务"}, nil
	}
	if _, err := rand.Read(nonce[:]); err != nil {
		return &pluginv1.TestConfigResponse{Message: "创建检测任务失败"}, nil
	}
	if c.Model != p.config.Model {
		return &pluginv1.TestConfigResponse{Message: "请先保存并确认检测模型"}, nil
	}
	jobID := "manual-" + hex.EncodeToString(nonce[:])
	p.startJobLocked(c, jobID, "manual")
	return &pluginv1.TestConfigResponse{Success: true, Message: "立即检测任务已提交，正在后台执行；请在巡检状态和历史中查看结果", StatusJson: p.statusJSONLocked(jobID)}, nil
}
func (p *Plugin) Health(context.Context, *pluginv1.HealthRequest) (*pluginv1.HealthResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return &pluginv1.HealthResponse{Healthy: true, Message: "运行正常；检测结果见状态面板", StatusJson: p.statusJSONLocked("")}, nil
}
func (p *Plugin) statusJSONLocked(jobID string) string {
	visible := make([]Quarantine, 0, len(p.state.Quarantined))
	for _, record := range p.state.Quarantined {
		if !record.Hidden {
			visible = append(visible, record)
		}
	}
	x := map[string]any{"running": p.running, "enabled": p.config.Enabled, "last_run": p.state.LastRun, "last_error": p.lastError, "history": p.state.History, "quarantined": visible, "host_ready": p.host != nil && p.loaded, "hostname": hostname(), "directory_error": p.directoryError, "run_source": p.runSource, "current_job_id": p.currentJobID, "last_job_id": p.state.LastJobID, "last_job_source": p.state.LastJobSource, "last_job_status": p.state.LastJobStatus}
	x["directory_total"] = p.directoryTotal
	x["directory_loading"] = p.directoryRunning
	x["directory_refresh_request_id"] = p.directoryRefreshRequestID
	x["directory_refresh_status"] = p.directoryRefreshStatus
	x["directory_last_read"] = ""
	if !p.directoryLastRead.IsZero() {
		x["directory_last_read"] = p.directoryLastRead.UTC().Format(time.RFC3339Nano)
	}
	rows := p.accountRowsLocked()
	var ready []AccountView
	var skipped []SkippedAccountView
	if rows != nil {
		ready = make([]AccountView, 0, len(rows))
		skipped = make([]SkippedAccountView, 0)
		for _, row := range rows {
			if row.CanCheck {
				ready = append(ready, row.AccountView)
			} else {
				skipped = append(skipped, SkippedAccountView{ID: row.ID, Name: row.Name, Reason: row.SkipReason})
			}
		}
	}
	x["accounts"], x["skipped_accounts"], x["account_rows"] = ready, skipped, rows
	if n := len(p.state.ClearedRecords); n > 0 {
		last := p.state.ClearedRecords[n-1]
		x["last_clear_records_request_id"] = last.RequestID
		x["last_clear_records_kind"] = last.Kind
	}
	x["runtime_id"] = p.runtimeID
	jobs := append([]ManualJob{}, p.state.ManualJobs...)
	if p.running {
		if p.currentJobID == p.state.LastJobID {
			x["last_job_status"] = "running"
		}
		for i := range jobs {
			if jobs[i].JobID == p.currentJobID {
				jobs[i].Status = "running"
			}
		}
	}
	x["manual_jobs"] = jobs
	if jobID != "" {
		x["job_id"] = jobID
	}
	if !p.next.IsZero() {
		x["next_run"] = p.next.Format(time.RFC3339)
	}
	b, _ := json.Marshal(x)
	return string(b)
}
func (p *Plugin) Forward(s pluginv1.TransportPlugin_ForwardServer) error {
	return p.transport.Forward(s)
}
func hostname() string              { h, _ := os.Hostname(); return h }
func (p *Plugin) setError(s string) { p.mu.Lock(); p.lastError = s; p.mu.Unlock() }
func (p *Plugin) load(ctx context.Context) error {
	p.mu.Lock()
	h := p.host
	p.mu.Unlock()
	if h == nil {
		return errors.New("HostService 未连接")
	}
	r, err := h.KVGet(ctx, &pluginv1.KVGetRequest{Namespace: "iqguard", Key: "state.v1"})
	if err != nil {
		return errors.New("无法读取巡检历史；暂停执行")
	}
	s := State{Failures: map[int64]int{}, History: []Record{}, Quarantined: []Quarantine{}}
	if r.Found {
		if len(r.Value) > 256*1024 || json.Unmarshal(r.Value, &s) != nil {
			return errors.New("巡检历史损坏；暂停执行")
		}
	}
	if s.Failures == nil {
		s.Failures = map[int64]int{}
	}
	if s.LastJobStatus == "running" {
		s.LastJobStatus = "interrupted"
	}
	for i := range s.ManualJobs {
		if s.ManualJobs[i].Status == "running" {
			s.ManualJobs[i].Status = "interrupted"
			s.ManualJobs[i].Error = "插件进程重启，任务已中断"
		}
	}
	p.mu.Lock()
	p.state = s
	p.loaded = true
	p.mu.Unlock()
	return nil
}
func (p *Plugin) persist(ctx context.Context) error {
	p.mu.Lock()
	h := p.host
	for len(p.state.History) > p.config.MaxHistory {
		p.state.History = p.state.History[1:]
	}
	if len(p.state.Quarantined) > 200 {
		p.state.Quarantined = p.state.Quarantined[len(p.state.Quarantined)-200:]
	}
	b, _ := json.Marshal(p.state)
	for len(b) > 240*1024 && len(p.state.History) > 0 {
		p.state.History = p.state.History[1:]
		b, _ = json.Marshal(p.state)
	}
	p.mu.Unlock()
	return storeState(ctx, h, b)
}

func storeState(ctx context.Context, h pluginv1.HostServiceClient, b []byte) error {
	if h == nil {
		return errors.New("HostService 未连接")
	}
	if len(b) > 256*1024 {
		return errors.New("状态超出存储上限，暂停执行")
	}
	_, err := h.KVSet(ctx, &pluginv1.KVSetRequest{Namespace: "iqguard", Key: "state.v1", Value: b})
	if err != nil {
		return errors.New("保存巡检状态失败")
	}
	return nil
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
			p.mu.Lock()
			refresh := p.host != nil && p.loaded && !p.directoryRunning && now.Sub(p.directoryRefresh) > 30*time.Second
			p.mu.Unlock()
			if refresh {
				go p.refreshDirectory()
			}
		}
	}
}

func (p *Plugin) clearDirectoryLocked() {
	p.accountRows = nil
	p.directoryTotal = nil
	p.directoryLastRead = time.Time{}
	p.directorySignatures = nil
	p.modelConfirmations = nil
	p.directoryError = "读取账号列表失败；请检查宿主管理地址、密钥和账号读取权限"
}

func (p *Plugin) cacheDirectoryLocked(r *directorySnapshot, now time.Time) {
	total := len(r.Accounts)
	p.directoryTotal = &total
	p.directoryLastRead = now
	p.accountRows = make([]AccountRow, 0, total)
	signatures := make(map[int64][32]byte, total)
	for _, a := range r.Accounts {
		eligible, schedulingEnabled, state, reason := accountEligibilityState(a, now)
		view := AccountView{}
		if a != nil {
			view = AccountView{
				ID: a.Id, Name: short(a.Name, 120), Platform: a.Platform, AccountType: a.AccountType,
				Status: a.Status, Schedulable: schedulingEnabled, DisplayFacts: r.DisplayFacts[a.Id],
			}
		}
		signature := accountDirectorySignature(a)
		if eligible {
			signatures[view.ID] = signature
		}
		p.accountRows = append(p.accountRows, AccountRow{AccountView: view, CanCheck: eligible, State: state, SkipReason: reason, directorySignature: signature})
	}
	for id, confirmation := range p.modelConfirmations {
		if signatures[id] != confirmation.signature {
			delete(p.modelConfirmations, id)
		}
	}
	p.directorySignatures = signatures
	p.directoryError = ""
}

func (p *Plugin) tick(now time.Time) {
	p.mu.Lock()
	c := p.config
	if !c.Enabled || p.host == nil || !p.loaded || p.running || p.clearing || p.directoryRefreshStatus == "running" {
		p.mu.Unlock()
		return
	}
	if now.Before(p.started.Add(60 * time.Second)) {
		p.mu.Unlock()
		return
	}
	s, err := c.Cron()
	if err != nil {
		p.lastError = err.Error()
		p.mu.Unlock()
		return
	}
	if p.next.IsZero() {
		p.next = s.Next(now)
		// On restart retain a future interval due time, but never replay missed rounds.
		if c.ScheduleMode == "interval" && p.state.LastWindow != "" {
			if previous, err := time.Parse(time.RFC3339, p.state.LastWindow); err == nil {
				candidate := s.Next(previous)
				if candidate.After(now) {
					p.next = candidate
				}
			}
		}
		p.mu.Unlock()
		return
	}
	if now.Before(p.next) {
		p.mu.Unlock()
		return
	}
	window := p.next.UTC().Format(time.RFC3339)
	p.next = s.Next(now)
	if window == p.state.LastWindow {
		p.mu.Unlock()
		return
	}
	p.startJobLocked(c, window, "scheduled")
	p.mu.Unlock()
}

// Both entry points share this gate; an RPC timeout must not cancel a long round.
// UI verifies the returned job ID against the host's registered runtime status.
func (p *Plugin) startJobLocked(c config.Config, jobID, source string) {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.running = true
	p.currentJobID = jobID
	p.runSource = source
	p.lastError = ""
	p.state.LastJobID = jobID
	p.state.LastJobSource = source
	p.state.LastJobStatus = "running"
	if source == "manual" {
		p.state.ManualJobs = append(p.state.ManualJobs, ManualJob{JobID: jobID, Status: "running"})
		if len(p.state.ManualJobs) > 100 {
			p.state.ManualJobs = p.state.ManualJobs[len(p.state.ManualJobs)-100:]
		}
	}
	go func() {
		defer cancel()
		err := p.run(ctx, c, jobID)
		p.mu.Lock()
		if err != nil {
			p.lastError = err.Error()
			p.state.LastJobStatus = "error"
		} else {
			p.state.LastJobStatus = "done"
		}
		for i := range p.state.ManualJobs {
			j := &p.state.ManualJobs[i]
			if j.JobID == jobID {
				j.Status = p.state.LastJobStatus
				if err != nil {
					j.Error = err.Error()
				}
			}
		}
		p.mu.Unlock()
		storeCtx, storeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		storeErr := p.persist(storeCtx)
		storeCancel()
		p.mu.Lock()
		if storeErr != nil {
			p.lastError = storeErr.Error()
			p.state.LastJobStatus = "error"
			for i := range p.state.ManualJobs {
				j := &p.state.ManualJobs[i]
				if j.JobID == jobID {
					j.Status = "error"
					j.Error = storeErr.Error()
				}
			}
		}
		p.running = false
		p.currentJobID = ""
		p.runSource = ""
		p.mu.Unlock()
	}()
}
func short(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
func (p *Plugin) addRecord(r Record) {
	p.mu.Lock()
	p.state.History = append(p.state.History, r)
	if len(p.state.History) > p.config.MaxHistory {
		p.state.History = p.state.History[1:]
	}
	p.mu.Unlock()
}
func (p *Plugin) setRoundAction(account int64, window, result, action string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.state.History {
		r := &p.state.History[i]
		if r.AccountID == account && r.RoundID == window {
			r.RoundResult = result
			r.Action = action
		}
	}
}
func fingerprint(c config.Config) string {
	b, _ := json.Marshal(struct {
		Model     string
		Questions []config.Question
		Threshold int
		Policy    string
		Errors    string
	}{c.Model, c.Questions, c.ConsecutiveFailures, c.QuestionPolicy, c.RequestErrorPolicy})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (p *Plugin) run(ctx context.Context, c config.Config, window string) error {
	p.mu.Lock()
	h, revision := p.host, p.modelDirectoryRevision
	digest := fingerprint(c)
	if p.state.Digest != digest {
		p.state.Failures = map[int64]int{}
		p.state.Digest = digest
	}
	if !strings.HasPrefix(window, "manual-") {
		p.state.LastWindow = window
	}
	p.state.LastRun = time.Now().Format(time.RFC3339)
	p.lastError = ""
	p.mu.Unlock()
	// Write the window BEFORE any upstream request. Fail closed if persistence fails.
	storeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := p.persist(storeCtx)
	cancel()
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.directorySequence++
	sequence := p.directorySequence
	p.mu.Unlock()
	queryCtx, qcancel := context.WithTimeout(ctx, 15*time.Second)
	accounts, err := p.readAccounts(queryCtx, c)
	qcancel()
	p.mu.Lock()
	if ctx.Err() != nil || p.modelDirectoryRevision != revision || sequence < p.directoryApplied {
		p.mu.Unlock()
		return context.Canceled
	}
	p.applyDirectoryLocked(sequence, accounts, err)
	if err != nil || accounts == nil {
		p.mu.Unlock()
		return errors.New("读取账号目录失败")
	}
	if strings.HasPrefix(window, "manual-") && len(c.ManualAccountIDs) > 0 {
		if err := p.checkManualTargetsLocked(accounts.Accounts, c, "本次立即检测未执行"); err != nil {
			p.mu.Unlock()
			return err
		}
	}
	p.mu.Unlock()
	adminClient, err := check.Client("")
	if err != nil {
		return err
	}
	defer adminClient.CloseIdleConnections()
	admin := check.Admin{Client: adminClient, BaseURL: c.AdminBaseURL, Key: c.AdminAPIKey}
	manualTargets := map[int64]bool{}
	if strings.HasPrefix(window, "manual-") {
		for _, id := range c.ManualAccountIDs {
			manualTargets[id] = true
		}
	}
accountLoop:
	for _, a := range accounts.Accounts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		eligible, schedulingEnabled := accountEligibility(a, time.Now())
		if !eligible {
			if manualTargets[a.GetId()] {
				return stoppedManualTarget(a.Id)
			}
			continue
		}
		if len(manualTargets) > 0 && !manualTargets[a.Id] {
			continue
		}
		// Keep unresolved stops until a passing round verifies the live switch.
		// A directory snapshot may predate a stop submitted by this plugin.
		signature := accountDirectorySignature(a)
		p.mu.Lock()
		if p.directorySignatures[a.Id] != signature || p.modelDirectoryRevision != revision {
			p.mu.Unlock()
			if manualTargets[a.Id] {
				return stoppedManualTarget(a.Id)
			}
			continue
		}
		trackedStop := false
		for _, x := range p.state.Quarantined {
			if x.AccountID == a.Id {
				trackedStop = true
				break
			}
		}
		p.mu.Unlock()
		outcomes := make([]Outcome, 0, len(c.Questions))
		probeConfig := c
		modelChecked := false
		var checkedIdentity [32]byte
		for _, q := range c.Questions {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r := Record{Time: time.Now().Format(time.RFC3339), AccountID: a.Id, AccountName: short(a.Name, 120), Question: q.Name, Expected: short(q.Answer, 500), RoundID: window}
			start := time.Now()
			probeCtx, pcancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
			identity, probeErr := resolveCheckIdentity(probeCtx, h, a.Id)
			var identitySignature [32]byte
			if probeErr == nil {
				identitySignature = outboundIdentitySignature(identity)
			}
			if probeErr == nil && (!modelChecked || identitySignature != checkedIdentity) {
				pcancel()
				modelCtx, cancel := context.WithTimeout(ctx, modelConfirmationTimeout)
				var model string
				model, probeErr = p.modelCheck(modelCtx, identity, c)
				if probeErr == nil {
					probeErr = modelCtx.Err()
				}
				cancel()
				if probeErr == nil && strings.TrimSpace(model) == "" {
					probeErr = errors.New("模型权限未确认：账号未返回可用模型 ID")
				}
				if probeErr == nil && ctx.Err() == nil {
					modelChecked = true
					checkedIdentity = identitySignature
					probeConfig.Model = model
					p.recordModelConfirmation(a.Id, signature, identitySignature, c.Model, revision, start, true)
				}
				// The model catalog lookup must not consume the question's timeout.
				probeCtx, pcancel = context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
			}
			var answer string
			if probeErr == nil && ctx.Err() == nil {
				p.mu.Lock()
				ready, _ := p.modelReadinessLocked(a.Id, signature, c.Model, time.Now())
				current := ready && p.modelDirectoryRevision == revision && p.directorySignatures[a.Id] == signature && p.modelConfirmations[a.Id].identity == checkedIdentity
				p.mu.Unlock()
				if !current {
					pcancel()
					if manualTargets[a.Id] {
						return stoppedManualTarget(a.Id)
					}
					continue accountLoop
				}
				answer, probeErr = p.probe(probeCtx, identity, probeConfig, q)
			} else if probeErr != nil {
				modelChecked = false
			}
			pcancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			modelUnavailable := check.IsModelUnavailable(probeErr)
			if !modelChecked || modelUnavailable {
				p.recordModelConfirmation(a.Id, signature, identitySignature, c.Model, revision, time.Now(), false)
				reason := probeErr.Error()
				if modelChecked && modelUnavailable {
					reason = "上游拒绝使用当前检测模型：" + reason
				}
				if err := p.recordModelSkip(ctx, a, window, reason, time.Since(start)); err != nil {
					return err
				}
				continue accountLoop
			}
			r.LatencyMS = time.Since(start).Milliseconds()
			if probeErr != nil {
				r.Error = probeErr.Error()
				r.Action = "请求失败，等待整轮判定"
				outcomes = append(outcomes, Outcome{Error: true})
				p.addRecord(r)
				continue
			}
			r.Answer = short(answer, 1000)
			r.Passed = q.Matches(answer)
			if !r.Passed {
				r.Action = "答案不匹配"
			} else {
				r.Action = "通过"
			}
			outcomes = append(outcomes, Outcome{Passed: r.Passed})
			p.addRecord(r)
		}
		verdict := Evaluate(c.QuestionPolicy, c.RequestErrorPolicy, outcomes)
		allPassed := verdict == "pass"
		requestError := verdict == "error"
		if allPassed {
			p.setRoundAction(a.Id, window, verdict, "本轮通过")
		} else if requestError {
			p.setRoundAction(a.Id, window, verdict, "本轮请求异常：仅记录，重置连续错答，不停止调度")
		}
		p.mu.Lock()
		if allPassed || requestError {
			delete(p.state.Failures, a.Id)
		} else {
			p.state.Failures[a.Id]++
		}
		failures := p.state.Failures[a.Id]
		p.mu.Unlock()
		if allPassed && c.DisableOnFailure && (trackedStop || !schedulingEnabled) {
			if err := p.restoreScheduling(ctx, admin, a, window); err != nil {
				return err
			}
		} else if !allPassed && !requestError && failures >= c.ConsecutiveFailures && c.DisableOnFailure {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Persist the action intent before changing the scheduling state so a
			// crash or an ambiguous POST cannot silently lose the operation.
			p.mu.Lock()
			keptIntent := p.state.Quarantined[:0]
			for _, x := range p.state.Quarantined {
				if x.AccountID != a.Id {
					keptIntent = append(keptIntent, x)
				}
			}
			p.state.Quarantined = keptIntent
			p.state.Quarantined = append(p.state.Quarantined, Quarantine{AccountID: a.Id, AccountName: short(a.Name, 120), Reason: "达到错答阈值，停调度操作待提交 / 核验", Time: time.Now().Format(time.RFC3339), Pending: true})
			p.mu.Unlock()
			storeCtx, scancel := context.WithTimeout(ctx, 10*time.Second)
			err = p.persist(storeCtx)
			scancel()
			if err != nil {
				return err
			}
			actCtx, acancel := context.WithTimeout(ctx, 20*time.Second)
			err = admin.Disable(actCtx, a.Id)
			acancel()
			p.mu.Lock()
			last := len(p.state.Quarantined) - 1
			if err == nil || errors.Is(err, check.ErrAlreadyStopped) {
				p.state.Quarantined[last].Reason = fmt.Sprintf("连续 %d 轮答案不匹配；已停止调度并核验", failures)
				if errors.Is(err, check.ErrAlreadyStopped) {
					p.state.Quarantined[last].Reason = err.Error()
				}
				p.state.Quarantined[last].Pending = false
				delete(p.state.Failures, a.Id)
			} else {
				p.state.Quarantined[last].Reason = err.Error()
			}
			p.mu.Unlock()
			action := "已停止调度（管理 API 已核验）"
			if errors.Is(err, check.ErrAlreadyStopped) {
				action = "本轮未通过；账号原已停止调度，本轮未修改"
			} else if err != nil {
				action = "停止调度失败：" + err.Error()
				if errors.Is(err, check.ErrUnverified) {
					action = "停止调度待核验：" + err.Error()
				}
				p.setError(action)
			}
			p.setRoundAction(a.Id, window, verdict, action)
		} else if !allPassed && !requestError {
			action := fmt.Sprintf("本轮未通过；连续失败 %d/%d", failures, c.ConsecutiveFailures)
			if !c.DisableOnFailure {
				action += "；仅记录"
			}
			p.setRoundAction(a.Id, window, verdict, action)
		}
		storeCtx, scancel := context.WithTimeout(ctx, 10*time.Second)
		err = p.persist(storeCtx)
		scancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func stoppedManualTarget(id int64) error {
	return fmt.Errorf("账号 #%d 当前不可检测，已停止本次立即检测", id)
}

func (p *Plugin) recordModelSkip(ctx context.Context, account *pluginv1.AccountInfo, window, reason string, latency time.Duration) error {
	action := "已跳过模型检测：" + short(reason, 800)
	p.setRoundAction(account.Id, window, "skipped", action)
	p.addRecord(Record{Time: time.Now().Format(time.RFC3339), AccountID: account.Id, AccountName: short(account.Name, 120), Question: "模型可用性检查", Action: action, RoundID: window, RoundResult: "skipped", Skipped: true, LatencyMS: latency.Milliseconds()})
	storeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return p.persist(storeCtx)
}

func (p *Plugin) restoreScheduling(ctx context.Context, admin check.Admin, account *pluginv1.AccountInfo, window string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Save the intent first, so interrupted or ambiguous restores remain visible.
	p.mu.Lock()
	kept := p.state.Quarantined[:0]
	for _, x := range p.state.Quarantined {
		if x.AccountID != account.Id {
			kept = append(kept, x)
		}
	}
	p.state.Quarantined = append(kept, Quarantine{AccountID: account.Id, AccountName: short(account.Name, 120), Reason: "本轮通过，恢复调度待提交 / 核验", Time: time.Now().Format(time.RFC3339), Pending: true})
	p.mu.Unlock()
	storeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := p.persist(storeCtx)
	cancel()
	if err != nil {
		return err
	}
	actCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = admin.Restore(actCtx, account.Id)
	cancel()
	action := "本轮通过；已恢复调度（管理 API 已核验）"
	if errors.Is(err, check.ErrAlreadyEnabled) {
		action = "本轮通过；账号调度已开启（管理 API 已核验）"
	} else if err != nil {
		action = "本轮通过；恢复调度失败：" + err.Error()
		if errors.Is(err, check.ErrRestoreUnverified) {
			action = "本轮通过；恢复调度待核验：" + err.Error()
		}
		p.setError(action)
	}
	p.mu.Lock()
	kept = p.state.Quarantined[:0]
	for _, x := range p.state.Quarantined {
		if x.AccountID != account.Id {
			kept = append(kept, x)
		} else if err != nil && !errors.Is(err, check.ErrAlreadyEnabled) {
			x.Reason = action
			kept = append(kept, x)
		}
	}
	p.state.Quarantined = kept
	p.mu.Unlock()
	p.setRoundAction(account.Id, window, "pass", action)
	return nil
}

// Ensure opaque errors never accidentally expose a configured administrator key.
func Redact(s, key string) string {
	if key != "" {
		return strings.ReplaceAll(s, key, "[redacted]")
	}
	return s
}
