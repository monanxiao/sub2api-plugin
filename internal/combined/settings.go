package combined

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	loginconfig "iqguard/internal/authrecovery/config"
	iqconfig "iqguard/internal/config"
)

type settings struct {
	iqconfig.Config
	AutoLogin  loginconfig.Config
	Connection connectionSettings
}

type connectionSettings struct {
	AdminBaseURL string `json:"admin_base_url"`
	AdminAPIKey  string `json:"admin_api_key"`
}

type configFields map[string]json.RawMessage

var connectionFields = [...]string{"admin_base_url", "admin_api_key"}

const legacyRunnerHostname = "runner_hostname"

func configObject(raw []byte) (configFields, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return make(configFields), nil
	}
	if raw[0] != '{' {
		return nil, errors.New("配置必须是 JSON 对象")
	}
	var fields configFields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, errors.New("配置必须是有效的 JSON 对象")
	}
	return fields, nil
}

func stripConnection(fields configFields) {
	for _, name := range connectionFields {
		delete(fields, name)
	}
	delete(fields, legacyRunnerHostname)
}

func takeConnection(fields configFields, strict bool) (connectionSettings, error) {
	// Drop the obsolete selector before checking shared fields or merging an upgrade.
	delete(fields, legacyRunnerHostname)
	var c connectionSettings
	for i, value := range []*string{&c.AdminBaseURL, &c.AdminAPIKey} {
		name := connectionFields[i]
		raw, found := fields[name]
		if !found {
			continue
		}
		if (strict && bytes.Equal(bytes.TrimSpace(raw), []byte("null"))) || json.Unmarshal(raw, value) != nil {
			return c, errors.New("管理地址和密钥应为文本")
		}
		*value = strings.TrimSpace(*value)
		delete(fields, name)
	}
	if strict && len(fields) != 0 {
		return c, errors.New("包含不支持的连接字段")
	}
	return c, nil
}

// Compare origins so a trailing slash or an explicit default port does not
// make equivalent legacy connections appear to target different hosts.
func connectionOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return raw
	}
	port := u.Port()
	if n, err := strconv.Atoi(port); err == nil {
		port = strconv.Itoa(n)
	}
	if port == "" {
		switch u.Scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	return strings.ToLower(u.Scheme) + "://" + net.JoinHostPort(host, port)
}

func sharedConnection(raw json.RawMessage, iq, login configFields) (connectionSettings, error) {
	if len(raw) != 0 {
		fields, err := configObject(raw)
		if err != nil {
			return connectionSettings{}, err
		}
		stripConnection(iq)
		stripConnection(login)
		return takeConnection(fields, true)
	}
	iqConnection, err := takeConnection(iq, false)
	if err != nil {
		return connectionSettings{}, err
	}
	loginConnection, err := takeConnection(login, false)
	if err != nil {
		return connectionSettings{}, err
	}
	if iqConnection.AdminAPIKey != "" && loginConnection.AdminAPIKey != "" &&
		iqConnection.AdminBaseURL != "" && loginConnection.AdminBaseURL != "" &&
		connectionOrigin(iqConnection.AdminBaseURL) != connectionOrigin(loginConnection.AdminBaseURL) {
		return connectionSettings{}, errors.New("旧版两项功能连接了不同的宿主，请在顶部「配置」确认共用管理地址和密钥")
	}
	if loginConnection.AdminAPIKey != "" || iqConnection == (connectionSettings{}) {
		return loginConnection, nil
	}
	return iqConnection, nil
}

func parseSettings(raw []byte) (settings, error) {
	var result settings
	iq, err := configObject(raw)
	if err != nil {
		return result, err
	}
	login, err := configObject(iq["auto_login"])
	if err != nil {
		return result, fmt.Errorf("掉线巡检：%w", err)
	}
	connection, err := sharedConnection(iq["connection"], iq, login)
	if err != nil {
		return result, fmt.Errorf("共用配置：%w", err)
	}
	delete(iq, "auto_login")
	delete(iq, "connection")
	// Refresh now uses TestConfig and generates its receipt in the running process.
	// Old versions persisted these one-time fields; they are not saved settings.
	delete(iq, "refresh_request_id")
	delete(iq, "refresh_runtime_id")
	if connection.AdminBaseURL == "" {
		connection.AdminBaseURL = iqconfig.Default().AdminBaseURL
	}
	for i, value := range [...]string{connection.AdminBaseURL, connection.AdminAPIKey} {
		raw, _ := json.Marshal(value)
		name := connectionFields[i]
		iq[name], login[name] = raw, raw
	}
	iqRaw, err := json.Marshal(iq)
	if err != nil {
		return result, errors.New("无法读取智商检测配置")
	}
	result.Config, err = iqconfig.Parse(iqRaw)
	if err != nil {
		return result, fmt.Errorf("智商检测：%w", err)
	}
	loginRaw, err := json.Marshal(login)
	if err != nil {
		return result, errors.New("无法读取掉线巡检配置")
	}
	result.AutoLogin, err = loginconfig.Parse(loginRaw)
	if err != nil {
		return result, fmt.Errorf("掉线巡检：%w", err)
	}
	connection.AdminBaseURL = result.AdminBaseURL
	result.Connection = connection
	return result, nil
}

// Persist the shared connection once. Each module's runtime settings contain
// the validated connection for its existing entry points.
func (s settings) MarshalJSON() ([]byte, error) {
	iq, err := moduleBusinessFields(s.Config)
	if err != nil {
		return nil, err
	}
	login, err := moduleBusinessFields(s.AutoLogin)
	if err != nil {
		return nil, err
	}
	iq["connection"], err = json.Marshal(s.Connection)
	if err != nil {
		return nil, err
	}
	iq["auto_login"], err = json.Marshal(login)
	if err != nil {
		return nil, err
	}
	return json.Marshal(iq)
}

func moduleBusinessFields(config any) (configFields, error) {
	raw, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	fields, err := configObject(raw)
	if err != nil {
		return nil, err
	}
	stripConnection(fields)
	return fields, nil
}
