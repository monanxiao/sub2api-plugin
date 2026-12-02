package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"iqguard/internal/authrecovery/config"
)

const (
	platformAccountsPath = "/api/v1/admin/accounts"
	platformPageSize     = 100
	platformMaxPages     = 500
	platformMaxPageBytes = 4 << 20
)

// PlatformAccount is the display view of an account in the sub2api directory.
// Credentials and upstream error strings are excluded from the view.
type PlatformAccount struct {
	ID                    int64  `json:"id"`
	Name                  string `json:"name"`
	Email                 string `json:"email"`
	Status                string `json:"status"`
	AuthStatus            string `json:"auth_status"`
	LoginAvailable        bool   `json:"login_available"`
	LoginIssue            string `json:"login_issue"`
	PlanType              string `json:"plan_type"`
	SubscriptionExpiresAt string `json:"subscription_expires_at"`
	TokenExpiresAt        string `json:"token_expires_at"`
	ProxyID               *int64 `json:"proxy_id,omitempty"`
	CheckedAt             string `json:"checked_at"`
	StatusSource          string `json:"status_source"`
}

type platformAccountData struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Platform    string     `json:"platform"`
	Type        string     `json:"type"`
	Status      string     `json:"status"`
	Error       string     `json:"error_message"`
	Schedulable *bool      `json:"schedulable"`
	ProxyID     *int64     `json:"proxy_id"`
	ParentID    *int64     `json:"parent_account_id"`
	IsShadow    bool       `json:"is_shadow"`
	ExpiresAt   *int64     `json:"expires_at"`
	AutoPause   bool       `json:"auto_pause_on_expired"`
	RateUntil   *time.Time `json:"rate_limit_reset_at"`
	Overload    *time.Time `json:"overload_until"`
	TempUntil   *time.Time `json:"temp_unschedulable_until"`
	TempReason  string     `json:"temp_unschedulable_reason"`
	Credentials struct {
		Email              json.RawMessage `json:"email"`
		Plan               json.RawMessage `json:"plan_type"`
		SubscriptionExpiry json.RawMessage `json:"subscription_expires_at"`
		TokenExpiry        json.RawMessage `json:"expires_at"`
		ChatGPTAccountID   json.RawMessage `json:"chatgpt_account_id"`
		ChatGPTUserID      json.RawMessage `json:"chatgpt_user_id"`
	} `json:"credentials"`
	Extra struct {
		Email json.RawMessage `json:"email"`
	} `json:"extra"`
}

type platformAccountPage struct {
	Items []platformAccountData `json:"items"`
	Total *int                  `json:"total"`
	Page  int                   `json:"page"`
	Pages int                   `json:"pages"`
}

var errPlatformResponse = errors.New("宿主账号列表分页数据无效或不完整")

// ReadPlatformAccounts reads the administrator's directory. The HostService
// directory only returns active accounts and would omit authentication failures.
func ReadPlatformAccounts(ctx context.Context, c config.Config) ([]PlatformAccount, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
	defer cancel()
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	var accounts []platformAccountData
	var expectedTotal, expectedPages int
	seen := make(map[int64]struct{})
	for page := 1; ; page++ {
		result, err := readPlatformPage(ctx, client, c, page)
		if err != nil {
			return nil, time.Time{}, err
		}
		if page == 1 {
			expectedTotal, expectedPages = *result.Total, result.Pages
		}
		if *result.Total != expectedTotal || result.Pages != expectedPages ||
			len(seen)+len(result.Items) > expectedTotal || (page < expectedPages && len(result.Items) == 0) {
			return nil, time.Time{}, errPlatformResponse
		}
		for _, account := range result.Items {
			if _, duplicate := seen[account.ID]; account.ID <= 0 || duplicate {
				return nil, time.Time{}, errPlatformResponse
			}
			seen[account.ID] = struct{}{}
			if account.Platform == "openai" && account.Type == "oauth" && !account.IsShadow && account.ParentID == nil {
				accounts = append(accounts, account)
			}
		}
		if page == expectedPages {
			if len(seen) != expectedTotal {
				return nil, time.Time{}, errPlatformResponse
			}
			break
		}
		if len(seen) >= expectedTotal {
			return nil, time.Time{}, errPlatformResponse
		}
	}

	checkedAt := time.Now()
	library := make(map[string]int, len(c.LoginAccounts))
	for _, account := range c.LoginAccounts {
		library[normalizedPlatformEmail(account.Email)]++
	}
	rows := make([]PlatformAccount, 0, len(accounts))
	for _, account := range accounts {
		rows = append(rows, viewPlatformAccount(account, library, checkedAt))
	}
	return rows, checkedAt, nil
}

