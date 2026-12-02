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
	"time"

	"iqguard/internal/authrecovery/config"
)

const warehouseAccountRow = `{"id":7,"platform":"openai","type":"oauth","credentials":{"email":"one@example.test","organization_id":"acct-first","chatgpt_user_id":"user-one","plan_type":"free","subscription_expires_at":"2027-01-01","access_token":"fixture-secret"}}`

func TestWarehousePlanAndUsageReadCurrentQuota(t *testing.T) {
	fetchedAt := time.Now().Unix()
	var quotaReads atomic.Int32
	var detailReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-API-Key") != "fixture-key" || !strings.Contains(r.Header.Get("Cache-Control"), "no-store") {
			t.Error("requested account data without the expected authentication or cache controls")
		}
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":1,"total":1,"items":[`+warehouseAccountRow+`]}}`)
		case "/api/v1/admin/accounts/7":
			detailReads.Add(1)
			fmt.Fprint(w, `{"code":0,"data":`+warehouseAccountRow+`}`)
		case "/api/v1/admin/openai/accounts/7/quota":
			plan := "plus"
			if quotaReads.Add(1) > 1 {
				plan = "pro"
			}
			fmt.Fprintf(w, `{"code":0,"data":{"account_id":"acct-first","user_id":"user-one","email":"ONE@example.test","plan_type":%q,"fetched_at":%d,"rate_limit":{"primary_window":{"limit_window_seconds":604800,"used_percent":0},"secondary_window":{"limit_window_seconds":18000,"used_percent":42.5}},"secret":"fixture-secret"}}`, plan, fetchedAt)
		default:
			t.Errorf("unexpected host path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-key"
	for _, tc := range []struct{ action, plan string }{{"plan", "plus"}, {"usage", "pro"}} {
		result, err := ReadWarehouseAccount(context.Background(), c, "one@example.test", tc.action)
		if err != nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		profile := result.Profile
		if profile == nil || profile.ID != 7 || profile.Email != "one@example.test" || profile.PlanType != tc.plan ||
			profile.SubscriptionExpiresAt != "" || profile.ProfileError != "subscription_expiry_unavailable" || profile.StatusSource != "upstream_quota" ||
			profile.AccountStatus != "available" || profile.CheckedAt != time.Unix(fetchedAt, 0).UTC().Format(time.RFC3339) {
			t.Fatalf("%s incorrectly reports quota freshness or fields: %+v", tc.action, profile)
		}
		usage := result.Usage
		if tc.action == "usage" {
			if usage == nil || usage.FiveHour == nil || *usage.FiveHour.Utilization != 42.5 || usage.SevenDay == nil || *usage.SevenDay.Utilization != 0 {
				t.Fatalf("window durations or true zero quota were lost: %+v", usage)
			}
		} else if usage != nil {
			t.Fatal("plan query unexpectedly published a usage result")
		}
		raw, err := json.Marshal(result)
		if err != nil || strings.Contains(string(raw), "fixture-secret") {
			t.Fatal("account actions may only publish the sanitized result")
		}
	}
	if quotaReads.Load() != 2 || detailReads.Load() != 4 {
		t.Fatalf("expected fresh quota and identity recheck for both actions, got quota=%d detail=%d", quotaReads.Load(), detailReads.Load())
	}
}

