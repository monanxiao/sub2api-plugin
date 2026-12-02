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
	eligible, schedulingEnabled, _, _ = accountEligibilityState(a, now)
	return
}

func accountEligibilityReason(a *pluginv1.AccountInfo, now time.Time) (eligible, schedulingEnabled bool, reason string) {
	eligible, schedulingEnabled, _, reason = accountEligibilityState(a, now)
	return
}

// The directory and the check use the same eligibility decision.
func accountEligibilityState(a *pluginv1.AccountInfo, now time.Time) (eligible, schedulingEnabled bool, state, reason string) {
	if a == nil {
		return false, false, accountUnknown, "宿主返回空账号"
	}
	if a.IsShadow {
		return false, false, accountUnsupported, "shadow 账号不独立检测"
	}
	if a.Status != "active" {
		state := accountAbnormal
		switch a.Status {
		case "expired":
			state = accountExpired
		case "disabled", "inactive", "paused":
			state = accountPaused
		case "":
			state = accountUnknown
		}
		return false, false, state, "账号状态不是 active"
	}
	if a.Platform != "openai" || a.AccountType != "oauth" {
		return false, false, accountUnsupported, "仅支持 OpenAI OAuth 账号"
	}
	if len(bytes.TrimSpace(a.MetadataJson)) == 0 {
		if !a.Schedulable {
			return false, false, accountUnknown, "宿主标记不可调度，缺少状态元数据"
		}
		return true, true, accountUnchecked, ""
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(a.MetadataJson, &fields); err != nil {
		return false, false, accountUnknown, "账号状态元数据无法解析"
	}
	// The host uses Go field names. Also accept equivalent snake_case metadata.
	normalized := make(map[string]json.RawMessage, len(fields))
	for name, value := range fields {
		key := strings.ToLower(strings.ReplaceAll(name, "_", ""))
		if previous, exists := normalized[key]; exists && !bytes.Equal(previous, value) {
			return false, false, accountUnknown, "账号状态元数据存在冲突"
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
				return false, false, accountUnknown, "账号状态字段无法解析"
			}
		}
	}
	if autoPause != nil && *autoPause && expiry != nil && !now.Before(*expiry) {
		return false, false, accountExpired, "账号已到期并启用到期自动暂停"
	}
	for _, pause := range []struct {
		until  *time.Time
		state  string
		reason string
	}{
		{rateLimit, accountRateLimited, "账号限流尚未解除"},
		{overload, accountOverloaded, "账号过载尚未解除"},
		{tempPause, accountAbnormal, "账号临时异常暂停尚未解除"},
	} {
		if pause.until != nil && now.Before(*pause.until) {
			return false, false, pause.state, pause.reason
		}
	}
	if state := modelCooldownState(normalized["extra"], now); state != "" {
		return false, false, state, "模型限流或 AICredits 冷却中，或冷却状态无法确认"
	}
	if rawSwitch != nil && !*rawSwitch {
		return true, false, accountUnchecked, ""
	}
	if !a.Schedulable {
		return false, false, accountUnknown, "宿主标记不可调度，无法确认仅停止调度"
	}
	return true, true, accountUnchecked, ""
}

func modelCooldownState(rawExtra json.RawMessage, now time.Time) string {
	if len(rawExtra) == 0 {
		return ""
	}
	var extra struct {
		ModelRateLimits map[string]json.RawMessage `json:"model_rate_limits"`
	}
	if err := json.Unmarshal(rawExtra, &extra); err != nil {
		return accountUnknown
	}
	state := ""
	for _, raw := range extra.ModelRateLimits {
		var cooldown struct {
			ResetAt *time.Time `json:"rate_limit_reset_at"`
		}
		if err := json.Unmarshal(raw, &cooldown); err != nil || cooldown.ResetAt == nil {
			state = accountUnknown
			continue
		}
		if now.Before(*cooldown.ResetAt) {
			return accountRateLimited
		}
	}
	return state
}
