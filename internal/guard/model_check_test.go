package guard

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestModelCheckSkipsUnavailableAccountsWithoutChangingControlState(t *testing.T) {
	for _, detail := range []string{"账号模型列表未包含检测模型", "读取账号模型列表超时"} {
		t.Run(detail, func(t *testing.T) {
			account := guardTestAccount(42)
			account.Schedulable = false
			account.MetadataJson = []byte(`{"Schedulable":false}`)
			h := &guardTestHost{accounts: []*pluginv1.AccountInfo{account, guardTestAccount(43)}}
			admin, url := newGuardTestAdmin(t, account.Id, nil)
			c := guardTestConfig()
			c.AdminBaseURL = url
			c.RequestErrorPolicy = "fail_round"
			p := guardTestPlugin(newGuardTestHostClient(t, h), c)
			p.state.Digest = fingerprint(c)
			p.state.Failures[42] = 2
			prior := Quarantine{AccountID: 42, Pending: true, Hidden: true, Reason: "pending restore"}
			p.state.Quarantined = []Quarantine{prior}
			checked := []int64{}
			p.modelCheck = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, _ config.Config) (string, error) {
				checked = append(checked, identity.AccountId)
				if identity.AccountId == 42 {
					return "", errors.New(detail)
				}
				return "gpt-6.2-sol", nil
			}
			probed := []int64{}
			p.probe = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config, q config.Question) (string, error) {
				probed = append(probed, identity.AccountId)
				if cfg.Model != "gpt-6.2-sol" {
					t.Errorf("probe did not use catalog model: %q", cfg.Model)
				}
				return q.Answer, nil
			}
			runGuardWindow(t, p, c, "model-check-skip")
			saved := h.persisted(t)
			if !reflect.DeepEqual(checked, []int64{42, 43}) || !reflect.DeepEqual(probed, []int64{43}) {
				t.Fatalf("unexpected model check/probe sequence: checked=%v probed=%v", checked, probed)
			}
			if saved.Failures[42] != 2 || !reflect.DeepEqual(saved.Quarantined, []Quarantine{prior}) || len(admin.observedRequests()) != 0 {
				t.Fatalf("model unavailability changed scheduling controls: %+v", saved)
			}
			if len(saved.History) != 2 || !saved.History[0].Skipped || saved.History[0].RoundResult != "skipped" || !strings.Contains(saved.History[0].Action, detail) || saved.History[1].RoundResult != "pass" {
				t.Fatalf("model check was not reported as skipped: %+v", saved.History)
			}
		})
	}
}

func TestModelCheckRunsOncePerAccountBeforeAllQuestions(t *testing.T) {
	h := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	c := guardTestConfig()
	c.DisableOnFailure = false
	c.Model = "gpt6.2sol"
	c.Questions = append(c.Questions, config.Question{Name: "second", Prompt: "test", Answer: "ok", Match: "exact"})
	p := guardTestPlugin(newGuardTestHostClient(t, h), c)
	checks, probes := 0, 0
	p.modelCheck = func(context.Context, *pluginv1.ResolveOutboundIdentityResponse, config.Config) (string, error) {
		checks++
		return "gpt-6.2-sol", nil
	}
	p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config, q config.Question) (string, error) {
		probes++
		if checks != 1 || cfg.Model != "gpt-6.2-sol" {
			t.Fatalf("probe ran before canonical model was checked: checks=%d model=%q", checks, cfg.Model)
		}
		return q.Answer, nil
	}
	runGuardWindow(t, p, c, "canonical-model")
	if checks != 1 || probes != 2 || p.config.Model != "gpt6.2sol" {
		t.Fatalf("model checks or saved configuration changed: checks=%d probes=%d config=%q", checks, probes, p.config.Model)
	}
}

func TestNewPluginChecksAccountModels(t *testing.T) {
	p := New()
	defer p.Close()
	if p.modelCheck == nil {
		t.Fatal("production plugin omitted account model checks")
	}
}
