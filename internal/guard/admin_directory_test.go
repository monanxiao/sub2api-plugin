package guard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc"
	"iqguard/internal/config"
)

func TestGuardReadsPlatformAccountsFromAdminDirectory(t *testing.T) {
	const accountID = 41
	const secret = "fixture-admin-directory-private"
	checkedAt := "2026-12-02T08:00:00Z"
	history := []Record{{Time: checkedAt, AccountID: accountID, AccountName: "旧名称", RoundID: "recorded-check", RoundResult: "fail"}}
	host := &guardTestHost{
		accounts: []*pluginv1.AccountInfo{guardTestAccount(99)},
		stored:   mustGuardJSON(t, State{History: history}),
	}

	account := func(id int, status string) map[string]any {
		return map[string]any{"id": id, "platform": "openai", "type": "oauth", "status": status, "schedulable": true}
	}
	with := func(id int, values map[string]any) map[string]any {
		a := account(id, "active")
		for name, value := range values {
			a[name] = value
		}
		return a
	}
	future := time.Now().Add(time.Hour).UTC()
	rows := []map[string]any{
		with(accountID, map[string]any{
			"name":        "当前名称",
			"credentials": map[string]string{"access_token": secret, "plan_type": "Plus", "subscription_expires_at": "2027-03-10", "expires_at": "2028-01-01"},
			"extra":       map[string]any{"codex_5h_used_percent": 0, "codex_7d_used_percent": "42.5", "codex_usage_updated_at": "2026-12-02T06:00:00Z", "private": secret},
		}),
		with(42, map[string]any{
			"status":      "inactive",
			"credentials": map[string]string{"plan_type": "https://invalid.example", "expires_at": "2028-01-01"},
			"extra":       map[string]any{"codex_5h_used_percent": "unknown", "codex_7d_used_percent": 17, "codex_7d_reset_at": "2020-01-01T00:00:00Z"},
		}),
		with(43, map[string]any{"status": "error", "error_message": secret}),
		with(44, map[string]any{"rate_limit_reset_at": future}),
		with(45, map[string]any{"extra": map[string]any{"model_rate_limits": map[string]any{"AICredits": map[string]any{"rate_limit_reset_at": future}}, "opaque": secret}}),
		with(46, map[string]any{"expires_at": time.Now().Add(-time.Hour).Unix(), "auto_pause_on_expired": true}),
		with(47, map[string]any{"schedulable": false}),
		with(48, map[string]any{"is_shadow": true}),
		with(49, map[string]any{"platform": "grok"}),
		with(50, map[string]any{"parent_account_id": accountID}),
	}
	var reads, modelChecks, questions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("X-API-Key") != guardTestAdminKey ||
			r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" || r.URL.Query().Get("page") != "1" {
			t.Errorf("unexpected directory request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		items := rows
		if reads.Add(1) == 1 {
			items = []map[string]any{with(accountID, map[string]any{"name": "旧名称"}), account(100, "active")}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"items": items, "total": len(items), "page": 1, "pages": 1,
		}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	cfg := guardTestConfig()
	cfg.AdminBaseURL, cfg.Enabled = server.URL, false
	client := newGuardTestHostClient(t, host)
	p := New()
	defer p.Close()
	p.mu.Lock()
	p.config, p.host, p.configured = cfg, client, true
	p.directoryRefresh = time.Now()
	p.modelCheck = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config) (string, error) {
		modelChecks.Add(1)
		return "fixture-model", nil
	}
	p.probe = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config, config.Question) (string, error) {
		questions.Add(1)
		return "fixture-response", nil
	}
	p.mu.Unlock()
	if err := p.load(ctx); err != nil {
		t.Fatal(err)
	}
	p.refreshDirectory()
	before := currentDirectoryRefreshTestStatus(t, p)
	if len(before.Rows) != 2 || before.Rows[0].Name != "旧名称" || before.Rows[1].ID != 100 {
		t.Fatalf("background refresh did not read the admin directory: %+v", before.Rows)
	}

	p.mu.Lock()
	initialSignature := p.directorySignatures[accountID]
	p.mu.Unlock()
	if response := p.RequestDirectoryRefresh(ctx); !response.GetApplied() {
		t.Fatalf("refresh rejected: %s", response.GetMessage())
	}
	result := waitDirectoryRefreshTestStatus(t, p, "done")
	assertDirectoryTestCounts(t, result.directoryTestStatus, 7, 2, 5)
	wantStates := []string{accountNormal, accountPaused, accountAbnormal, accountRateLimited, accountRateLimited, accountExpired, accountNormal}
	for i, row := range result.Rows {
		if row.ID != accountID+int64(i) || row.State != wantStates[i] {
			t.Errorf("unexpected row at index %d: %+v", i, row)
		}
	}
	if row := result.Rows[0]; row.Name != "当前名称" || row.CheckState != accountDegraded || row.LastCheckedAt != checkedAt {
		t.Errorf("refresh lost the previous detection result: %+v", row)
	}
	if row := result.Rows[0]; row.PlanType != "Plus" || row.SubscriptionExpiresAt != "2027-03-10" ||
		row.Usage == nil || row.Usage.CheckedAt != "2026-12-02T06:00:00Z" || row.Usage.StatusSource != "host_usage" ||
		row.Usage.FiveHour == nil || row.Usage.FiveHour.Utilization == nil || *row.Usage.FiveHour.Utilization != 0 ||
		row.Usage.SevenDay == nil || row.Usage.SevenDay.Utilization == nil || *row.Usage.SevenDay.Utilization != 42.5 {
		t.Errorf("platform subscription and usage were not carried into the health rows: %+v", row)
	}
	if row := result.Rows[1]; row.PlanType != "" || row.SubscriptionExpiresAt != "" || row.Usage == nil ||
		row.Usage.FiveHour != nil || row.Usage.SevenDay == nil || row.Usage.SevenDay.Utilization == nil || *row.Usage.SevenDay.Utilization != 0 {
		t.Errorf("expected invalid plan and missing subscription/window to stay empty, and reset window to read zero: %+v", row)
	}
	if row := result.Rows[2]; row.PlanType != "" || row.SubscriptionExpiresAt != "" || row.Usage != nil {
		t.Errorf("expected missing platform facts to stay empty: %+v", row)
	}
	if row := result.Rows[6]; !row.CanCheck || row.Schedulable || row.CheckState != accountUnchecked {
		t.Errorf("account with scheduling stopped should be eligible for recheck: %+v", row)
	}
	if !reflect.DeepEqual(result.History, history) {
		t.Fatalf("refresh changed detection history: %+v", result.History)
	}
	if response, err := p.Health(ctx, &pluginv1.HealthRequest{}); err != nil || strings.Contains(response.GetStatusJson(), secret) {
		t.Fatal("directory status contains private admin API fields or could not be read")
	}
	p.mu.Lock()
	directorySignature := p.directorySignatures[accountID]
	p.mu.Unlock()
	if initialSignature != directorySignature {
		t.Fatal("display-only fields changed the account detection signature")
	}
	if calls, identities := host.observedCalls(); !reflect.DeepEqual(calls, []string{"KVGet"}) || len(identities) != 0 ||
		reads.Load() != 2 || modelChecks.Load() != 0 || questions.Load() != 0 {
		t.Fatalf("directory refresh escaped its read-only route: calls=%v identities=%v reads=%d model checks=%d questions=%d",
			calls, identities, reads.Load(), modelChecks.Load(), questions.Load())
	}

	denied := &unboundAdminDirectoryAccount{HostServiceClient: client}
	p.mu.Lock()
	p.host = denied
	p.mu.Unlock()
	manual := cfg
	manual.ManualAccountIDs = []int64{accountID}
	runGuardWindow(t, p, manual, "manual-unbound-account")
	stored := host.persisted(t)
	if len(stored.History) != 2 {
		t.Fatalf("expected one skipped detection record: %+v", stored.History)
	}
	skipped := stored.History[len(stored.History)-1]
	if !reflect.DeepEqual(denied.attempted, []int64{accountID}) || !skipped.Skipped || skipped.AccountID != accountID ||
		!strings.Contains(skipped.Action, "出站身份不可用") || modelChecks.Load() != 0 || questions.Load() != 0 || reads.Load() != 3 {
		t.Fatalf("an account outside the host binding must be skipped: record=%+v attempts=%v reads=%d model checks=%d questions=%d",
			skipped, denied.attempted, reads.Load(), modelChecks.Load(), questions.Load())
	}
	if row := readDirectoryTestStatus(t, p).Rows[0]; row.CheckState != accountCheckSkipped || !strings.Contains(row.CheckReason, "出站身份不可用") {
		t.Fatalf("expected actual detection skip cause in the account row: %+v", row)
	}

	p.mu.Lock()
	p.config.AdminAPIKey = ""
	p.mu.Unlock()
	if response := p.RequestDirectoryRefresh(ctx); response.GetApplied() || !strings.Contains(response.GetMessage(), "管理密钥") || reads.Load() != 3 {
		t.Fatalf("missing key must block the directory request with an explicit error: response=%v reads=%d", response, reads.Load())
	}
	cfg.AdminAPIKey = ""
	if result, err := readAdminAccounts(ctx, cfg); result != nil || err == nil || !strings.Contains(err.Error(), "管理密钥") || reads.Load() != 3 {
		t.Fatalf("directory reader must reject a missing key without HTTP: result=%v error=%v reads=%d", result, err, reads.Load())
	}
}

type unboundAdminDirectoryAccount struct {
	pluginv1.HostServiceClient
	attempted []int64
}

func (h *unboundAdminDirectoryAccount) ResolveOutboundIdentity(_ context.Context, request *pluginv1.ResolveOutboundIdentityRequest, _ ...grpc.CallOption) (*pluginv1.ResolveOutboundIdentityResponse, error) {
	h.attempted = append(h.attempted, request.GetAccountId())
	return &pluginv1.ResolveOutboundIdentityResponse{Found: false}, nil
}
