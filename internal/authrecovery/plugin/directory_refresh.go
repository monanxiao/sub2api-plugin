package plugin

import (
	"context"
	"errors"

	"iqguard/internal/authrecovery/config"
)

// RequestDirectoryRefresh starts a directory read with the currently applied settings.
func (p *Plugin) RequestDirectoryRefresh(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.closed || !p.ready || !p.configured {
		return errors.New("掉线巡检尚未连接宿主服务")
	}
	if p.runtimeID == "" {
		return errors.New("无法识别掉线巡检运行实例")
	}
	if p.running {
		if n := len(p.actionJobs); n > 0 {
			job := p.actionJobs[n-1]
			if job.Action == "refresh" && job.Status == "running" {
				return nil
			}
		}
		return errors.New("掉线巡检或账号仓库操作正在运行")
	}
	requestID := newWarehouseRuntimeID()
	if requestID == "" {
		return errors.New("创建平台账号刷新任务失败")
	}
	_, err := p.applyActionLocked(ctx, p.cfg, config.ActionCommand{
		RequestID: requestID, RuntimeID: p.runtimeID, Type: "refresh",
	})
	return err
}
