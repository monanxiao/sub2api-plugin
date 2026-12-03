package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"iqguard/internal/accountdirectory"
	"iqguard/internal/authrecovery/config"
)

type ActionResult struct {
	Profile *AccountProfile `json:"profile,omitempty"`
	Usage   *AccountUsage   `json:"usage,omitempty"`
}

type AccountUsage = accountdirectory.AccountUsage

type UsageWindow = accountdirectory.UsageWindow

// ReadWarehouseAccount reads only the host's saved account directory.
func ReadWarehouseAccount(ctx context.Context, c config.Config, email, action string) (ActionResult, error) {
	if action != "plan" && action != "usage" {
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
	if action == "usage" {
		if selected.Usage == nil {
			return ActionResult{}, errors.New("平台尚未记录该账号用量")
		}
		return ActionResult{
			Profile: &AccountProfile{ID: selected.ID, Email: selected.Email, StatusSource: "host_usage", CheckedAt: time.Now().UTC().Format(time.RFC3339Nano)},
			Usage:   selected.Usage,
		}, nil
	}
	result := ActionResult{Profile: &AccountProfile{
		ID: selected.ID, Email: selected.Email, PlanType: selected.PlanType,
		SubscriptionExpiresAt: selected.SubscriptionExpiresAt,
		TokenExpiresAt:        selected.TokenExpiresAt,
		StatusSource:          "host_saved_credentials", CheckedAt: selected.CheckedAt,
	}}
	if selected.PlanType == "" {
		return result, errors.New("平台尚未记录该账号套餐")
	}
	return result, nil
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
		if profile != nil {
			switch profile.AccountStatus {
			case "banned":
				return result, errors.New("账号已封禁")
			case "deactivated":
				return result, errors.New("账号已停用")
			case "suspended":
				return result, errors.New("账号已暂停")
			}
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
	result.PlanType = accountdirectory.SavedPlan(p.PlanType)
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
	return accountdirectory.SavedDate(raw)
}
