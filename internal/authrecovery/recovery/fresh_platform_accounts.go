package recovery

import (
	"context"
	"sync"
	"time"

	"iqguard/internal/authrecovery/config"
)

const platformQuotaWorkers = 4

// ReadFreshPlatformAccounts reads one host directory snapshot and the live
// OpenAI profiles of accounts with unique email identities. Per-account errors
// are represented by unavailable profiles. The whole call has one time budget.
func ReadFreshPlatformAccounts(ctx context.Context, c config.Config) ([]PlatformAccount, []AccountProfile, time.Time, error) {
	workCtx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
	defer cancel()
	rows, checkedAt, err := ReadPlatformAccounts(workCtx, c)
	if err != nil {
		return nil, nil, time.Time{}, err
	}

	emailCounts := make(map[string]int, len(rows))
	for _, row := range rows {
		if row.Email != "" {
			emailCounts[row.Email]++
		}
	}
	eligible := make([]int, 0, len(rows))
	profiles := make([]AccountProfile, 0, len(rows))
	for i, row := range rows {
		if row.ID <= 0 || emailCounts[row.Email] != 1 || row.LoginIssue == "identity_ambiguous" {
			// An unresolved identity cannot be refreshed. Do not present its saved
			// subscription as a current upstream result after an explicit refresh.
			rows[i].PlanType = ""
			rows[i].SubscriptionExpiresAt = ""
			rows[i].StatusSource = "upstream_quota_unavailable"
			continue
		}
		eligible = append(eligible, i)
		profiles = append(profiles, AccountProfile{
			ID: row.ID, Email: row.Email,
			StatusSource: "upstream_quota_unavailable", ProfileError: "quota_unavailable",
		})
	}

	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(platformQuotaWorkers, len(eligible)) {
		workers.Go(func() {
			for i := range jobs {
				if workCtx.Err() != nil {
					return
				}
				profile, err := readPlatformAccountQuota(workCtx, c, rows[eligible[i]], "查询账号配额")
				if err == nil {
					profiles[i] = profile
				}
			}
		})
	}
submit:
	for i := range eligible {
		select {
		case jobs <- i:
		case <-workCtx.Done():
			break submit
		}
	}
	close(jobs)
	workers.Wait()

	if err := ctx.Err(); err != nil {
		return nil, nil, time.Time{}, err
	}
	finishedAt := time.Now().UTC().Format(time.RFC3339Nano)
	for i := range profiles {
		if profiles[i].CheckedAt == "" {
			profiles[i].CheckedAt = finishedAt
		}
	}
	return rows, profiles, checkedAt, nil
}
