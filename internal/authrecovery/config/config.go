package config

import (
	"bytes"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const RecoveryModeOAuthLogin = "oauth_login"

type Config struct {
	Enabled             bool           `json:"enabled"`
	IntervalSeconds     int            `json:"interval_seconds"`
	TimeoutSeconds      int            `json:"timeout_seconds"`
	CooldownMinutes     int            `json:"cooldown_minutes"`
	MaxAttempts         int            `json:"max_attempts"`
	AdminBaseURL        string         `json:"admin_base_url"`
	AdminAPIKey         string         `json:"admin_api_key"`
	LoginWorkerURL      string         `json:"login_worker_url"`
	LoginWorkerToken    string         `json:"login_worker_token"`
	LoginTimeoutSeconds int            `json:"login_timeout_seconds"`
	LoginAccounts       []LoginAccount `json:"login_accounts,omitempty"`
	ManagedRuntime      bool           `json:"managed_runtime"`
	ActionCommand
}

// ActionCommand carries a single action addressed to the currently running plugin.
type ActionCommand struct {
	RequestID string `json:"action_request_id,omitempty"`
	RuntimeID string `json:"action_runtime_id,omitempty"`
	Email     string `json:"action_email,omitempty"`
	Type      string `json:"action_type,omitempty"`
}

var actionID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{7,95}$`)

func (a *ActionCommand) validate() error {
	if *a == (ActionCommand{}) {
		return nil
	}
	a.Email = strings.ToLower(strings.TrimSpace(a.Email))
	if !actionID.MatchString(a.RequestID) || !actionID.MatchString(a.RuntimeID) {
		return errors.New("账号仓库操作的请求或运行实例无效")
	}
	if a.Type == "refresh" && a.Email == "" {
		return nil
	}
	if len(a.Email) > 254 || strings.Count(a.Email, "@") != 1 || strings.ContainsAny(a.Email, " \t\r\n") ||
		strings.HasPrefix(a.Email, "@") || strings.HasSuffix(a.Email, "@") {
		return errors.New("账号仓库操作的请求、运行实例或账号格式无效")
	}
	switch a.Type {
	case "login", "plan", "usage":
		return nil
	default:
		return errors.New("账号仓库操作无效")
	}
}

type LoginProxy struct {
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}
type LoginAccount struct {
	Email      string     `json:"email"`
	Password   string     `json:"password"`
	TOTPSecret string     `json:"totp_secret"`
	Proxy      LoginProxy `json:"proxy"`
	ImportedAt string     `json:"imported_at,omitempty"`
}

func Default() Config {
	return Config{IntervalSeconds: 60, TimeoutSeconds: 90, CooldownMinutes: 15, MaxAttempts: 3, AdminBaseURL: "http://127.0.0.1:8080", LoginWorkerURL: "http://127.0.0.1:8787", LoginTimeoutSeconds: 180, ManagedRuntime: true}
}

func Parse(raw []byte) (Config, error) {
	c := Default()
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if bytes.TrimSpace(raw)[0] != '{' {
		return c, errors.New("配置必须是 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	// Decode the old selector for compatibility and leave it out of Config.
	input := struct {
		*Config
		LegacyRunnerHostname json.RawMessage `json:"runner_hostname"`
	}{Config: &c}
	if d.Decode(&input) != nil {
		return c, errors.New("配置字段或类型无效")
	}
	if d.Decode(new(any)) != io.EOF {
		return c, errors.New("配置包含多余数据")
	}
	if err := c.ActionCommand.validate(); err != nil {
		return c, err
	}
	if c.IntervalSeconds < 15 || c.IntervalSeconds > 86400 {
		return c, errors.New("巡检间隔应为 15–86400 秒")
	}
	if c.TimeoutSeconds < 5 || c.TimeoutSeconds > 300 {
		return c, errors.New("接口超时应为 5–300 秒")
	}
	if c.CooldownMinutes < 1 || c.CooldownMinutes > 1440 {
		return c, errors.New("重试间隔应为 1–1440 分钟")
	}
	if c.MaxAttempts < 1 || c.MaxAttempts > 10 {
		return c, errors.New("最多尝试次数应为 1–10 次")
	}
	u, err := url.Parse(c.AdminBaseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return c, errors.New("宿主管理地址必须是站点根地址")
	}
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || !(u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
			return c, errors.New("宿主管理地址需要 HTTPS；同容器回环地址允许 HTTP")
		}
	}
	c.AdminBaseURL = strings.TrimRight(c.AdminBaseURL, "/")
	c.AdminAPIKey = strings.TrimSpace(c.AdminAPIKey)
	if strings.ContainsAny(c.AdminAPIKey, "\r\n") || len(c.AdminAPIKey) > 1024 {
		return c, errors.New("管理密钥格式无效")
	}
	if c.LoginTimeoutSeconds < 15 || c.LoginTimeoutSeconds > 600 {
		return c, errors.New("自动登录超时应为 15–600 秒")
	}
	w, err := url.Parse(c.LoginWorkerURL)
	if err != nil || w.Host == "" || w.User != nil || w.RawQuery != "" || w.Fragment != "" || (w.Path != "" && w.Path != "/") {
		return c, errors.New("登录执行器地址必须是站点根地址")
	}
	if w.Scheme != "https" {
		ip := net.ParseIP(w.Hostname())
		if w.Scheme != "http" || !(w.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
			return c, errors.New("登录执行器需要 HTTPS；回环地址允许 HTTP")
		}
	}
	c.LoginWorkerURL = strings.TrimRight(c.LoginWorkerURL, "/")
	c.LoginWorkerToken = strings.TrimSpace(c.LoginWorkerToken)
	if strings.ContainsAny(c.LoginWorkerToken, "\r\n") || len(c.LoginWorkerToken) > 1024 {
		return c, errors.New("登录执行器令牌格式无效")
	}
	if c.Enabled && !c.ManagedRuntime && len(c.LoginWorkerToken) < 24 {
		return c, errors.New("自动登录需要至少 24 字符的登录执行器令牌")
	}
	if len(c.LoginAccounts) > 500 {
		return c, errors.New("最多导入 500 个账号")
	}
	seen := map[string]bool{}
	for i, a := range c.LoginAccounts {
		bad := func() (Config, error) {
			return c, fmt.Errorf("第 %d 个账号的邮箱、密码、TOTP 密钥或代理格式无效", i+1)
		}
		a.Email = strings.TrimSpace(a.Email)
		key := strings.ToLower(a.Email)
		if !strings.Contains(a.Email, "@") || strings.ContainsAny(a.Email, "\r\n \t") || len(a.Email) > 254 || a.Password == "" || len(a.Password) > 1024 || strings.ContainsAny(a.Password, "\r\n\x00") {
			return bad()
		}
		if seen[key] {
			return c, fmt.Errorf("第 %d 个账号的邮箱重复", i+1)
		}
		seen[key] = true
		a.TOTPSecret = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(a.TOTPSecret), " ", ""))
		secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(a.TOTPSecret, "="))
		if err != nil || len(secret) < 10 {
			return bad()
		}
		if a.Proxy != (LoginProxy{}) {
			if a.Proxy.Protocol == "" {
				a.Proxy.Protocol = "auto"
			}
			if a.Proxy.Protocol != "auto" && a.Proxy.Protocol != "http" && a.Proxy.Protocol != "https" && a.Proxy.Protocol != "socks5" && a.Proxy.Protocol != "socks5h" {
				return bad()
			}
			if a.Proxy.Host == "" || strings.ContainsAny(a.Proxy.Host, " /\\\r\n\x00") || a.Proxy.Port < 1 || a.Proxy.Port > 65535 || a.Proxy.Username == "" || a.Proxy.Password == "" || strings.ContainsAny(a.Proxy.Username+a.Proxy.Password, "\r\n\x00") {
				return bad()
			}
		}
		if a.ImportedAt != "" {
			importedAt, err := time.Parse(time.RFC3339, a.ImportedAt)
			if err != nil {
				return c, fmt.Errorf("第 %d 个账号的导入时间格式无效", i+1)
			}
			a.ImportedAt = importedAt.UTC().Format(time.RFC3339Nano)
		}
		c.LoginAccounts[i] = a
	}
	if c.Enabled && c.ManagedRuntime && (c.AdminAPIKey == "" || len(c.LoginAccounts) == 0) {
		return c, errors.New("自动登录需要宿主完整权限管理密钥和至少一个批量导入账号")
	}
	return c, nil
}
