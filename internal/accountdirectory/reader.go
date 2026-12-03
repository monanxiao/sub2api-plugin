// Package accountdirectory reads the sub2api host's OpenAI OAuth account directory.
package accountdirectory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	platformAccountsPath = "/api/v1/admin/accounts"
	platformPageSize     = 100
	platformMaxPages     = 500
	platformMaxPageBytes = 4 << 20
)

// Account contains the host account fields used for display and scheduling checks.
type Account struct {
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
		ModelRateLimits     json.RawMessage `json:"model_rate_limits"`
		Email               json.RawMessage `json:"email"`
		FiveHourUsedPercent json.RawMessage `json:"codex_5h_used_percent"`
		SevenDayUsedPercent json.RawMessage `json:"codex_7d_used_percent"`
		FiveHourResetAt     json.RawMessage `json:"codex_5h_reset_at"`
		SevenDayResetAt     json.RawMessage `json:"codex_7d_reset_at"`
		FiveHourResetAfter  json.RawMessage `json:"codex_5h_reset_after_seconds"`
		SevenDayResetAfter  json.RawMessage `json:"codex_7d_reset_after_seconds"`
		UsageUpdatedAt      json.RawMessage `json:"codex_usage_updated_at"`
	} `json:"extra"`
}

type platformAccountPage struct {
	Items []Account `json:"items"`
	Total *int      `json:"total"`
	Page  int       `json:"page"`
	Pages int       `json:"pages"`
}

var errPlatformResponse = errors.New("宿主账号列表分页数据无效或不完整")

// Read fetches every page before returning non-shadow OpenAI OAuth accounts.
func Read(ctx context.Context, baseURL, key string, timeout time.Duration) ([]Account, time.Time, error) {
	if strings.TrimSpace(key) == "" {
		return nil, time.Time{}, errors.New("请先配置宿主管理密钥和账号读取权限")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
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

	var accounts []Account
	var expectedTotal, expectedPages int
	seen := make(map[int64]struct{})
	for page := 1; ; page++ {
		result, err := readPlatformPage(ctx, client, baseURL, key, page)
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

	return accounts, time.Now(), nil
}

func readPlatformPage(ctx context.Context, client *http.Client, baseURL, key string, page int) (platformAccountPage, error) {
	var result platformAccountPage
	query := url.Values{
		"platform": {"openai"}, "type": {"oauth"}, "sort_by": {"id"}, "sort_order": {"asc"},
		"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(platformPageSize)},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+platformAccountsPath+"?"+query.Encode(), nil)
	if err != nil {
		return result, errors.New("宿主管理地址无效")
	}
	request.Header.Set("X-API-Key", key)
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
