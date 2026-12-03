package combined

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/guard"
)

const loginFixture = `{"enabled":true,"interval_seconds":45,"admin_api_key":"fixture-login-key","login_accounts":[{"email":"fixture@example.test","password":"fixture-password","totp_secret":"GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ","proxy":{"host":"192.0.2.10","port":443,"username":"fixture-user","password":"fixture-proxy"}}]}`

func TestNormalizePreservesLegacyIQSettingsAndBothModules(t *testing.T) {
	p := New()
	t.Cleanup(p.Close)
	ctx := context.Background()
	legacy := []byte(`{"enabled":true,"model":"fixture-model","admin_api_key":"fixture-iq-key"}`)
	normalized, err := p.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: legacy})
	if err != nil || !normalized.GetValid() {
		t.Fatalf("validating legacy IQ settings: %v", err)
	}
	parsed, err := parseSettings(normalized.GetNormalizedConfigJson())
	if err != nil || !parsed.Enabled || parsed.Model != "fixture-model" || parsed.AdminAPIKey != "fixture-iq-key" || parsed.AutoLogin.Enabled {
		t.Fatal("legacy IQ settings or disabled automatic-login default did not survive normalization")
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(normalized.GetNormalizedConfigJson(), &fields); err != nil {
		t.Fatal(err)
	}
	fields["auto_login"] = json.RawMessage(loginFixture)
	merged, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	normalized, err = p.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: merged})
	if err != nil || !normalized.GetValid() {
		t.Fatalf("validating merged settings: %v", err)
	}
	combined, err := parseSettings(normalized.GetNormalizedConfigJson())
	if err != nil || !reflect.DeepEqual(combined.Config, parsed.Config) {
		t.Fatal("normalizing login settings changed existing IQ settings")
	}
	login := combined.AutoLogin
	if !login.Enabled || login.IntervalSeconds != 45 || login.AdminAPIKey != "fixture-iq-key" || len(login.LoginAccounts) != 1 {
		t.Fatal("normalizing combined settings lost login configuration")
	}
	account := login.LoginAccounts[0]
	if account.Email != "fixture@example.test" || account.Password != "fixture-password" || account.TOTPSecret != "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" || account.Proxy.Protocol != "auto" || account.Proxy.Password != "fixture-proxy" {
		t.Fatal("normalizing combined settings lost or misinterpreted login account data")
	}
}

func TestIndependentSwitchesAndRejectedCombinedUpdate(t *testing.T) {
	p := New()
	t.Cleanup(p.Close)
	ctx := context.Background()
	apply := func(raw string) bool {
		t.Helper()
		response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return response.GetApplied()
	}
	assertSwitches := func(iqEnabled, loginEnabled bool) {
		t.Helper()
		response, err := p.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			Enabled   bool   `json:"enabled"`
			RuntimeID string `json:"runtime_id"`
			AutoLogin *struct {
				Enabled bool `json:"enabled"`
			} `json:"auto_login"`
		}
		if err := json.Unmarshal([]byte(response.GetStatusJson()), &status); err != nil {
			t.Fatal(err)
		}
		if !response.GetHealthy() || status.RuntimeID == "" || status.Enabled != iqEnabled || status.AutoLogin == nil || status.AutoLogin.Enabled != loginEnabled {
			t.Fatalf("unexpected IQ/login status: IQ enabled %v, auto-login status %+v", status.Enabled, status.AutoLogin)
		}
	}

	if !apply(`{"enabled":false,"auto_login":` + loginFixture + `}`) {
		t.Fatal("unable to turn on automatic login independently")
	}
	assertSwitches(false, true)
	if apply(`{"enabled":true,"disable_on_failure":false,"auto_login":{"enabled":true}}`) {
		t.Fatal("accepted automatic login without credentials")
	}
	assertSwitches(false, true)
	if !apply(`{"enabled":true,"disable_on_failure":false,"auto_login":{"enabled":false}}`) {
		t.Fatal("unable to turn on IQ independently")
	}
	assertSwitches(true, false)
}

func TestCombinedTestConfigRequiresHostAndValidSettings(t *testing.T) {
	p := New()
	t.Cleanup(p.Close)
	ctx := context.Background()
	info, err := p.GetInfo(ctx, &pluginv1.GetInfoRequest{})
	if err != nil || info.GetPluginId() != guard.ID || info.GetPluginVersion() != guard.Version || !reflect.DeepEqual(info.GetCapabilities(), []string{guard.Capability}) {
		t.Fatal("combined runtime did not keep the IQ plugin identity and capability")
	}
	for _, raw := range []string{`{}`, `{"manual_request_id":"fixture-valid"}`, `{"auto_login":` + loginFixture + `}`} {
		response, err := p.TestConfig(ctx, &pluginv1.TestConfigRequest{ConfigJson: []byte(raw)})
		if err != nil || response.GetSuccess() || !strings.Contains(response.GetMessage(), "智商检测") || !strings.Contains(response.GetMessage(), "掉线巡检") || response.GetStatusJson() == "" {
			t.Fatalf("configuration test without a host should report both unavailable directories: %v, %v", response, err)
		}
	}
	response, err := p.TestConfig(ctx, &pluginv1.TestConfigRequest{ConfigJson: []byte(`{"auto_login":{"unknown":true}}`)})
	if err != nil || response.GetSuccess() || !strings.HasPrefix(response.GetMessage(), "掉线巡检") {
		t.Fatal("saved configuration validation did not reject unknown login fields")
	}
}
