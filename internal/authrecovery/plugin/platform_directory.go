package plugin

import (
	"context"
	"time"

	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/recovery"
)

type platformDirectory struct {
	rows       []recovery.PlatformAccount
	total      *int
	loading    bool
	lastError  string
	lastRead   time.Time
	next       time.Time
	generation uint64
	cancel     context.CancelFunc
}

// Use the plugin's mutex for configuration and snapshot state. Generation
// changes prevent a canceled request from publishing a stale snapshot.
func (d *platformDirectory) invalidate() {
	d.generation++
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
	d.loading = false
	d.rows = nil
	d.total = nil
	d.lastError = ""
	d.lastRead = time.Time{}
	d.next = time.Time{}
}

func directoryConfigChanged(old, current config.Config) bool {
	return old.AdminBaseURL != current.AdminBaseURL || old.AdminAPIKey != current.AdminAPIKey ||
		old.TimeoutSeconds != current.TimeoutSeconds || old.IntervalSeconds != current.IntervalSeconds ||
		!sameDirectoryEmails(old.LoginAccounts, current.LoginAccounts)
}

func sameDirectoryEmails(a, b []config.LoginAccount) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Email != b[i].Email {
			return false
		}
	}
	return true
}

func (p *Plugin) startDirectoryReadLocked(now time.Time) {
	d := &p.directory
	if p.closed || p.cfg.AdminAPIKey == "" || d.loading || now.Before(d.next) {
		return
	}
	// Copy only the settings and emails necessary for this read. Browser login
	// credentials, proxy passwords and TOTP secrets stay outside it.
	c := config.Config{
		AdminBaseURL:    p.cfg.AdminBaseURL,
		AdminAPIKey:     p.cfg.AdminAPIKey,
		TimeoutSeconds:  p.cfg.TimeoutSeconds,
		IntervalSeconds: p.cfg.IntervalSeconds,
		LoginAccounts:   make([]config.LoginAccount, len(p.cfg.LoginAccounts)),
	}
	for i := range c.LoginAccounts {
		c.LoginAccounts[i].Email = p.cfg.LoginAccounts[i].Email
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.loading = true
	generation := d.generation
	go func() {
		defer cancel()
		rows, checkedAt, err := recovery.ReadPlatformAccounts(ctx, c)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.closed || d.generation != generation {
			return
		}
		d.finishRead(rows, checkedAt, err, c.IntervalSeconds)
	}()
}

func (d *platformDirectory) finishRead(rows []recovery.PlatformAccount, checkedAt time.Time, err error, intervalSeconds int) {
	d.cancel = nil
	d.loading = false
	d.next = time.Now().Add(time.Duration(intervalSeconds) * time.Second)
	if err != nil {
		d.rows = nil
		d.total = nil
		d.lastRead = time.Time{}
		d.lastError = err.Error()
		return
	}
	total := len(rows)
	d.rows = rows
	d.total = &total
	d.lastError = ""
	d.lastRead = checkedAt
}

func (d *platformDirectory) appendStatus(status map[string]any) {
	rows := d.rows
	if rows == nil {
		rows = []recovery.PlatformAccount{}
	}
	lastRead := ""
	if !d.lastRead.IsZero() {
		lastRead = d.lastRead.Format(time.RFC3339)
	}
	status["platform_accounts"] = rows
	status["platform_total"] = d.total
	status["platform_loading"] = d.loading
	status["platform_error"] = d.lastError
	status["platform_last_read"] = lastRead
}
