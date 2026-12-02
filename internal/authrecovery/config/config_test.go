package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseRejectsInvalidConfiguration(t *testing.T) {
	for _, raw := range []string{`null`, `{} {}`, `{"enabled":true}`, `{"interval_seconds":0}`, `{"admin_base_url":"http://example.com"}`, `{"admin_base_url":"https://host.test/?token=x"}`, `{"unknown":1}`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
func TestParseValidDefaults(t *testing.T) {
	if _, err := Parse([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestLoginConfigurationRequiresCredentialsAndRejectsUnrelatedModes(t *testing.T) {
	for _, tc := range []struct {
		name, raw, wantErr string
	}{
		{"managed_missing_accounts", `{"enabled":true,"admin_api_key":"fixture-key"}`, "至少一个批量导入账号"},
		{"external_missing_token", `{"enabled":true,"managed_runtime":false,"admin_api_key":"fixture-key"}`, "登录执行器令牌"},
		{"external_with_token", `{"enabled":true,"managed_runtime":false,"login_worker_token":"fixture-worker-token-0123456789"}`, ""},
		{"unrelated_mode", `{"recovery_mode":"refresh"}`, "配置字段或类型无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.raw))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedAccountsValidateWithoutExternalWorker(t *testing.T) {
	c := Default()
	c.Enabled = true
	c.AdminAPIKey = "fixture-key"
	c.LoginAccounts = []LoginAccount{{Email: "fixture@example.test", Password: "fixture-password", TOTPSecret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", Proxy: LoginProxy{Protocol: "socks5", Host: "192.0.2.7", Port: 443, Username: "fixture-user", Password: "fixture-proxy-password"}}}
	raw, _ := json.Marshal(c)
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.LoginWorkerToken != "" || len(parsed.LoginAccounts) != 1 {
		t.Fatal("unexpected external worker requirement")
	}
	c.LoginAccounts = append(c.LoginAccounts, c.LoginAccounts[0])
	raw, _ = json.Marshal(c)
	if _, err = Parse(raw); err == nil {
		t.Fatal("duplicate import accepted")
	}
}

func TestProxyAutoProtocolIsAcceptedWithoutRewritingExplicitProtocol(t *testing.T) {
	for _, protocol := range []string{"", "auto", "http", "https", "socks5", "socks5h"} {
		c := Default()
		c.LoginAccounts = []LoginAccount{{Email: "fixture@example.test", Password: "fixture-password", TOTPSecret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", Proxy: LoginProxy{Protocol: protocol, Host: "192.0.2.7", Port: 443, Username: "fixture-user", Password: "fixture-secret"}}}
		raw, _ := json.Marshal(c)
		parsed, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		expected := protocol
		if expected == "" {
			expected = "auto"
		}
		if parsed.LoginAccounts[0].Proxy.Protocol != expected {
			t.Fatalf("protocol %q became %q", protocol, parsed.LoginAccounts[0].Proxy.Protocol)
		}
	}
}

func TestLoginAccountProxyIsOptional(t *testing.T) {
	const account = `{"email":"fixture@example.test","password":"fixture-password","totp_secret":"GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ","imported_at":"2026-12-02T13:20:00+08:00"`
	for _, suffix := range []string{"", `,"proxy":null`, `,"proxy":{}`, `,"proxy":{"protocol":"","host":"","port":0,"username":"","password":""}`} {
		raw := []byte(`{"enabled":true,"admin_api_key":"fixture-key","login_accounts":[` + account + suffix + `}]}`)
		parsed, err := Parse(raw)
		if err != nil {
			t.Fatalf("parse account with optional proxy %q: %v", suffix, err)
		}
		if got := parsed.LoginAccounts[0]; got.Proxy != (LoginProxy{}) || got.ImportedAt != "2026-12-02T05:20:00Z" {
			t.Fatal("expected a direct account with a normalized import time")
		}
		normalized, err := json.Marshal(parsed)
		if err != nil {
			t.Fatal(err)
		}
		reloaded, err := Parse(normalized)
		if err != nil || reloaded.LoginAccounts[0].Proxy != (LoginProxy{}) {
			t.Fatalf("direct account did not survive configuration round trip: %v", err)
		}
	}
	for _, partial := range []string{`{"host":"192.0.2.7"}`, `{"port":443}`, `{"protocol":"socks5"}`, `{"username":"fixture-user"}`, `{"password":"fixture-proxy-password"}`} {
		raw := []byte(`{"login_accounts":[` + account + `,"proxy":` + partial + `}]}`)
		if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "代理格式无效") {
			t.Fatalf("expected an invalid proxy error for a partial proxy, got %v", err)
		}
	}
}

func TestLoginAccountImportTimeRoundTrip(t *testing.T) {
	const account = `{"email":"fixture@example.test","password":"fixture-password","totp_secret":"GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ","proxy":{"host":"192.0.2.7","port":443,"username":"fixture-user","password":"fixture-proxy-password"}}`
	for _, tt := range []struct {
		name, timestamp, want string
		wantError             bool
	}{
		{name: "legacy"},
		{name: "timezone and fractions", timestamp: "2026-12-02T13:20:00.123+08:00", want: "2026-12-02T05:20:00.123Z"},
		{name: "invalid", timestamp: "2026-12-02 without timezone", wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			row := account
			if tt.timestamp != "" {
				value, err := json.Marshal(tt.timestamp)
				if err != nil {
					t.Fatal(err)
				}
				row = row[:len(row)-1] + `,"imported_at":` + string(value) + "}"
			}
			config, err := Parse([]byte(`{"login_accounts":[` + row + `]}`))
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "导入时间格式无效") {
					t.Fatalf("expected invalid import timestamp, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := config.LoginAccounts[0].ImportedAt; got != tt.want {
				t.Fatalf("import timestamp = %q, want %q", got, tt.want)
			}
			normalized, err := json.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			if tt.want == "" && strings.Contains(string(normalized), `"imported_at"`) {
				t.Fatal("legacy account unexpectedly has an import timestamp")
			}
			reloaded, err := Parse(normalized)
			if err != nil {
				t.Fatal(err)
			}
			if got := reloaded.LoginAccounts[0].ImportedAt; got != tt.want {
				t.Fatalf("reloaded import timestamp = %q, want %q", got, tt.want)
			}
		})
	}
}
