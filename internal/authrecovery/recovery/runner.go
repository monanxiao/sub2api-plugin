package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"iqguard/internal/authrecovery/config"
)

type Record struct {
	Time        string `json:"time"`
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Result      string `json:"result"`
	Message     string `json:"message"`
	Attempt     int    `json:"attempt"`
}
type Attempt struct {
	Fingerprint   string    `json:"fingerprint"`
	Count         int       `json:"count"`
	Next          time.Time `json:"next"`
	Phase         string    `json:"phase"`
	JobID         string    `json:"job_id,omitempty"`
	LoginRevision string    `json:"login_revision,omitempty"`
}
type State struct {
	LastRun        string            `json:"last_run"`
	Checked        int               `json:"checked"`
	Candidates     int               `json:"candidates"`
	History        []Record          `json:"history"`
	Attempts       map[int64]Attempt `json:"attempts"`
	Scope          string            `json:"scope"`
	Mode           string            `json:"mode"`
	Accounts       []AccountProfile  `json:"accounts,omitempty"`
	AccountScope   string            `json:"account_scope,omitempty"`
	LoginGapDigest string            `json:"login_gap_digest,omitempty"`
}
type AccountProfile struct {
	ID                    int64         `json:"id"`
	Email                 string        `json:"email"`
	PlanType              string        `json:"plan_type"`
	SubscriptionExpiresAt string        `json:"subscription_expires_at"`
	TokenExpiresAt        string        `json:"token_expires_at"`
	AccountStatus         string        `json:"account_status"`
	StatusSource          string        `json:"status_source"`
	CheckedAt             string        `json:"checked_at"`
	ProfileError          string        `json:"profile_error"`
	Usage                 *AccountUsage `json:"usage,omitempty"`
}
type Store interface {
	Load(context.Context) (State, error)
	Save(context.Context, State) error
}
type Runner struct {
	State State
	Store Store
	Now   func() time.Time
}

func NewRunner(store Store) *Runner {
	return &Runner{State: State{History: []Record{}, Attempts: map[int64]Attempt{}}, Store: store, Now: time.Now}
}

// ConnectionFingerprint identifies the configured host connection without persisting its API key.
func ConnectionFingerprint(c config.Config) string {
	encoded, _ := json.Marshal([2]string{c.AdminBaseURL, c.AdminAPIKey})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func (r *Runner) Load(ctx context.Context) error {
	s, err := r.Store.Load(ctx)
	if err != nil {
		return err
	}
	if s.Attempts == nil {
		s.Attempts = map[int64]Attempt{}
	}
	if s.History == nil {
		s.History = []Record{}
	}
	for id, a := range s.Attempts {
		if a.JobID != "" && (a.Phase == "logging_in" || a.Phase == "applying") {
			a.Phase = "pending"
			s.Attempts[id] = a
			s.History = append(s.History, Record{Time: r.Now().Format(time.RFC3339), AccountID: id, Attempt: a.Count, Result: "pending", Message: "插件在授权操作期间中断，提交结果待核验；未自动重放"})
		}
	}
	r.State = s
	return nil
}
func (r *Runner) save(ctx context.Context) error {
	if len(r.State.History) > 200 {
		r.State.History = r.State.History[len(r.State.History)-200:]
	}
	if len(r.State.Attempts) > 2000 {
		return errors.New("恢复状态超过 2000 个账号，暂停执行")
	}
	if err := r.Store.Save(ctx, r.State); err != nil {
		return errors.New("恢复状态保存失败，暂停后续操作")
	}
	return nil
}
func short(s string, n int) string {
	x := []rune(s)
	if len(x) > n {
		return string(x[:n])
	}
	return s
}
func (r *Runner) record(a Account, attempt Attempt, result, message string) {
	r.State.History = append(r.State.History, Record{Time: r.Now().Format(time.RFC3339), AccountID: a.ID, AccountName: short(a.Name, 100), Attempt: attempt.Count, Result: result, Message: message})
}
func authFailure(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "401") || strings.Contains(s, "unauthorized") || strings.Contains(s, "authentication failed") || strings.Contains(s, "access_token expired") || strings.Contains(s, "invalid_grant") || strings.Contains(s, "refresh_token") || strings.Contains(s, "token_expired")
}
func eligible(a Account, now time.Time) bool {
	if a.ID <= 0 || a.Platform != "openai" || a.Type != "oauth" || a.IsShadow || a.ParentID != nil || !a.Schedulable || (a.Status != "active" && a.Status != "error") {
		return false
	}
	if a.ExpiresAt != nil && *a.ExpiresAt <= now.Unix() {
		return false
	}
	if a.RateUntil != nil && a.RateUntil.After(now) || a.OverloadUntil != nil && a.OverloadUntil.After(now) {
		return false
	}
	return a.Status == "error" && authFailure(a.ErrorMessage) || a.TempReason != "" && authFailure(a.TempReason)
}
func fingerprint(a Account) string {
	b, _ := json.Marshal([]any{a.Status, a.ErrorMessage, a.TempReason, string(a.Credentials.ExpiresAt), a.CredentialsStatus["has_refresh_token"], a.LoginRevision, a.ProxyID})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (a Account) loginUnavailable() bool {
	// Older external workers omit this field and may still accept login jobs.
	return a.LoginAvailable != nil && !*a.LoginAvailable
}

func loginGapReason(issue string) (result, message string) {
	switch issue {
	case "email_missing":
		return issue, "宿主账号缺少邮箱，补充邮箱后才能匹配账号库"
	case "identity_ambiguous":
		return issue, "宿主账号的邮箱归属不唯一，请核对宿主账号身份"
	case "credentials_ambiguous":
		return issue, "账号库内该邮箱匹配到多条登录资料，请核对归属并处理重复资料"
	default:
		return "credentials_missing", "账号库缺少该账号的登录资料，补齐后可自动恢复"
	}
}

func (r *Runner) recordLoginGaps(gaps []Account) {
	if len(gaps) == 0 {
		r.State.LoginGapDigest = ""
		return
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i].ID < gaps[j].ID })
	hash := sha256.New()
	for _, account := range gaps {
		result, _ := loginGapReason(account.LoginIssue)
		fmt.Fprintf(hash, "%d:%s\n", account.ID, result)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if digest == r.State.LoginGapDigest {
		return
	}
	r.State.LoginGapDigest = digest
	for _, account := range gaps {
		result, message := loginGapReason(account.LoginIssue)
		r.record(account, Attempt{}, result, message)
	}
}

