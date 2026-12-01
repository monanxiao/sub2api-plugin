package guard

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

// HostService sends Account.IsSchedulable as its aggregate flag and the raw
// switch and cooldown windows in MetadataJson. A closed switch is eligible
// for a recovery check only when the metadata confirms the cause.
func accountEligibility(a *pluginv1.AccountInfo, now time.Time) (eligible, schedulingEnabled bool) {
	eligible, schedulingEnabled, _ = accountEligibilityReason(a, now)
	return
}

// Return the reason at the same branch that decides eligibility, so the UI and
// actual checks cannot disagree about why an account was excluded.
func accountEligibilityReason(a *pluginv1.AccountInfo, now time.Time) (eligible, schedulingEnabled bool, reason string) {
	if a == nil {
		return false, false, "宿主返回空账号"
	}
	if a.IsShadow {
		return false, false, "shadow 账号不独立检测"
	}
	if a.Status != "active" {
		return false, false, "账号状态不是 active"
	}
	if a.Platform != "openai" || a.AccountType != "oauth" {
		return false, false, "仅支持 OpenAI OAuth 账号"
	}
	if len(bytes.TrimSpace(a.MetadataJson)) == 0 {
		if !a.Schedulable {
			return false, false, "宿主标记不可调度，缺少状态元数据"
		}
		return true, true, ""
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(a.MetadataJson, &fields); err != nil {
		return false, false, "账号状态元数据无法解析"
	}
	// The host uses Go field names. Also accept equivalent snake_case metadata.
	normalized := make(map[string]json.RawMessage, len(fields))
	for name, value := range fields {
		key := strings.ToLower(strings.ReplaceAll(name, "_", ""))
		if previous, exists := normalized[key]; exists && !bytes.Equal(previous, value) {
			return false, false, "账号状态元数据存在冲突"
		}
		normalized[key] = value
	}
	var rawSwitch, autoPause *bool
	var expiry, rateLimit, overload, tempPause *time.Time
	for key, dest := range map[string]any{
		"schedulable": &rawSwitch, "autopauseonexpired": &autoPause,
		"expiresat": &expiry, "ratelimitresetat": &rateLimit,
		"overloaduntil": &overload, "tempunschedulableuntil": &tempPause,
	} {
		if value, exists := normalized[key]; exists {
			if err := json.Unmarshal(value, dest); err != nil {
				return false, false, "账号状态字段无法解析"
			}
		}
	}
	if autoPause != nil && *autoPause && expiry != nil && !now.Before(*expiry) {
		return false, false, "账号已到期并启用到期自动暂停"
	}
	for _, pause := range []struct {
		until  *time.Time
		reason string
	}{
		{rateLimit, "账号限流尚未解除"},
		{overload, "账号过载尚未解除"},
		{tempPause, "账号临时异常暂停尚未解除"},
	} {
		if pause.until != nil && now.Before(*pause.until) {
			return false, false, pause.reason
		}
	}
	if modelCooldownActive(normalized["extra"], now) {
		return false, false, "模型限流或 AICredits 冷却中，或冷却状态无法确认"
	}
	if rawSwitch != nil && !*rawSwitch {
		return true, false, ""
	}
	if !a.Schedulable {
		return false, false, "宿主标记不可调度，无法确认仅停止调度"
	}
	return true, true, ""
}

func modelCooldownActive(rawExtra json.RawMessage, now time.Time) bool {
	if len(rawExtra) == 0 {
		return false
	}
	var extra struct {
		ModelRateLimits map[string]json.RawMessage `json:"model_rate_limits"`
	}
	if err := json.Unmarshal(rawExtra, &extra); err != nil {
		return true
	}
	// The account status indicator treats any active model cooldown as abnormal.
	for _, raw := range extra.ModelRateLimits {
		var cooldown struct {
			ResetAt *time.Time `json:"rate_limit_reset_at"`
		}
		if err := json.Unmarshal(raw, &cooldown); err != nil || cooldown.ResetAt == nil || now.Before(*cooldown.ResetAt) {
			return true
		}
	}
	return false
}
