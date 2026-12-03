package guard

import (
	"context"
	"encoding/json"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/accountdirectory"
	"iqguard/internal/config"
)

type directorySnapshot struct {
	Accounts     []*pluginv1.AccountInfo
	DisplayFacts map[int64]accountdirectory.DisplayFacts
}

// Both account pages read the same host administrator directory. Outbound
// credentials remain available only through ResolveOutboundIdentity at detection.
func readAdminAccounts(ctx context.Context, c config.Config) (*directorySnapshot, error) {
	accounts, checkedAt, err := accountdirectory.Read(ctx, c.AdminBaseURL, c.AdminAPIKey, 10*time.Second)
	if err != nil {
		return nil, err
	}
	list := &directorySnapshot{
		Accounts:     make([]*pluginv1.AccountInfo, 0, len(accounts)),
		DisplayFacts: make(map[int64]accountdirectory.DisplayFacts, len(accounts)),
	}
	for _, account := range accounts {
		fields := map[string]any{
			"auto_pause_on_expired":    account.AutoPause,
			"rate_limit_reset_at":      account.RateUntil,
			"overload_until":           account.Overload,
			"temp_unschedulable_until": account.TempUntil,
			"extra":                    map[string]any{"model_rate_limits": account.Extra.ModelRateLimits},
		}
		if account.Schedulable != nil {
			fields["schedulable"] = *account.Schedulable
		}
		if account.ExpiresAt != nil {
			fields["expires_at"] = time.Unix(*account.ExpiresAt, 0).UTC()
		}
		metadata, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		list.DisplayFacts[account.ID] = account.DisplayFacts(checkedAt)
		list.Accounts = append(list.Accounts, &pluginv1.AccountInfo{
			Id: account.ID, Name: account.Name, Platform: account.Platform, AccountType: account.Type,
			Status: account.Status, IsShadow: account.IsShadow,
			Schedulable: account.Schedulable != nil && *account.Schedulable, MetadataJson: metadata,
		})
	}
	return list, nil
}
