package plugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/recovery"
)

const warehouseJobLimit = 48

type warehouseJob struct {
	RequestID  string                 `json:"request_id"`
	Email      string                 `json:"email"`
	AccountID  int64                  `json:"account_id,omitempty"`
	Action     string                 `json:"action"`
	Status     string                 `json:"status"`
	Message    string                 `json:"message,omitempty"`
	Result     *recovery.ActionResult `json:"result,omitempty"`
	FinishedAt string                 `json:"finished_at,omitempty"`
}

func newWarehouseRuntimeID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(id[:])
}

// ApplyAction handles a live command against the applied settings. On startup a
// command left in persisted settings is inert so the ordinary settings can load.
func (p *Plugin) ApplyAction(ctx context.Context, c config.Config) (bool, error) {
	command := c.ActionCommand
	if command.RequestID == "" {
		return false, nil
	}
	c.ActionCommand = config.ActionCommand{}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtimeID == "" || command.RuntimeID != p.runtimeID {
		if !p.configured {
			return false, nil
		}
		return true, errors.New("掉线巡检运行实例已变化，请刷新页面后重试")
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if p.closed || !p.ready || !p.configured {
		return true, errors.New("掉线巡检尚未连接宿主服务")
	}
	if !reflect.DeepEqual(c, p.cfg) {
		return true, errors.New("请先保存账号仓库和掉线巡检设置，再执行操作")
	}
	if previous, exists := p.actionReceipts[command.RequestID]; exists {
		if previous != command {
			return true, errors.New("账号仓库操作编号已使用")
		}
		return true, nil
	}
	if p.running {
		return true, errors.New("掉线巡检或账号仓库操作正在运行")
	}
	if len(p.actionReceipts) >= 16384 {
		return true, errors.New("账号仓库操作已达到本次运行上限")
	}
	var selected config.LoginAccount
	for _, account := range c.LoginAccounts {
		if strings.EqualFold(account.Email, command.Email) {
			selected = account
			break
		}
	}
	if command.Type != "refresh" && selected.Email == "" {
		return true, errors.New("请先保存对应的账号仓库凭据")
	}
	if c.AdminAPIKey == "" {
		return true, errors.New("请先配置宿主管理密钥")
	}
	if command.Type == "login" && !c.ManagedRuntime && len(c.LoginWorkerToken) < 24 {
		return true, errors.New("登录执行器令牌至少需要 24 字符")
	}
	job := &warehouseJob{RequestID: command.RequestID, Email: command.Email, Action: command.Type, Status: "running"}
	if command.Type == "plan" || command.Type == "usage" {
		for _, account := range p.directory.rows {
			if strings.EqualFold(account.Email, command.Email) {
				if job.AccountID != 0 {
					job.AccountID = 0
					break
				}
				job.AccountID = account.ID
			}
		}
	}
	p.actionReceipts[command.RequestID] = command
	if len(p.actionJobs) == warehouseJobLimit {
		copy(p.actionJobs, p.actionJobs[1:])
		p.actionJobs[len(p.actionJobs)-1] = job
	} else {
		p.actionJobs = append(p.actionJobs, job)
	}
	// Only the selected account goes to a manually started login worker.
	if command.Type != "refresh" {
		c.LoginAccounts = []config.LoginAccount{selected}
	} else {
		emails := make([]config.LoginAccount, len(c.LoginAccounts))
		for i, account := range c.LoginAccounts {
			emails[i].Email = account.Email
		}
		c.LoginAccounts = emails
	}
	workCtx, cancel := context.WithCancel(context.Background())
	p.running = true
	p.cancel = cancel
	if command.Type == "refresh" {
		p.directory.invalidate()
		p.directory.loading = true
		p.directory.cancel = cancel
	}
	go p.runAction(workCtx, cancel, c, job, p.directory.generation)
	return true, nil
}

func (p *Plugin) runAction(ctx context.Context, cancel context.CancelFunc, c config.Config, job *warehouseJob, directoryGeneration uint64) {
	defer cancel()
	var result recovery.ActionResult
	var message string
	var err error
	var rows []recovery.PlatformAccount
	var profiles []recovery.AccountProfile
	var checkedAt time.Time
	if job.Action == "refresh" {
		rows, profiles, checkedAt, err = recovery.ReadFreshPlatformAccounts(ctx, c)
		result.Profiles = profiles
		message = "平台账号已刷新"
		failed := 0
		for _, profile := range profiles {
			if profile.StatusSource == "upstream_quota_unavailable" {
				failed++
			}
		}
		if failed > 0 {
			message = fmt.Sprintf("平台账号已刷新；%d 个账号实时查询失败，请检查账号授权或上游连接", failed)
		}
	} else if job.Action == "login" {
		c, err = p.managed.PrepareManual(ctx, c)
		if err == nil {
			result, err = recovery.LoginWarehouseAccount(ctx, c, job.RequestID, job.Email)
		} else {
			err = errors.New("内置登录执行器启动失败，请检查运行环境")
		}
		if c.ManagedRuntime {
			p.managed.Close()
		}
		message = "登录完成，已提交 OAuth 授权"
	} else {
		result, err = recovery.ReadWarehouseAccount(ctx, c, job.Email, job.Action)
		message = "套餐查询完成"
		if job.Action == "usage" {
			message = "用量查询完成"
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = false
	p.cancel = nil
	job.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if ctx.Err() != nil || p.closed {
		if job.Action == "refresh" && p.directory.generation == directoryGeneration {
			p.directory.invalidate()
			p.startDirectoryReadLocked(time.Now())
		}
		job.Status = "failed"
		job.Message = "配置已变更或插件已停止，操作结果待核验"
		return
	}
	job.Result = &result
	if job.Action == "refresh" {
		p.directory.finishRead(rows, checkedAt, err, c.IntervalSeconds)
	}
	if err != nil {
		job.Status, job.Message = "failed", err.Error()
	} else {
		job.Status, job.Message = "done", message
	}
	if job.Action == "login" {
		p.directory.invalidate()
		p.startDirectoryReadLocked(time.Now())
	}
}
