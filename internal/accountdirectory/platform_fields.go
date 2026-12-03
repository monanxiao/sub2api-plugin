package accountdirectory

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DisplayFacts contains sanitized subscription and usage fields.
type DisplayFacts struct {
	PlanType              string        `json:"plan_type,omitempty"`
	SubscriptionExpiresAt string        `json:"subscription_expires_at,omitempty"`
	Usage                 *AccountUsage `json:"usage,omitempty"`
}

type AccountUsage struct {
	FiveHour     *UsageWindow `json:"five_hour,omitempty"`
	SevenDay     *UsageWindow `json:"seven_day,omitempty"`
	CheckedAt    string       `json:"checked_at,omitempty"`
	StatusSource string       `json:"status_source,omitempty"`
}

type UsageWindow struct {
	Utilization *float64 `json:"utilization"`
}

var savedPlanPattern = regexp.MustCompile(`^[a-zA-Z0-9_. -]{1,80}$`)

// SavedPlan validates a platform plan label before display.
func SavedPlan(value string) string {
	if savedPlanPattern.MatchString(value) {
		return value
	}
	return ""
}

// DisplayFacts exposes the account fields shared by both plugin pages.
func (account Account) DisplayFacts(now time.Time) DisplayFacts {
	return DisplayFacts{
		PlanType:              SavedPlan(rawString(account.Credentials.Plan)),
		SubscriptionExpiresAt: SavedDate(account.Credentials.SubscriptionExpiry),
		Usage:                 recordedPlatformUsage(account, now),
	}
}

// These fields are the host's saved Codex usage snapshot. Reading them never
// calls the host's active usage or upstream quota endpoints.
func recordedPlatformUsage(account Account, now time.Time) *AccountUsage {
	extra := account.Extra
	updatedAt := SavedDate(extra.UsageUpdatedAt)
	if _, err := time.Parse(time.RFC3339, updatedAt); err != nil {
		updatedAt = ""
	}
	usage := &AccountUsage{
		FiveHour:     recordedUsageWindow(extra.FiveHourUsedPercent, extra.FiveHourResetAt, extra.FiveHourResetAfter, updatedAt, now),
		SevenDay:     recordedUsageWindow(extra.SevenDayUsedPercent, extra.SevenDayResetAt, extra.SevenDayResetAfter, updatedAt, now),
		CheckedAt:    updatedAt,
		StatusSource: "host_usage",
	}
	if usage.FiveHour == nil && usage.SevenDay == nil {
		return nil
	}
	return usage
}

func recordedUsageWindow(raw, resetRaw, resetAfterRaw json.RawMessage, updatedAt string, now time.Time) *UsageWindow {
	used, ok := recordedUsageNumber(raw)
	if !ok {
		return nil
	}
	resetAt, err := time.Parse(time.RFC3339, SavedDate(resetRaw))
	if err != nil {
		if sampledAt, err := time.Parse(time.RFC3339, updatedAt); err == nil {
			if seconds, ok := recordedUsageNumber(resetAfterRaw); ok && seconds > 0 && seconds <= float64(math.MaxInt64/int64(time.Second)) {
				resetAt = sampledAt.Add(time.Duration(seconds) * time.Second)
			}
		}
	}
	// Match the platform's display when a saved window has already reset.
	if !resetAt.IsZero() && !now.Before(resetAt) {
		used = 0
	}
	return &UsageWindow{Utilization: &used}
}

func recordedUsageNumber(raw json.RawMessage) (float64, bool) {
	value := strings.TrimSpace(string(raw))
	if len(value) > 0 && value[0] == '"' {
		if json.Unmarshal(raw, &value) != nil {
			return 0, false
		}
	}
	number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	return number, err == nil && number >= 0 && !math.IsInf(number, 0) && !math.IsNaN(number)
}

func rawString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

// SavedDate normalizes supported platform timestamps without exposing arbitrary input.
func SavedDate(raw json.RawMessage) string {
	value := rawString(raw)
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
