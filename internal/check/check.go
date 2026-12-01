package check

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const Endpoint = "https://chatgpt.com/backend-api/codex/responses"

// Client owns its connection pool. Tokens and proxy credentials remain in memory.
func Client(proxyURL string) (*http.Client, error) {
	t := &http.Transport{DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, MaxIdleConns: 8, MaxIdleConnsPerHost: 2, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 60 * time.Second}
	if proxyURL != "" {
		u, err := url.Parse(proxyURL)
		if err != nil || u.Host == "" {
			return nil, errors.New("账号代理地址无效")
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, errors.New("账号代理类型不支持")
		}
		t.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}
func Probe(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) (string, error) {
	client, err := Client(identity.ProxyUrl)
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	return ProbeAt(ctx, client, Endpoint, identity, c, q)
}

// ProbeAt is exposed for deterministic local fixtures; the plugin uses Endpoint.
func ProbeAt(ctx context.Context, client *http.Client, endpoint string, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) (string, error) {
	body, _ := json.Marshal(map[string]any{"model": c.Model, "instructions": "Complete the user's test question. Follow its output format exactly.", "stream": true, "store": false, "input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": q.Prompt}}}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New("无法构造检测请求")
	}
	for k, v := range identity.Headers {
		if v != nil {
			for _, s := range v.Values {
				req.Header.Add(k, s)
			}
		}
	}
	req.Header.Set("Authorization", "Bearer "+identity.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	res, err := client.Do(req)
	if err != nil {
		return "", errors.New("上游请求失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", upstreamHTTPError(res, identity, c, q)
	}
	return readSSE(res.Body, identity, c, q)
}
func ReadSSE(r io.Reader) (string, error) {
	return readSSE(r, nil, config.Config{}, config.Question{})
}

func readSSE(r io.Reader, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) (string, error) {
	s := bufio.NewScanner(io.LimitReader(r, 2*1024*1024))
	s.Buffer(make([]byte, 4096), 1024*1024)
	var data []string
	var text strings.Builder
	complete := false
	consume := func() error {
		if len(data) == 0 {
			return nil
		}
		raw := strings.Join(data, "\n")
		data = nil
		if raw == "[DONE]" {
			return nil
		}
		var event struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Response struct {
				Status string `json:"status"`
				Output []struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"output"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return errors.New("上游 SSE 数据损坏")
		}
		switch event.Type {
		case "response.output_text.delta":
			if text.Len()+len(event.Delta) > 65536 {
				return errors.New("回答超过 64 KiB")
			}
			text.WriteString(event.Delta)
		case "response.failed", "response.incomplete", "error":
			return upstreamSSEError([]byte(raw), identity, c, q)
		case "response.completed", "response.done":
			if event.Response.Status != "" && event.Response.Status != "completed" {
				return errors.New("上游回答状态不是 completed")
			}
			if event.Response.Output != nil {
				// The terminal response is authoritative when it carries output.
				text.Reset()
				for _, out := range event.Response.Output {
					for _, c := range out.Content {
						if c.Type == "refusal" {
							return errors.New("上游拒答，未取得可判定回答")
						}
						if c.Type == "output_text" {
							if text.Len()+len(c.Text) > 65536 {
								return errors.New("回答超过 64 KiB")
							}
							text.WriteString(c.Text)
						}
					}
				}
			}
			if strings.TrimSpace(text.String()) == "" {
				return errors.New("上游返回空回答，未取得可判定文本")
			}
			complete = true
		}
		return nil
	}
	for s.Scan() {
		line := s.Text()
		if line == "" {
			if err := consume(); err != nil {
				return "", err
			}
			if complete {
				return text.String(), nil
			}
		} else if strings.HasPrefix(line, "data:") {
			v := strings.TrimPrefix(line, "data:")
			v = strings.TrimPrefix(v, " ")
			data = append(data, v)
		}
	}
	if err := s.Err(); err != nil {
		return "", errors.New("读取检测回答失败或超时")
	}
	if err := consume(); err != nil {
		return "", err
	}
	if !complete {
		return "", errors.New("SSE 提前结束，缺少完成事件")
	}
	return text.String(), nil
}

type Admin struct {
	Client       *http.Client
	BaseURL, Key string
}

var ErrUnverified = errors.New("停调度已尝试提交，当前状态待核验，请在账号页确认")
var ErrAlreadyStopped = errors.New("账号已经停止调度，本轮未修改调度开关")
var ErrRestoreUnverified = errors.New("恢复调度已尝试提交，当前状态待核验，请在账号页确认")
var ErrAlreadyEnabled = errors.New("账号已经开启调度，本轮未修改调度开关")

type Account struct {
	ID                 int64  `json:"id"`
	Platform           string `json:"platform"`
	Type               string `json:"type"`
	Status             string `json:"status"`
	Schedulable        bool   `json:"schedulable"`
	ExpiresAt          *int64 `json:"expires_at"`
	AutoPauseOnExpired bool   `json:"auto_pause_on_expired"`
}

// APIError keeps operation and route evidence without copying arbitrary response
// bodies, which may contain proxy HTML, credentials or upstream error dumps.
type APIError struct {
	Status int
	Method string
	Path   string
	Kind   string
}

func (e *APIError) Error() string {
	detail := "服务返回错误，请检查宿主日志"
	switch e.Kind {
	case "account_unavailable":
		detail = "账号不存在或当前管理密钥无权查看；请核对账号 ID、连接的实例、授权分组及 OpenAI/OAuth 范围，无分组账号需包含未分组"
	case "route_not_found":
		detail = "接口路径未找到；请检查管理地址、实际实例及反向代理，建议同容器使用 http://127.0.0.1:8080"
	case "not_found":
		detail = "管理接口返回未找到，响应不能确定是账号不可访问还是路由不存在；请核对账号 ID、实际连接的实例及宿主日志"
	case "unauthorized":
		detail = "管理密钥未通过认证，请检查密钥是否有效"
	case "forbidden":
		detail = "该管理操作被拒绝；读取需要 accounts.read，修改调度需要 accounts.status"
	case "method_not_allowed":
		detail = "当前实例不接受该接口方法，请核对 sub2api 版本及反向代理"
	case "rate_limited":
		detail = "管理接口限流，请稍后重试"
	case "invalid_request":
		detail = "管理接口拒绝了请求参数，请检查宿主兼容性"
	case "unavailable":
		detail = "宿主管理服务暂不可用，请检查宿主日志"
	}
	return fmt.Sprintf("管理 API %s %s 返回 HTTP %d：%s", e.Method, e.Path, e.Status, detail)
}
func classifyAPIError(method, path string, status int, body []byte) *APIError {
	e := &APIError{Status: status, Method: method, Path: path}
	switch status {
	case 401:
		e.Kind = "unauthorized"
	case 403:
		e.Kind = "forbidden"
	case 404:
		var envelope struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		if json.Unmarshal(body, &envelope) == nil && (envelope.Message == "账户不存在" || envelope.Message == "账号不存在" || strings.EqualFold(envelope.Message, "Account not found") || strings.EqualFold(envelope.Error, "Account not found")) {
			e.Kind = "account_unavailable"
		} else if json.Valid(body) {
			e.Kind = "not_found"
		} else {
			e.Kind = "route_not_found"
		}
	case 405:
		e.Kind = "method_not_allowed"
	case 429:
		e.Kind = "rate_limited"
	case 400, 415, 422:
		e.Kind = "invalid_request"
	default:
		if status >= 500 {
			e.Kind = "unavailable"
		}
	}
	return e
}

func (a Admin) call(ctx context.Context, method, path string, payload any, out any) error {
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.BaseURL+path, body)
	if err != nil {
		return errors.New("管理 API 地址无效")
	}
	req.Header.Set("X-API-Key", a.Key)
	req.Header.Set("Content-Type", "application/json")
	res, err := a.Client.Do(req)
	if err != nil {
		return errors.New("管理 API 请求失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 8192))
		return classifyAPIError(method, path, res.StatusCode, body)
	}
	var envelope struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1024*1024)).Decode(&envelope); err != nil || envelope.Code != 0 || len(envelope.Data) == 0 {
		return errors.New("管理 API 返回无效响应")
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return errors.New("管理 API 返回数据格式无效")
		}
	}
	return nil
}
func (a Admin) Get(ctx context.Context, id int64) (Account, error) {
	var data struct {
		Account
		Schedulable *bool `json:"schedulable"`
	}
	if err := a.call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d", id), nil, &data); err != nil {
		return Account{}, err
	}
	if data.ID != id || data.Platform != "openai" || data.Type != "oauth" {
		return Account{}, errors.New("管理 API 账号身份不匹配")
	}
	if data.Schedulable == nil {
		return Account{}, errors.New("管理 API 未返回账号调度开关")
	}
	data.Account.Schedulable = *data.Schedulable
	return data.Account, nil
}
func (a Admin) Disable(ctx context.Context, id int64) error {
	return a.setSchedulable(ctx, id, false)
}

