package recovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"iqguard/internal/authrecovery/config"
)

const warehouseAccountRow = `{"id":7,"platform":"openai","type":"oauth","credentials":{"email":"one@example.test","organization_id":"acct-first","chatgpt_user_id":"user-one","plan_type":"free","subscription_expires_at":"2027-01-01","access_token":"fixture-secret"}}`

func TestWarehousePlanOnlyReadsPlatformData(t *testing.T) {
	for _, tc := range []struct{ name, plan, expiry, tokenExpiry string }{
		{"saved-subscription", "plus", "2027-01-01", "2027-12-31"},
		{"no-subscription-expiry", "free", "", "2027-12-31"},
		{"no-plan", "", "2027-01-01", "2027-12-31"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("X-API-Key") != "fixture-key" {
					t.Errorf("plan must only read the platform directory: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprintf(w, `{"code":0,"data":{"page":1,"pages":1,"total":1,"items":[{"id":7,"platform":"openai","type":"oauth","credentials":{"email":"one@example.test","plan_type":%q,"subscription_expires_at":%q,"expires_at":%q,"access_token":"fixture-secret"}}]}}`, tc.plan, tc.expiry, tc.tokenExpiry)
			}))
			defer srv.Close()
			c := config.Default()
			c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-key"
			result, err := ReadWarehouseAccount(context.Background(), c, "one@example.test", "plan")
			if requests.Load() != 1 || (err != nil) != (tc.plan == "") || tc.plan == "" && err.Error() != "平台尚未记录该账号套餐" {
				t.Fatalf("unexpected platform read result: requests=%d error=%v", requests.Load(), err)
			}
			p := result.Profile
			if p == nil || p.ID != 7 || p.Email != "one@example.test" || p.PlanType != tc.plan || p.SubscriptionExpiresAt != tc.expiry ||
				p.AccountStatus != "" || p.StatusSource != "host_saved_credentials" || result.Usage != nil || p.CheckedAt == "" {
				t.Fatalf("platform records must not be changed or supplemented: %+v", result)
			}
			raw, err := json.Marshal(result)
			if err != nil || strings.Contains(string(raw), "fixture-secret") {
				t.Fatal("platform read exposed credentials")
			}
		})
	}
}

func TestWarehouseLoginPreservesDistinctAccountStatus(t *testing.T) {
	for _, tc := range []struct{ state, code, message string }{
		{"banned", "account_banned", "账号已封禁"},
		{"deactivated", "account_deactivated", "账号已停用"},
		{"suspended", "account_suspended", "账号已暂停"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input map[string]string
				if r.Method != http.MethodPost || r.URL.Path != "/v1/warehouse-action" || r.Header.Get("Authorization") != "Bearer fixture-worker-token" ||
					json.NewDecoder(r.Body).Decode(&input) != nil || input["email"] != "one@example.test" || input["host_origin"] != "https://host.example.test" ||
					input["action"] != "login" || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(input["request_id"]) || len(input) != 4 {
					t.Error("invalid warehouse login worker request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fmt.Fprintf(w, `{"ok":false,"request_id":%q,"email":"one@example.test","code":%q,"profile":{"email":"one@example.test","account_status":%q,"profile_error":"fixture-secret","subscription_expires_at":"fixture-secret"}}`, input["request_id"], tc.code, tc.state)
			}))
			defer srv.Close()
			c := config.Default()
			c.AdminBaseURL = "https://host.example.test"
			c.LoginWorkerURL, c.LoginWorkerToken = srv.URL, "fixture-worker-token"
			result, err := LoginWarehouseAccount(context.Background(), c, "login-20261202-7-1", "one@example.test")
			if err == nil || err.Error() != tc.message || result.Profile == nil || result.Profile.AccountStatus != tc.state || result.Profile.SubscriptionExpiresAt != "" || result.Profile.ProfileError != "" || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatalf("account status was conflated or secret filtering lost: %+v %v", result, err)
			}
		})
	}
}
