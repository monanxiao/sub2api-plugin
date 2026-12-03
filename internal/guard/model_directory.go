package guard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const (
	modelConfirmationLifetime = 3 * time.Minute
	modelConfirmationTimeout  = 15 * time.Second
	modelPendingReason        = "等待确认当前检测模型"
	modelUnavailableReason    = "无法确认账号支持当前检测模型"
)

type modelConfirmation struct {
	signature [32]byte
	identity  [32]byte
	model     string
	started   time.Time
	until     time.Time
	ready     bool
}

// Only the digest is kept. Host account metadata can contain credentials.
func accountDirectorySignature(a *pluginv1.AccountInfo) [32]byte {
	if a == nil {
		return [32]byte{}
	}
	fields, _ := json.Marshal([]any{a.Id, a.Platform, a.AccountType, a.IsShadow, a.Status, a.Schedulable, a.MetadataJson})
	return sha256.Sum256(fields)
}

// The digest binds foreground confirmation to the exact proxy, token and headers.
func outboundIdentitySignature(identity *pluginv1.ResolveOutboundIdentityResponse) [32]byte {
	fields, _ := json.Marshal([]any{identity.AccountId, identity.Platform, identity.AccountType, identity.ProxyUrl, identity.Token, identity.Headers})
	return sha256.Sum256(fields)
}

func (p *Plugin) modelReadinessLocked(id int64, signature [32]byte, model string, now time.Time) (bool, string) {
	confirmation, exists := p.modelConfirmations[id]
	if !exists || confirmation.signature != signature || confirmation.model != model || now.After(confirmation.until) {
		return false, modelPendingReason
	}
	if !confirmation.ready {
		return false, modelUnavailableReason
	}
	return true, ""
}

func (p *Plugin) resetModelDirectoryLocked() {
	p.modelDirectoryRevision++
	p.modelConfirmations = nil
	p.directoryRefresh = time.Time{}
	if p.directoryCancel != nil {
		p.directoryCancel()
	}
	p.directoryRunning, p.directoryCancel = false, nil
	if p.directoryRefreshStatus == "running" {
		p.directoryRefreshStatus = "failed"
		p.clearDirectoryLocked()
		p.directoryError = "账号目录刷新已取消，请重试"
	}
}

func (p *Plugin) recordModelConfirmation(id int64, signature, identity [32]byte, model string, revision uint64, started time.Time, ready bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.modelDirectoryRevision != revision || p.config.Model != model || p.directorySignatures[id] != signature {
		return
	}
	if previous, exists := p.modelConfirmations[id]; exists && previous.signature == signature && started.Before(previous.started) {
		return
	}
	if p.modelConfirmations == nil {
		p.modelConfirmations = make(map[int64]modelConfirmation)
	}
	p.modelConfirmations[id] = modelConfirmation{signature: signature, identity: identity, model: model, started: started, until: time.Now().Add(modelConfirmationLifetime), ready: ready}
}

func resolveCheckIdentity(ctx context.Context, host pluginv1.HostServiceClient, id int64) (*pluginv1.ResolveOutboundIdentityResponse, error) {
	identity, err := host.ResolveOutboundIdentity(ctx, &pluginv1.ResolveOutboundIdentityRequest{AccountId: id})
	if err != nil || identity == nil || !identity.Found || strings.TrimSpace(identity.Token) == "" || identity.AccountId != id || identity.Platform != "openai" || identity.AccountType != "oauth" {
		return nil, errors.New("账号出站身份不可用（不支持的身份或账号状态已变化）")
	}
	return identity, nil
}

// A delayed response cannot replace a more recent account-directory snapshot.
func (p *Plugin) applyDirectoryLocked(sequence uint64, list *directorySnapshot, err error) {
	if sequence < p.directoryApplied {
		return
	}
	p.directoryApplied = sequence
	if err != nil || list == nil {
		p.clearDirectoryLocked()
		return
	}
	p.cacheDirectoryLocked(list, time.Now())
}

func (p *Plugin) refreshDirectory() {
	p.mu.Lock()
	select {
	case <-p.stop:
		p.mu.Unlock()
		return
	default:
	}
	if p.directoryRunning || p.host == nil || !p.loaded {
		p.mu.Unlock()
		return
	}
	read := p.beginDirectoryReadLocked(false)
	p.mu.Unlock()
	read()
}

// The caller reserves ownership under the mutex before starting network work.
func (p *Plugin) beginDirectoryReadLocked(explicit bool) func() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	p.directoryRunning, p.directoryCancel = true, cancel
	p.directorySequence++
	readAccounts, cfg, revision := p.readAccounts, p.config, p.modelDirectoryRevision
	sequence := p.directorySequence
	if explicit {
		p.directoryApplied = sequence
	}
	return func() {
		defer cancel()
		p.readDirectory(ctx, readAccounts, cfg, sequence, revision, explicit)
	}
}

func (p *Plugin) readDirectory(ctx context.Context, readAccounts func(context.Context, config.Config) (*directorySnapshot, error), cfg config.Config, sequence, revision uint64, explicit bool) {
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.modelDirectoryRevision != revision {
			return
		}
		p.directoryRunning, p.directoryCancel = false, nil
		p.directoryRefresh = time.Now()
		if explicit {
			if ctx.Err() != nil {
				p.clearDirectoryLocked()
				p.directoryError = "账号目录刷新超时，请重试"
			}
			if p.directoryError != "" || p.directoryTotal == nil {
				p.directoryRefreshStatus = "failed"
			} else {
				p.directoryRefreshStatus = "done"
			}
		}
	}()

	list, err := readAccounts(ctx, cfg)
	p.mu.Lock()
	if p.modelDirectoryRevision != revision || sequence < p.directoryApplied {
		p.mu.Unlock()
		return
	}
	if ctx.Err() != nil {
		list, err = nil, ctx.Err()
	}
	p.applyDirectoryLocked(sequence, list, err)
	p.mu.Unlock()
}
