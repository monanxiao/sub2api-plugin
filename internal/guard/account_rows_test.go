package guard

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestAccountRowsUseCompletedChecksAndCurrentEligibility(t *testing.T) {
	now := time.Date(2026, time.December, 2, 8, 0, 0, 0, time.UTC)
	makeRecord := func(id int64, round, result string, minute int) Record {
		return Record{AccountID: id, RoundID: round, RoundResult: result, Time: now.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)}
	}
	passed := makeRecord(1, "completed-pass", "pass", 1)
	passed.Passed = true
	partial := makeRecord(1, "interrupted", "", 30)
	partial.Passed = true
	wrong := makeRecord(2, "completed-mixed-fail", "fail", 3)
	wrong.Answer = "wrong answer"
	mixedErr := makeRecord(2, "completed-mixed-fail", "fail", 4)
	mixedErr.Error = "fixture request failure"
	requestErr := makeRecord(3, "completed-fail-round-policy", "fail", 5)
	requestErr.Error = "fixture request failure"
	modelSkip := makeRecord(4, "model-skip", "skipped", 6)
	modelSkip.Skipped = true
	partialOnly := makeRecord(5, "interrupted", "", 7)
	partialOnly.Passed = true
	limitedPass := makeRecord(6, "completed-earlier", "pass", 8)
	limitedPass.Passed = true
	recovered := makeRecord(7, "recovery-pass", "pass", 10)
	recovered.Passed = true
	errorRound := makeRecord(8, "completed-error", "error", 12)
	errorRound.Error = "fixture request failure"
	unconfirmedPass := makeRecord(9, "pass-before-model-change", "pass", 13)
	unconfirmedPass.Passed = true

	accounts := make([]*pluginv1.AccountInfo, 9)
	for i := range accounts {
		accounts[i] = guardTestAccount(int64(i + 1))
	}
	accounts[1].Schedulable = false
	accounts[1].MetadataJson = []byte(`{"Schedulable":false}`)
	// Set the fixture relative to wall time because refreshDirectory supplies its own clock.
	accounts[5].MetadataJson = []byte(fmt.Sprintf(`{"RateLimitResetAt":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)))
	host := &guardTestHost{accounts: accounts}
	c := guardTestConfig()
	p := guardTestPlugin(newGuardTestHostClient(t, host), c)
	p.modelConfirmations = nil
	p.modelCheck = func(_ context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, cfg config.Config) (string, error) {
		if identity.AccountId == 9 {
			return "", nil
		}
		return cfg.Model, nil
	}
	p.runtimeID = clearTestRuntime
	p.state.History = []Record{
		passed, wrong, mixedErr,
		makeRecord(3, "older-fail", "fail", 4), requestErr,
		makeRecord(4, "model-skip", "skipped", 5), modelSkip,
		partialOnly, limitedPass, makeRecord(7, "pre-recovery", "fail", 9), recovered,
		makeRecord(8, "completed-error", "error", 11), errorRound, unconfirmedPass, partial,
	}
	p.refreshDirectory()
	want := []struct {
		state, label, checkState, checkLabel, result, at string
	}{
		{accountNormal, "正常", accountNormal, "正常", "pass", passed.Time},
		{accountNormal, "正常", accountDegraded, "降智", "fail", mixedErr.Time},
		{accountNormal, "正常", accountCheckError, "检测异常", "error", requestErr.Time},
		{accountNormal, "正常", accountCheckSkipped, "已跳过", "skipped", modelSkip.Time},
		{accountNormal, "正常", accountUnchecked, "未检测", "", ""},
		{accountRateLimited, "限流", accountNormal, "正常", "pass", limitedPass.Time},
		{accountNormal, "正常", accountNormal, "正常", "pass", recovered.Time},
		{accountNormal, "正常", accountCheckError, "检测异常", "error", errorRound.Time},
		{accountModelUnavailable, "模型未确认", accountNormal, "正常", "pass", unconfirmedPass.Time},
	}
	got := readDirectoryTestStatus(t, p)
	assertDirectoryTestCounts(t, got, len(want), len(want)-2, 2)
	for i, row := range got.Rows {
		check := want[i]
		if row.ID != int64(i+1) || row.State != check.state || row.StateLabel != check.label ||
			row.CheckState != check.checkState || row.CheckStateLabel != check.checkLabel ||
			row.LastResult != check.result || row.LastCheckedAt != check.at {
			t.Errorf("unexpected result for row %+v, want %+v", row, check)
		}
		if row.CanCheck != (check.state == accountNormal) {
			t.Errorf("unexpected eligibility for row %+v", row)
		}
		switch check.state {
		case accountRateLimited:
			if !strings.Contains(row.SkipReason, "限流") {
				t.Errorf("missing reason for limited row: %+v", row)
			}
		case accountModelUnavailable:
			if row.SkipReason != modelUnavailableReason {
				t.Errorf("missing reason for unconfirmed model: %+v", row)
			}
		case accountNormal:
			if row.SkipReason != "" {
				t.Errorf("unexpected reason for eligible row: %+v", row)
			}
		}
	}
	if got.Rows[1].Schedulable {
		t.Fatalf("degraded recovery row should retain its stopped scheduling switch: %+v", got.Rows[1])
	}

	cleared, err := p.ApplyConfig(context.Background(), clearTestRequest(t, c, "fixture-rows-clear", p.runtimeID, "history"))
	if err != nil || !cleared.GetApplied() {
		t.Fatalf("clear detection history: %v, %v", cleared, err)
	}
	got = readDirectoryTestStatus(t, p)
	assertDirectoryTestCounts(t, got, len(want), len(want)-2, 2)
	for i, row := range got.Rows {
		if row.State != want[i].state || row.StateLabel != want[i].label {
			t.Errorf("clearing history changed the current account state: %+v", row)
		}
		if row.CheckState != accountUnchecked || row.CheckStateLabel != "未检测" || row.LastResult != "" || row.LastCheckedAt != "" {
			t.Errorf("row retained detection results after clearing history: %+v", row)
		}
	}
}