func TestWarehouseQuotaRejectsStaleAndUnverifiedResponses(t *testing.T) {
	liveData := fmt.Sprintf(`{"account_id":"acct-first","user_id":"user-one","plan_type":"plus","fetched_at":%d,"rate_limit":{"primary_window":{"limit_window_seconds":18000,"used_percent":23}}}`, time.Now().Unix())
	staleData := fmt.Sprintf(`{"account_id":"acct-first","plan_type":"plus","fetched_at":%d}`, time.Now().Add(-10*time.Minute).Unix())
	for _, tc := range []struct {
		name, data, secondIdentity, message string
		status                              int
	}{
		{"account-swapped", liveData, strings.Replace(warehouseAccountRow, "acct-first", "acct-swapped", 1), "平台账号在查询期间变更", http.StatusOK},
		{"upstream-account-mismatch", strings.Replace(liveData, "acct-first", "acct-other", 1), warehouseAccountRow, "上游返回的账号身份", http.StatusOK},
		{"upstream-user-mismatch", strings.Replace(liveData, "user-one", "user-other", 1), warehouseAccountRow, "上游返回的账号身份", http.StatusOK},
		{"stale-quota", staleData, warehouseAccountRow, "未取得本次上游查询时间", http.StatusOK},
		{"no-fetched-at", `{"account_id":"acct-first","plan_type":"plus"}`, warehouseAccountRow, "未取得本次上游查询时间", http.StatusOK},
		{"no-data", `null`, warehouseAccountRow, "宿主响应无效", http.StatusOK},
		{"upstream-failure", `null`, warehouseAccountRow, "HTTP 502", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var detailReads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":1,"total":1,"items":[`+warehouseAccountRow+`]}}`)
				case "/api/v1/admin/accounts/7":
					row := warehouseAccountRow
					if detailReads.Add(1) == 2 {
						row = tc.secondIdentity
					}
					fmt.Fprint(w, `{"code":0,"data":`+row+`}`)
				case "/api/v1/admin/openai/accounts/7/quota":
					w.WriteHeader(tc.status)
					fmt.Fprint(w, `{"code":0,"data":`+tc.data+`,"message":"fixture-upstream-secret"}`)
				default:
					t.Errorf("unexpected host path: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := config.Default()
			c.AdminBaseURL = srv.URL
			result, err := ReadWarehouseAccount(context.Background(), c, "one@example.test", "usage")
			if err == nil || !strings.Contains(err.Error(), tc.message) || strings.Contains(err.Error(), "fixture-upstream-secret") ||
				result.Usage != nil || result.Profile != nil {
				t.Fatalf("expected safe error without an account result: %v %+v", err, result)
			}
		})
	}
}

func TestWarehouseQuotaMissingFieldsStayUnknown(t *testing.T) {
	fetchedAt := time.Now().Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":1,"total":1,"items":[`+warehouseAccountRow+`]}}`)
		case "/api/v1/admin/accounts/7":
			fmt.Fprint(w, `{"code":0,"data":`+warehouseAccountRow+`}`)
		case "/api/v1/admin/openai/accounts/7/quota":
			// An unrecognized window and an absent percentage cannot imply zero.
			fmt.Fprintf(w, `{"code":0,"data":{"fetched_at":%d,"rate_limit":{"primary_window":{"limit_window_seconds":3600,"used_percent":0},"secondary_window":{"limit_window_seconds":18000,"used_percent":null}}}}`, fetchedAt)
		default:
			t.Errorf("unexpected host path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := config.Default()
	c.AdminBaseURL = srv.URL
	for _, tc := range []struct{ action, message string }{{"plan", "本次未返回套餐"}, {"usage", "本次未返回可读取的用量"}} {
		result, err := ReadWarehouseAccount(context.Background(), c, "one@example.test", tc.action)
		if err == nil || !strings.Contains(err.Error(), tc.message) || result.Usage != nil || result.Profile == nil ||
			result.Profile.PlanType != "" || result.Profile.SubscriptionExpiresAt != "" ||
			result.Profile.ProfileError != "plan_unavailable,subscription_expiry_unavailable" {
			t.Fatalf("%s must leave missing data unknown: %+v %v", tc.action, result, err)
		}
	}
}

func TestWarehouseLoginTranslatesIDAndPreservesOnlyVerifiedBan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input map[string]string
		if r.Method != http.MethodPost || r.URL.Path != "/v1/warehouse-action" || r.Header.Get("Authorization") != "Bearer fixture-worker-token" ||
			json.NewDecoder(r.Body).Decode(&input) != nil || input["email"] != "one@example.test" || input["host_origin"] != "https://host.example.test" ||
			input["action"] != "login" || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(input["request_id"]) || len(input) != 4 {
			t.Error("invalid warehouse login worker request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"ok":false,"request_id":%q,"email":"one@example.test","code":"account_deactivated","profile":{"email":"one@example.test","account_status":"deactivated","profile_error":"fixture-secret","subscription_expires_at":"fixture-secret"}}`, input["request_id"])
	}))
	defer srv.Close()
	c := config.Default()
	c.AdminBaseURL = "https://host.example.test"
	c.LoginWorkerURL, c.LoginWorkerToken = srv.URL, "fixture-worker-token"
	result, err := LoginWarehouseAccount(context.Background(), c, "login-20261202-7-1", "one@example.test")
	if err == nil || result.Profile == nil || result.Profile.AccountStatus != "deactivated" || result.Profile.SubscriptionExpiresAt != "" || result.Profile.ProfileError != "" || strings.Contains(err.Error(), "fixture-secret") {
		t.Fatalf("verified ban or secret filtering lost: %+v %v", result, err)
	}
}
