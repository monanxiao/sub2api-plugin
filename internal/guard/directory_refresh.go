package guard

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const maxDirectoryRefreshReceipts = 16384

// RequestDirectoryRefresh starts a directory read using the active plugin configuration.
func (p *Plugin) RequestDirectoryRefresh(ctx context.Context) *pluginv1.ApplyConfigResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requestDirectoryRefreshLocked(ctx, nil)
}

func (p *Plugin) applyDirectoryRefresh(ctx context.Context, c config.Config) *pluginv1.ApplyConfigResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requestDirectoryRefreshLocked(ctx, &c)
}

func (p *Plugin) requestDirectoryRefreshLocked(ctx context.Context, command *config.Config) *pluginv1.ApplyConfigResponse {
	select {
	case <-p.stop:
		return &pluginv1.ApplyConfigResponse{Message: "插件进程已关闭"}
	default:
	}
	if p.host == nil || !p.loaded || !p.configured {
		return &pluginv1.ApplyConfigResponse{Message: "HostService 或已保存配置未就绪，请刷新页面后重试"}
	}
	if p.config.AdminAPIKey == "" {
		return &pluginv1.ApplyConfigResponse{Message: "请先保存宿主管理地址和具备账号读取权限的管理密钥"}
	}
	var requestID string
	if command != nil {
		if !sameClearConfig(*command, p.config) {
			return &pluginv1.ApplyConfigResponse{Message: "已保存配置发生变化，请刷新页面后重新读取账号目录"}
		}
		requestID = command.RefreshRequestID
		if _, exists := p.directoryRefreshReceipts[requestID]; exists {
			return &pluginv1.ApplyConfigResponse{Applied: true, Message: "账号目录刷新请求已接收"}
		}
	}
	if p.running || p.clearing {
		return &pluginv1.ApplyConfigResponse{Message: "检测或清空记录正在执行，请等待完成"}
	}
	if ctx.Err() != nil {
		return &pluginv1.ApplyConfigResponse{Message: "账号目录刷新请求已取消"}
	}
	if p.directoryRefreshStatus == "running" {
		if command == nil {
			return &pluginv1.ApplyConfigResponse{Applied: true, Message: "账号目录刷新正在执行"}
		}
		return &pluginv1.ApplyConfigResponse{Message: "账号目录刷新正在执行，请等待完成"}
	}
	if len(p.directoryRefreshReceipts) >= maxDirectoryRefreshReceipts {
		return &pluginv1.ApplyConfigResponse{Message: "账号目录刷新已达到本次运行上限"}
	}
	if command == nil {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return &pluginv1.ApplyConfigResponse{Message: "创建账号目录刷新请求失败"}
		}
		requestID = hex.EncodeToString(nonce[:])
	}
	if p.directoryRefreshReceipts == nil {
		p.directoryRefreshReceipts = make(map[string]struct{})
	}
	p.directoryRefreshReceipts[requestID] = struct{}{}
	p.resetModelDirectoryLocked()
	p.clearDirectoryLocked()
	p.directoryError = ""
	p.directoryRefreshRequestID = requestID
	p.directoryRefreshStatus = "running"
	read := p.beginDirectoryReadLocked(true)
	go read()
	return &pluginv1.ApplyConfigResponse{Applied: true, Message: "账号目录刷新请求已接收"}
}
