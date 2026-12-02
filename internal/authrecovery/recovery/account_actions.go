package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"iqguard/internal/authrecovery/config"
)

type ActionResult struct {
	Profile  *AccountProfile  `json:"profile,omitempty"`
	Profiles []AccountProfile `json:"profiles,omitempty"`
	Usage    *AccountUsage    `json:"usage,omitempty"`
}

type AccountUsage struct {
	FiveHour *UsageWindow `json:"five_hour,omitempty"`
	SevenDay *UsageWindow `json:"seven_day,omitempty"`
}

type UsageWindow struct {
	Utilization *float64 `json:"utilization"`
}

type openAIAccountQuota struct {
	UserID    string `json:"user_id"`
	AccountID string `json:"account_id"`
	Email     string `json:"email"`
	PlanType  string `json:"plan_type"`
	FetchedAt int64  `json:"fetched_at"`
	RateLimit struct {
		PrimaryWindow   *openAIQuotaWindow `json:"primary_window"`
		SecondaryWindow *openAIQuotaWindow `json:"secondary_window"`
	} `json:"rate_limit"`
}

type openAIQuotaWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds int64    `json:"limit_window_seconds"`
}

// ReadWarehouseAccount resolves a unique host OAuth account and queries OpenAI
// through the host's live quota endpoint.
func ReadWarehouseAccount(ctx context.Context, c config.Config, email, action string) (ActionResult, error) {
	var operation string
	switch action {
	case "plan":
		operation = "查询账号套餐"
	case "usage":
		operation = "查询账号用量"
	default:
		return ActionResult{}, errors.New("账号仓库操作无效")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
	defer cancel()
	email = normalizedPlatformEmail(email)
	if email == "" {
		return ActionResult{}, errors.New("账号仓库操作的邮箱无效")
	}
	rows, _, err := ReadPlatformAccounts(ctx, c)
	if err != nil {
		return ActionResult{}, err
	}
	var selected PlatformAccount
	for _, row := range rows {
		if row.Email != email {
			continue
		}
		if selected.ID != 0 {
			return ActionResult{}, errors.New("邮箱匹配到多个平台账号，请先处理重复关联")
		}
		selected = row
	}
	if selected.ID == 0 {
		return ActionResult{}, errors.New("账号尚未关联，请先登录")
	}
	profile, err := readPlatformAccountQuota(ctx, c, selected, operation)
	if err != nil {
		return ActionResult{}, err
	}
	usage := profile.Usage
	profile.Usage = nil
	result := ActionResult{Profile: &profile}
	if action == "plan" {
		if profile.PlanType == "" {
			return result, errors.New("上游本次未返回套餐信息")
		}
		return result, nil
	}
	if usage == nil {
		return result, errors.New("上游本次未返回可读取的用量")
	}
	result.Usage = usage
	return result, nil
}

func readPlatformAccountQuota(ctx context.Context, c config.Config, row PlatformAccount, operation string) (AccountProfile, error) {
	before, err := warehouseAccountIdentity(ctx, c, row.ID, row.Email)
	if err != nil {
		return AccountProfile{}, err
	}
	if before.accountID == "" {
		return AccountProfile{}, errors.New("平台账号缺少上游账号标识，请重新授权后重试")
	}
	var quota openAIAccountQuota
	path := fmt.Sprintf("/api/v1/admin/openai/accounts/%d/quota", row.ID)
	started := time.Now()
	if err := readWarehouseData(ctx, c, path, 64<<10, operation, &quota); err != nil {
		return AccountProfile{}, err
	}
	// The timestamp is reported in seconds by the host. Allow clock skew when
	// checking that it is consistent with the current request.
	const clockTolerance = 2 * time.Minute
	fetchedAt := time.Unix(quota.FetchedAt, 0)
	if fetchedAt.Before(started.Add(-clockTolerance)) || fetchedAt.After(time.Now().Add(clockTolerance)) {
		return AccountProfile{}, fmt.Errorf("%s失败，未取得本次上游查询时间", operation)
	}
	if id := strings.TrimSpace(quota.AccountID); id != "" && id != before.accountID {
		return AccountProfile{}, errors.New("上游返回的账号身份与平台账号不匹配，请重新授权后重试")
	}
	if user := strings.TrimSpace(quota.UserID); user != "" && before.userID != "" && user != before.userID {
		return AccountProfile{}, errors.New("上游返回的账号身份与平台账号不匹配，请重新授权后重试")
	}
	if upstreamEmail := normalizedPlatformEmail(quota.Email); upstreamEmail != "" && upstreamEmail != row.Email {
		return AccountProfile{}, errors.New("上游返回的账号身份与平台账号不匹配，请重新授权后重试")
	}
	after, err := warehouseAccountIdentity(ctx, c, row.ID, row.Email)
	if err != nil || before != after {
		return AccountProfile{}, errors.New("平台账号在查询期间变更，请刷新后重试")
	}
	profile := &AccountProfile{
		ID: row.ID, Email: row.Email, AccountStatus: "available",
		StatusSource: "upstream_quota", CheckedAt: fetchedAt.UTC().Format(time.RFC3339),
		ProfileError: "subscription_expiry_unavailable",
	}
	if plan := strings.TrimSpace(quota.PlanType); directoryPlan.MatchString(plan) {
		profile.PlanType = plan
	} else {
		profile.ProfileError = "plan_unavailable," + profile.ProfileError
	}
	usage := quota.usage()
	if usage.FiveHour != nil || usage.SevenDay != nil {
		profile.Usage = &usage
	}
	return *profile, nil
}

func (q openAIAccountQuota) usage() AccountUsage {
	var usage AccountUsage
	for _, window := range []*openAIQuotaWindow{q.RateLimit.PrimaryWindow, q.RateLimit.SecondaryWindow} {
		if window == nil || window.UsedPercent == nil {
			continue
		}
		value := *window.UsedPercent
		if value < 0 || math.IsInf(value, 0) || math.IsNaN(value) {
			continue
		}
		switch window.LimitWindowSeconds {
		case 5 * 60 * 60:
			if usage.FiveHour == nil {
				usage.FiveHour = &UsageWindow{Utilization: window.UsedPercent}
			}
		case 7 * 24 * 60 * 60:
			if usage.SevenDay == nil {
				usage.SevenDay = &UsageWindow{Utilization: window.UsedPercent}
			}
		}
	}
	return usage
}

type accountIdentity struct {
	userID, accountID string
}

func warehouseAccountIdentity(ctx context.Context, c config.Config, id int64, email string) (accountIdentity, error) {
	var account struct {
		platformAccountData
		Credentials struct {
			Email            json.RawMessage `json:"email"`
			ChatGPTUserID    json.RawMessage `json:"chatgpt_user_id"`
			ChatGPTAccountID json.RawMessage `json:"chatgpt_account_id"`
			OrganizationID   json.RawMessage `json:"organization_id"`
		} `json:"credentials"`
	}
	path := fmt.Sprintf("%s/%d", platformAccountsPath, id)
	if err := readWarehouseData(ctx, c, path, platformMaxPageBytes, "核对平台账号", &account); err != nil {
		return accountIdentity{}, err
	}
	account.platformAccountData.Credentials.Email = account.Credentials.Email
	if account.ID != id || account.Platform != "openai" || account.Type != "oauth" || account.IsShadow || account.ParentID != nil ||
		viewPlatformAccount(account.platformAccountData, nil, time.Now()).Email != email {
		return accountIdentity{}, errors.New("平台账号身份已变化，请刷新后重试")
	}
	accountID := strings.TrimSpace(platformString(account.Credentials.ChatGPTAccountID))
	if accountID == "" {
		accountID = strings.TrimSpace(platformString(account.Credentials.OrganizationID))
	}
	return accountIdentity{
		userID: strings.TrimSpace(platformString(account.Credentials.ChatGPTUserID)), accountID: accountID,
	}, nil
}

func readWarehouseData(ctx context.Context, c config.Config, path string, maxBytes int64, operation string, data any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.AdminBaseURL+path, nil)
	if err != nil {
		return errors.New("宿主管理地址无效")
	}
	request.Header.Set("X-API-Key", c.AdminAPIKey)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-cache, no-store")
	request.Header.Set("Pragma", "no-cache")
	transport := &http.Transport{TLSHandshakeTimeout: 15 * time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%s失败，请检查宿主连接", operation)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s失败（HTTP %d）", operation, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	payload := struct {
		Code *int             `json:"code"`
		Data *json.RawMessage `json:"data"`
	}{}
	if err != nil || int64(len(body)) > maxBytes || json.Unmarshal(body, &payload) != nil || payload.Code == nil || *payload.Code != 0 ||
		payload.Data == nil || json.Unmarshal(*payload.Data, data) != nil {
		return fmt.Errorf("%s失败，宿主响应无效", operation)
	}
	return nil
}

func LoginWarehouseAccount(ctx context.Context, c config.Config, requestID, email string) (ActionResult, error) {
	digest := sha256.Sum256([]byte("warehouse-login:" + requestID))
	workerID := hex.EncodeToString(digest[:16])
	out, err := workerCall(ctx, c, http.MethodPost, "/v1/warehouse-action", map[string]any{
		"request_id": workerID, "email": email, "action": "login", "host_origin": c.AdminBaseURL,
	})
	if err != nil {
		return ActionResult{}, err
	}
	if out.RequestID != workerID || normalizedPlatformEmail(out.Email) != email {
		return ActionResult{}, errors.New("登录执行器返回的任务或账号身份不匹配")
	}
	profile := out.Profile
	if profile != nil {
		profile = cleanActionProfile(profile, email)
	}
	result := ActionResult{Profile: profile}
	if !out.OK {
		if profile != nil && (profile.AccountStatus == "banned" || profile.AccountStatus == "deactivated" || profile.AccountStatus == "suspended") {
			return result, errors.New("账号已封禁")
		}
		switch out.Code {
		case "credentials_missing":
			return result, errors.New("登录执行器未找到对应的账号仓库凭据")
		case "identity_ambiguous":
			return result, errors.New("邮箱匹配到多个平台账号，请先处理重复关联")
		case "login_busy":
			return result, errors.New("登录执行器正在处理其他账号")
		default:
			return result, errors.New("登录未完成，请核对账号凭据、代理和执行器状态")
		}
	}
	if out.AccountID <= 0 || (profile != nil && profile.ID != out.AccountID) {
		return ActionResult{}, errors.New("登录执行器未返回可核验的平台账号")
	}
	if profile == nil {
		result.Profile = &AccountProfile{ID: out.AccountID, Email: email, AccountStatus: "authenticated", StatusSource: "oauth_login", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	}
	return result, nil
}

func cleanActionProfile(p *AccountProfile, email string) *AccountProfile {
	if normalizedPlatformEmail(p.Email) != email || p.ID < 0 {
		return nil
	}
	result := &AccountProfile{ID: p.ID, Email: email, StatusSource: "oauth_login", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	if directoryPlan.MatchString(p.PlanType) {
		result.PlanType = p.PlanType
	}
	result.SubscriptionExpiresAt = platformDateString(p.SubscriptionExpiresAt)
	result.TokenExpiresAt = platformDateString(p.TokenExpiresAt)
	switch p.AccountStatus {
	case "normal", "available", "authenticated", "banned", "deactivated", "suspended":
		result.AccountStatus = p.AccountStatus
	}
	return result
}

func platformDateString(value string) string {
	raw, _ := json.Marshal(value)
	return platformDate(raw)
}
