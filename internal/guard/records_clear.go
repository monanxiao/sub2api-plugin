package guard

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const maxClearReceipts = 100

type recordsClear struct {
	RequestID string `json:"request_id"`
	RuntimeID string `json:"runtime_id"`
	Kind      string `json:"kind"`
}

func (p *Plugin) recordsClearSeenLocked(c config.Config) bool {
	for _, receipt := range p.state.ClearedRecords {
		if receipt.RequestID == c.ClearRecordsRequestID && receipt.RuntimeID == c.ClearRecordsRuntimeID && receipt.Kind == c.ClearRecordsKind {
			return true
		}
	}
	return false
}

// Clear commands carry saved settings through the host's config.save operation.
// A concurrent settings change makes the command's snapshot stale.
func sameClearConfig(a, b config.Config) bool {
	for _, c := range []*config.Config{&a, &b} {
		c.ManualRequestID, c.ManualRuntimeID = "", ""
		c.ClearRecordsRequestID, c.ClearRecordsRuntimeID, c.ClearRecordsKind = "", "", ""
		if len(c.ManualAccountIDs) == 0 {
			c.ManualAccountIDs = nil
		}
	}
	return reflect.DeepEqual(a, b)
}

func (p *Plugin) applyRecordsClear(ctx context.Context, c config.Config) *pluginv1.ApplyConfigResponse {
	p.mu.Lock()
	if p.host == nil || !p.loaded {
		p.mu.Unlock()
		return &pluginv1.ApplyConfigResponse{Message: "HostService 未就绪，请先启用插件"}
	}
	if p.config.RunnerHostname != "" && p.config.RunnerHostname != hostname() {
		p.mu.Unlock()
		return &pluginv1.ApplyConfigResponse{Message: "当前容器不是配置的检测实例"}
	}
	if !sameClearConfig(c, p.config) {
		p.mu.Unlock()
		return &pluginv1.ApplyConfigResponse{Message: "已保存配置发生变化，请刷新后重试清空记录"}
	}
	for _, receipt := range p.state.ClearedRecords {
		if receipt.RuntimeID == c.ClearRecordsRuntimeID && receipt.RequestID == c.ClearRecordsRequestID {
			p.mu.Unlock()
			if receipt.Kind != c.ClearRecordsKind {
				return &pluginv1.ApplyConfigResponse{Message: "清空记录请求编号已用于其他记录类型"}
			}
			return &pluginv1.ApplyConfigResponse{Applied: true, Message: "检测记录已清空"}
		}
	}
	if p.running || p.clearing {
		p.mu.Unlock()
		return &pluginv1.ApplyConfigResponse{Message: "检测或清空记录正在执行，请等待完成"}
	}
	if ctx.Err() != nil {
		p.mu.Unlock()
		return &pluginv1.ApplyConfigResponse{Message: "清空记录请求已取消"}
	}

	// Keep Health on the old state until the new state and receipt have been saved.
	next := p.state
	if c.ClearRecordsKind == "history" {
		next.History = []Record{}
	} else {
		// Keep stop and restore intents available to future detection rounds.
		next.Quarantined = append([]Quarantine{}, next.Quarantined...)
		for i := range next.Quarantined {
			next.Quarantined[i].Hidden = true
		}
	}
	receipts := next.ClearedRecords
	if len(receipts) >= maxClearReceipts {
		receipts = receipts[len(receipts)-maxClearReceipts+1:]
	}
	next.ClearedRecords = append(append([]recordsClear(nil), receipts...), recordsClear{
		RequestID: c.ClearRecordsRequestID, RuntimeID: c.ClearRecordsRuntimeID, Kind: c.ClearRecordsKind,
	})
	data, err := json.Marshal(next)
	if err != nil {
		p.mu.Unlock()
		return &pluginv1.ApplyConfigResponse{Message: "清空记录失败：无法编码巡检状态"}
	}
	host := p.host
	p.clearing = true
	p.mu.Unlock()

	storeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = storeState(storeCtx, host, data)
	cancel()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearing = false
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: "清空记录失败：" + err.Error()}
	}
	p.state = next
	return &pluginv1.ApplyConfigResponse{Applied: true, Message: "检测记录已清空"}
}
