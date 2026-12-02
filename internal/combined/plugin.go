package combined

import (
	"context"
	"encoding/json"
	"sync"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hcplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	loginplugin "iqguard/internal/authrecovery/plugin"
	"iqguard/internal/guard"
)

// Plugin is the existing IQ transport runtime with an independent automatic-login task.
type Plugin struct {
	*guard.Plugin
	login *loginplugin.Plugin

	mu     sync.Mutex
	broker *hcplugin.GRPCBroker
	conn   *grpc.ClientConn
	closed bool
}

var (
	_ pluginv1.TransportPluginServer = (*Plugin)(nil)
	_ pluginv1.HostBrokerReceiver    = (*Plugin)(nil)
)

func New() *Plugin {
	return &Plugin{Plugin: guard.New(), login: loginplugin.New()}
}

func (p *Plugin) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	p.login.Close()
	p.Plugin.Close()
	if p.conn != nil {
		p.conn.Close()
	}
}

func (p *Plugin) SetHostBroker(broker *hcplugin.GRPCBroker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.broker = broker
}

func (p *Plugin) InitHostServices(ctx context.Context, request *pluginv1.InitHostServicesRequest) (*pluginv1.InitHostServicesResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.broker == nil || request.GetHostServiceApiVersion() < 2 {
		return &pluginv1.InitHostServicesResponse{Message: "需要 HostService API v2"}, nil
	}
	// A broker ID advertises one connection. Both modules share it and use separate KV namespaces.
	conn, err := p.broker.Dial(request.GetHostServiceId())
	if err != nil {
		return &pluginv1.InitHostServicesResponse{Message: "宿主服务连接失败"}, nil
	}
	if p.conn != nil {
		p.conn.Close()
	}
	p.conn = conn

	host := pluginv1.NewHostServiceClient(conn)
	iqErr := p.Plugin.BindHostServices(ctx, host)
	loginErr := p.login.BindHostServices(ctx, host)
	if iqErr != nil && loginErr != nil {
		return &pluginv1.InitHostServicesResponse{Message: "智商检测和掉线巡检的存储初始化失败，请查看运行状态"}, nil
	}
	if iqErr != nil {
		return &pluginv1.InitHostServicesResponse{Message: "智商检测存储初始化失败：" + iqErr.Error()}, nil
	}
	if loginErr != nil {
		return &pluginv1.InitHostServicesResponse{Message: "掉线巡检存储初始化失败：" + loginErr.Error()}, nil
	}
	return &pluginv1.InitHostServicesResponse{Ready: true, Message: "智商检测和掉线巡检已连接宿主服务"}, nil
}

func (p *Plugin) ValidateConfig(_ context.Context, request *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	config, err := parseSettings(request.GetConfigJson())
	if err != nil {
		return &pluginv1.ValidateConfigResponse{Message: err.Error()}, nil
	}
	normalized, err := json.Marshal(config)
	if err != nil {
		return &pluginv1.ValidateConfigResponse{Message: "无法生成规范化配置"}, nil
	}
	return &pluginv1.ValidateConfigResponse{Valid: true, NormalizedConfigJson: normalized, Message: "配置有效"}, nil
}

func (p *Plugin) ApplyConfig(ctx context.Context, request *pluginv1.ApplyConfigRequest) (*pluginv1.ApplyConfigResponse, error) {
	config, err := parseSettings(request.GetConfigJson())
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
	}
	iqRaw, err := json.Marshal(config.Config)
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: "无法应用智商检测配置"}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return &pluginv1.ApplyConfigResponse{Message: "插件进程已关闭"}, nil
	}
	applied, err := p.Plugin.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: iqRaw})
	if err != nil || !applied.GetApplied() {
		return applied, err
	}
	p.login.ApplyConfig(config.AutoLogin)
	return applied, nil
}

// TestConfig validates the saved settings. Immediate IQ runs use ApplyConfig's
// existing manual_request_id and manual_runtime_id command instead.
func (p *Plugin) TestConfig(_ context.Context, request *pluginv1.TestConfigRequest) (*pluginv1.TestConfigResponse, error) {
	if _, err := parseSettings(request.GetConfigJson()); err != nil {
		return &pluginv1.TestConfigResponse{Message: err.Error()}, nil
	}
	return &pluginv1.TestConfigResponse{Success: true, Message: "智商检测和掉线巡检的配置格式有效"}, nil
}

func (p *Plugin) Health(ctx context.Context, request *pluginv1.HealthRequest) (*pluginv1.HealthResponse, error) {
	iq, err := p.Plugin.Health(ctx, request)
	if err != nil {
		return nil, err
	}
	login, err := p.login.Health(ctx, request)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(iq.StatusJson), &fields); err != nil {
		return nil, err
	}
	fields["auto_login"] = json.RawMessage(login.StatusJson)
	status, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	iq.StatusJson = string(status)
	return iq, nil
}