func (r *Runner) Run(ctx context.Context, c config.Config) error {
	a := NewLoginDirectory(c.LoginWorkerURL, c.LoginWorkerToken, c.AdminBaseURL, time.Duration(c.TimeoutSeconds)*time.Second)
	defer a.Close()
	accountScope := ConnectionFingerprint(c)
	if r.State.AccountScope != accountScope {
		r.State.Accounts = nil
		r.State.AccountScope = accountScope
	}
	defer func() {
		if ctx.Err() != nil {
			return
		}
		check, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var profiles []AccountProfile
		if a.get(check, "/v1/profiles", &profiles) == nil && len(profiles) <= 500 && check.Err() == nil {
			r.State.Accounts = profiles
			_ = r.save(check)
		}
	}()
	if r.State.Scope != c.AdminBaseURL || r.State.Mode != config.RecoveryModeOAuthLogin {
		r.State.Attempts = map[int64]Attempt{}
		r.State.LoginGapDigest = ""
		r.State.Scope = c.AdminBaseURL
		r.State.Mode = config.RecoveryModeOAuthLogin
	}
	accounts, err := a.List(ctx)
	if err != nil {
		return err
	}
	r.State.LastRun = r.Now().Format(time.RFC3339)
	r.State.Checked = len(accounts)
	r.State.Candidates = 0
	live := map[int64]bool{}
	var loginGaps []Account
	for _, x := range accounts {
		live[x.ID] = true
		if eligible(x, r.Now()) {
			r.State.Candidates++
			if x.loginUnavailable() {
				loginGaps = append(loginGaps, x)
			}
		} else {
			if prev, ok := r.State.Attempts[x.ID]; ok && prev.JobID != "" && x.Status == "active" && x.Schedulable && x.ErrorMessage == "" && x.TempReason == "" {
				r.record(x, prev, "recovered", "已重新读取并确认账号恢复为 active 状态")
			}
			delete(r.State.Attempts, x.ID)
		}
	}
	for id := range r.State.Attempts {
		if !live[id] {
			delete(r.State.Attempts, id)
		}
	}
	r.recordLoginGaps(loginGaps)
	if err = r.save(ctx); err != nil {
		return err
	}
	for _, snapshot := range accounts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !eligible(snapshot, r.Now()) {
			continue
		}
		previous := r.State.Attempts[snapshot.ID]
		fp := fingerprint(snapshot)
		loginUnavailable := snapshot.loginUnavailable()
		if !loginUnavailable && previous.LoginRevision != "" && previous.LoginRevision != snapshot.LoginRevision {
			previous = Attempt{Fingerprint: fp}
		}
		if previous.JobID != "" && (previous.Phase == "pending" || previous.Phase == "logging_in" || previous.Phase == "applying") {
			if err = r.reconcileLogin(ctx, c, a, snapshot, previous); err != nil {
				return err
			}
			continue
		}
		if loginUnavailable {
			continue
		}
		if previous.Fingerprint != fp {
			previous = Attempt{Fingerprint: fp}
		}
		if previous.Phase == "manual" || previous.Phase == "pending" || previous.Phase == "logging_in" || previous.Phase == "applying" || previous.Count >= c.MaxAttempts || r.Now().Before(previous.Next) {
			continue
		}
		// Re-read at the mutation boundary to honor deletion, re-authorization and manual pauses.
		x, getErr := a.Get(ctx, snapshot.ID)
		if getErr != nil {
			return fmt.Errorf("读取恢复前状态失败：%w", getErr)
		}
		if !eligible(x, r.Now()) {
			delete(r.State.Attempts, x.ID)
			continue
		}
		if x.loginUnavailable() || fingerprint(x) != fp {
			continue
		}
		if err = r.login(ctx, c, a, x, previous); err != nil {
			return err
		}
	}
	return r.save(ctx)
}
