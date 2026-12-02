package guard

import (
	"context"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const maxDirectoryRefreshReceipts = 16384

func (p *Plugin) applyDirectoryRefresh(ctx context.Context, c config.Config) *pluginv1.ApplyConfigResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.stop:
		return &pluginv1.ApplyConfigResponse{Message: "插件进程已关闭"}
	default:
	}
	if p.host == nil || !p.loaded || !p.configured {
		return &pluginv1.ApplyConfigResponse{Message: "HostService 或已保存配置未就绪，请刷新页面后重试"}
	}
	if !sameClearConfig(c, p.config) {
		return &pluginv1.ApplyConfigResponse{Message: "已保存配置发生变化，请刷新页面后重新读取账号目录"}
	}
	if _, exists := p.directoryRefreshReceipts[c.RefreshRequestID]; exists {
		return &pluginv1.ApplyConfigResponse{Applied: true, Message: "账号目录刷新请求已接收"}
	}
	if p.running || p.clearing || p.directoryRefreshStatus == "running" {
		return &pluginv1.ApplyConfigResponse{Message: "检测、清空记录或账号目录刷新正在执行，请等待完成"}
	}
	if ctx.Err() != nil {
		return &pluginv1.ApplyConfigResponse{Message: "账号目录刷新请求已取消"}
	}
	if len(p.directoryRefreshReceipts) >= maxDirectoryRefreshReceipts {
		return &pluginv1.ApplyConfigResponse{Message: "账号目录刷新已达到本次运行上限"}
	}
	if p.directoryRefreshReceipts == nil {
		p.directoryRefreshReceipts = make(map[string]struct{})
	}
	p.directoryRefreshReceipts[c.RefreshRequestID] = struct{}{}
	p.resetModelDirectoryLocked()
	p.clearDirectoryLocked()
	p.directoryError = ""
	p.directoryRefreshRequestID = c.RefreshRequestID
	p.directoryRefreshStatus = "running"
	read := p.beginDirectoryReadLocked(true)
	go read()
	return &pluginv1.ApplyConfigResponse{Applied: true, Message: "账号目录刷新请求已接收"}
}
