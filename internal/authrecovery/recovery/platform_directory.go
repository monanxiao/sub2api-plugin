package recovery

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"iqguard/internal/accountdirectory"
	"iqguard/internal/authrecovery/config"
)

// PlatformAccount is the display view of an account in the sub2api directory.
// Credentials and upstream error strings are excluded from the view.
type PlatformAccount struct {
	ID                    int64         `json:"id"`
	Name                  string        `json:"name"`
	Email                 string        `json:"email"`
	Status                string        `json:"status"`
	AuthStatus            string        `json:"auth_status"`
	LoginAvailable        bool          `json:"login_available"`
	LoginIssue            string        `json:"login_issue"`
	PlanType              string        `json:"plan_type"`
	SubscriptionExpiresAt string        `json:"subscription_expires_at"`
	TokenExpiresAt        string        `json:"token_expires_at"`
	ProxyID               *int64        `json:"proxy_id,omitempty"`
	CheckedAt             string        `json:"checked_at"`
	StatusSource          string        `json:"status_source"`
	Usage                 *AccountUsage `json:"usage,omitempty"`
}

type platformAccountData = accountdirectory.Account

// ReadPlatformAccounts adds the recovery view and saved-login matching to the host directory.
func ReadPlatformAccounts(ctx context.Context, c config.Config) ([]PlatformAccount, time.Time, error) {
	accounts, checkedAt, err := accountdirectory.Read(ctx, c.AdminBaseURL, c.AdminAPIKey, time.Duration(c.TimeoutSeconds)*time.Second)
	if err != nil {
		return nil, time.Time{}, err
	}
	library := make(map[string]int, len(c.LoginAccounts))
	for _, account := range c.LoginAccounts {
		library[normalizedPlatformEmail(account.Email)]++
	}
	rows := make([]PlatformAccount, 0, len(accounts))
	platformEmails := make(map[string]int, len(accounts))
	for _, account := range accounts {
		row := viewPlatformAccount(account, library, checkedAt)
		rows = append(rows, row)
		if row.Email != "" {
			platformEmails[row.Email]++
		}
	}
	for i := range rows {
		row := &rows[i]
		if platformEmails[row.Email] > 1 {
			row.LoginAvailable = false
			row.LoginIssue = "identity_ambiguous"
		}
	}
	return rows, checkedAt, nil
}

var (
	directoryAuthFailure = regexp.MustCompile(`(?i)(?:^(?:http\s+)?401(?:[\s:.,(]|$)|\b(?:http|status(?:[ _]code)?|oauth)\s*[:=]?\s*401\b|\b(?:unauthorized|unauthenticated|invalid_grant|token_expired|token_revoked|invalid_token|authentication failed|access_token expired)\b)`)
)

func viewPlatformAccount(a platformAccountData, library map[string]int, checkedAt time.Time) PlatformAccount {
	facts := a.DisplayFacts(checkedAt)
	row := PlatformAccount{
		ID:                    a.ID,
		Name:                  short(a.Name, 100),
		Status:                short(a.Status, 32),
		AuthStatus:            platformAuthStatus(a, checkedAt),
		PlanType:              facts.PlanType,
		SubscriptionExpiresAt: facts.SubscriptionExpiresAt,
		TokenExpiresAt:        accountdirectory.SavedDate(a.Credentials.TokenExpiry),
		ProxyID:               a.ProxyID,
		CheckedAt:             checkedAt.Format(time.RFC3339),
		StatusSource:          "host_saved_credentials",
		Usage:                 facts.Usage,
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