func (a Admin) Restore(ctx context.Context, id int64) error {
	return a.setSchedulable(ctx, id, true)
}

func (x Account) restoreBlockReason() string {
	if x.Status != "active" {
		return "当前状态非正常"
	}
	if x.AutoPauseOnExpired && x.ExpiresAt != nil && time.Now().Unix() >= *x.ExpiresAt {
		return "已到期并启用到期停调度"
	}
	return ""
}

func (a Admin) setSchedulable(ctx context.Context, id int64, enabled bool) error {
	action, already, unverified := "停止调度", ErrAlreadyStopped, ErrUnverified
	if enabled {
		action, already, unverified = "恢复调度", ErrAlreadyEnabled, ErrRestoreUnverified
	}
	x, err := a.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("读取账号 #%d 失败（尚未提交%s）：%w", id, action, err)
	}
	if enabled {
		if reason := x.restoreBlockReason(); reason != "" {
			return fmt.Errorf("账号 #%d %s，未提交恢复调度", id, reason)
		}
	}
	if x.Schedulable == enabled {
		return already
	}
	if err = a.call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/schedulable", id), map[string]bool{"schedulable": enabled}, nil); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Status {
			case 400, 401, 403, 404, 405, 415, 422:
				return fmt.Errorf("提交账号 #%d %s被拒绝：%w", id, action, err)
			}
		}
		return fmt.Errorf("%w：%w", unverified, err)
	}
	x, err = a.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("%w；提交后的核验请求失败：%w", unverified, err)
	}
	if x.Schedulable != enabled {
		if !enabled {
			return errors.New("停调度请求未生效")
		}
		return errors.New("恢复调度请求未生效")
	}
	if enabled {
		if reason := x.restoreBlockReason(); reason != "" {
			return fmt.Errorf("账号 #%d 调度开关已打开，但%s", id, reason)
		}
	}
	return nil
}
