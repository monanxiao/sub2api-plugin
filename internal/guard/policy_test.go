package guard

import (
	"context"
	"errors"
	"reflect"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestEvaluateQuestionPolicies(t *testing.T) {
	passed := Outcome{Passed: true}
	wrong := Outcome{}
	requestError := Outcome{Error: true}
	for _, tc := range []struct {
		name        string
		policy      string
		errorPolicy string
		outcomes    []Outcome
		want        string
	}{
		{"all with correct answers", "all", "record", []Outcome{passed, passed}, "pass"},
		{"all with wrong answer after pass", "all", "record", []Outcome{passed, wrong}, "fail"},
		{"all with wrong answer after exception", "all", "record", []Outcome{requestError, wrong}, "fail"},
		{"all with exception after wrong answer", "all", "record", []Outcome{wrong, requestError}, "fail"},
		{"all with exception and partial pass", "all", "record", []Outcome{passed, requestError}, "error"},
		{"all counts exceptions as wrong only when configured", "all", "fail_round", []Outcome{requestError, passed}, "fail"},
		{"any with pass after wrong answer", "any", "record", []Outcome{wrong, passed}, "pass"},
		{"any with pass after exception", "any", "record", []Outcome{wrong, requestError, passed}, "pass"},
		{"any with exception after pass", "any", "record", []Outcome{passed, requestError, wrong}, "pass"},
		{"any with exception and no pass", "any", "record", []Outcome{wrong, requestError}, "error"},
		{"any with only wrong answers", "any", "record", []Outcome{wrong, wrong}, "fail"},
		{"any can treat exception as wrong", "any", "fail_round", []Outcome{wrong, requestError}, "fail"},
		{"any can still pass with counted exception", "any", "fail_round", []Outcome{requestError, passed}, "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Evaluate(tc.policy, tc.errorPolicy, tc.outcomes); got != tc.want {
				t.Fatalf("evaluate %q, %q, %+v = %q, want %q", tc.policy, tc.errorPolicy, tc.outcomes, got, tc.want)
			}
		})
	}
}

func TestAnyPolicyGradesSecondQuestionAfterFirstRequestError(t *testing.T) {
	host := &guardTestHost{accounts: []*pluginv1.AccountInfo{guardTestAccount(42)}}
	admin, adminURL := newGuardTestAdmin(t, 42, nil)
	c := guardTestConfig()
	c.AdminBaseURL = adminURL
	c.QuestionPolicy = "any"
	c.RequestErrorPolicy = "record"
	c.Questions = []config.Question{
		{Name: "First", Prompt: "Return 1", Answer: "1", Match: "exact"},
		{Name: "Second", Prompt: "Return 2", Answer: "2", Match: "exact"},
	}
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	var asked []string
	p.probe = func(_ context.Context, _ *pluginv1.ResolveOutboundIdentityResponse, _ config.Config, q config.Question) (string, error) {
		asked = append(asked, q.Name)
		if q.Name == "First" {
			return "", errors.New("upstream timed out")
		}
		return q.Answer, nil
	}
	runGuardWindow(t, p, c, "whole-round")
	if !reflect.DeepEqual(asked, []string{"First", "Second"}) {
		t.Fatalf("asked %v, want both questions in order", asked)
	}
	state := host.persisted(t)
	if len(state.History) != 2 || state.History[0].Error == "" || !state.History[1].Passed {
		t.Fatalf("history is missing per-question outcomes: %+v", state.History)
	}
	for _, row := range state.History {
		if row.RoundResult != "pass" {
			t.Errorf("question %q has round result %q, want pass", row.Question, row.RoundResult)
		}
	}
	if got := admin.observedRequests(); len(got) > 0 || len(state.Quarantined) > 0 {
		t.Fatalf("passing round changed scheduling: requests = %v, stop records = %+v", got, state.Quarantined)
	}
}