func readPlatformPage(ctx context.Context, client *http.Client, c config.Config, page int) (platformAccountPage, error) {
	var result platformAccountPage
	query := url.Values{
		"platform": {"openai"}, "type": {"oauth"}, "sort_by": {"id"}, "sort_order": {"asc"},
		"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(platformPageSize)},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.AdminBaseURL+platformAccountsPath+"?"+query.Encode(), nil)
	if err != nil {
		return result, errors.New("宿主管理地址无效")
	}
	request.Header.Set("X-API-Key", c.AdminAPIKey)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-cache, no-store")
	request.Header.Set("Pragma", "no-cache")
	response, err := client.Do(request)
	if err != nil {
		return result, errors.New("读取宿主账号列表失败，请检查管理地址与连接")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return result, fmt.Errorf("读取宿主账号列表失败（HTTP %d），请检查管理密钥与账号读取权限", response.StatusCode)
		}
		return result, fmt.Errorf("读取宿主账号列表失败（HTTP %d）", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, platformMaxPageBytes+1))
	if err != nil || len(body) > platformMaxPageBytes {
		return result, errPlatformResponse
	}
	var payload struct {
		Code *int                `json:"code"`
		Data platformAccountPage `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Code == nil || *payload.Code != 0 {
		return result, errPlatformResponse
	}
	result = payload.Data
	if result.Items == nil || result.Total == nil || *result.Total < 0 ||
		result.Page != page || result.Pages < page || result.Pages > platformMaxPages || len(result.Items) > platformPageSize {
		return result, errPlatformResponse
	}
	return result, nil
}

var (
	directoryAuthFailure = regexp.MustCompile(`(?i)(?:^(?:http\s+)?401(?:[\s:.,(]|$)|\b(?:http|status(?:[ _]code)?|oauth)\s*[:=]?\s*401\b|\b(?:unauthorized|unauthenticated|invalid_grant|token_expired|token_revoked|invalid_token|authentication failed|access_token expired)\b)`)
	directoryPlan        = regexp.MustCompile(`^[a-zA-Z0-9_. -]{1,80}$`)
)

func viewPlatformAccount(a platformAccountData, library map[string]int, checkedAt time.Time) PlatformAccount {
	row := PlatformAccount{
		ID:                    a.ID,
		Name:                  short(a.Name, 100),
		Status:                short(a.Status, 32),
		AuthStatus:            platformAuthStatus(a, checkedAt),
		SubscriptionExpiresAt: platformDate(a.Credentials.SubscriptionExpiry),
		TokenExpiresAt:        platformDate(a.Credentials.TokenExpiry),
		ProxyID:               a.ProxyID,
		CheckedAt:             checkedAt.Format(time.RFC3339),
		StatusSource:          "host_saved_credentials",
	}
	if plan := platformString(a.Credentials.Plan); directoryPlan.MatchString(plan) {
		row.PlanType = plan
	}
	credentialEmail := normalizedPlatformEmail(platformString(a.Credentials.Email))
	extraEmail := normalizedPlatformEmail(platformString(a.Extra.Email))
	if credentialEmail != "" && extraEmail != "" && credentialEmail != extraEmail {
		row.LoginIssue = "identity_ambiguous"
		return row
	}
	row.Email = credentialEmail
	if row.Email == "" {
		row.Email = extraEmail
	}
	if len(row.Email) > 254 || strings.Count(row.Email, "@") != 1 || strings.ContainsAny(row.Email, "\r\n\t ") || strings.HasPrefix(row.Email, "@") || strings.HasSuffix(row.Email, "@") {
		row.Email = ""
		row.LoginIssue = "email_missing"
		return row
	}
	switch library[row.Email] {
	case 0:
		row.LoginIssue = "credentials_missing"
	case 1:
		row.LoginAvailable = true
	default:
		row.LoginIssue = "credentials_ambiguous"
	}
	return row
}

func platformAuthStatus(a platformAccountData, now time.Time) string {
	if a.Status == "inactive" || a.Status == "disabled" || (a.Schedulable != nil && !*a.Schedulable) {
		return "paused"
	}
	if after(a.RateUntil, now) || after(a.Overload, now) || (a.AutoPause && a.ExpiresAt != nil && *a.ExpiresAt <= now.Unix()) || a.Status == "expired" {
		return "restricted"
	}
	if (a.Status == "error" && directoryAuthFailure.MatchString(a.Error)) ||
		((a.Status == "active" || a.Status == "error") && (a.TempUntil == nil || after(a.TempUntil, now)) && directoryAuthFailure.MatchString(a.TempReason)) {
		return "auth_error"
	}
	if after(a.TempUntil, now) {
		return "restricted"
	}
	if a.Status == "active" && a.Schedulable != nil && *a.Schedulable {
		return "normal"
	}
	return "unknown"
}

func after(value *time.Time, now time.Time) bool { return value != nil && value.After(now) }

func normalizedPlatformEmail(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func platformString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func platformDate(raw json.RawMessage) string {
	value := platformString(raw)
	if parsed, err := time.Parse(time.DateOnly, value); err == nil {
		return parsed.Format(time.DateOnly)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil && !parsed.IsZero() {
		return parsed.UTC().Format(time.RFC3339)
	}
	if value == "" {
		value = string(raw)
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number <= 0 {
		return ""
	}
	if number >= 1e12 {
		number /= 1000
	}
	if number > 253402300799 {
		return ""
	}
	return time.Unix(number, 0).UTC().Format(time.RFC3339)
}
