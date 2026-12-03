package guard

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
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
	modelSkip.Action = "已跳过模型检测：账号模型列表未包含 gpt-fixture，已跳过检测"
	olderModelSkip := makeRecord(4, "older-skip", "skipped", 4)
	olderModelSkip.Action = "之前的出站身份问题"
	partialOnly := makeRecord(5, "interrupted", "", 7)
	partialOnly.Passed = true
	limitedPass := makeRecord(6, "completed-earlier", "pass", 8)
	limitedPass.Passed = true
	recovered := makeRecord(7, "recovery-pass", "pass", 10)
	recovered.Passed = true
	errorRound := makeRecord(8, "completed-error", "error", 12)
	errorRound.Error = "fixture request failure"

	accounts := make([]*pluginv1.AccountInfo, 8)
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
	p.runtimeID = clearTestRuntime
	p.state.History = []Record{
		passed, wrong, mixedErr,
		makeRecord(3, "older-fail", "fail", 4), requestErr,
		olderModelSkip, makeRecord(4, "model-skip", "skipped", 5), modelSkip,
		partialOnly, limitedPass, makeRecord(7, "pre-recovery", "fail", 9), recovered,
		makeRecord(8, "completed-error", "error", 11), errorRound, partial,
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
	}
	got := readDirectoryTestStatus(t, p)
	assertDirectoryTestCounts(t, got, len(want), len(want)-1, 1)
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
		case accountNormal:
			if row.SkipReason != "" {
				t.Errorf("unexpected reason for eligible row: %+v", row)
			}
		}
	}
	if row := got.Rows[3]; row.CheckReason != "账号模型列表未包含 gpt-fixture" || row.SkipReason != "" {
		t.Fatalf("skipped check should report the latest detection reason: %+v", row)
	}
	if row := got.Rows[5]; row.CheckReason != "" || row.SkipReason == "" {
		t.Fatalf("current scheduling reason must not be reported as a detection reason: %+v", row)
	}
	if got.Rows[1].Schedulable {
		t.Fatalf("degraded recovery row should retain its stopped scheduling switch: %+v", got.Rows[1])
	}

	cleared, err := p.ApplyConfig(context.Background(), clearTestRequest(t, c, "fixture-rows-clear", p.runtimeID, "history"))
	if err != nil || !cleared.GetApplied() {
		t.Fatalf("clear detection history: %v, %v", cleared, err)
	}
	got = readDirectoryTestStatus(t, p)
	assertDirectoryTestCounts(t, got, len(want), len(want)-1, 1)
	for i, row := range got.Rows {
		if row.State != want[i].state || row.StateLabel != want[i].label {
			t.Errorf("clearing history changed the current account state: %+v", row)
		}
		if row.CheckState != accountUnchecked || row.CheckStateLabel != "未检测" || row.LastResult != "" || row.LastCheckedAt != "" || row.CheckReason != "" {
			t.Errorf("row retained detection results after clearing history: %+v", row)
		}
	}
}

func TestSkippedCheckReasonDoesNotBorrowFromOlderRound(t *testing.T) {
	history := []Record{
		{AccountID: 1, RoundID: "old", RoundResult: "skipped", Action: "账号模型列表未包含旧模型"},
		{AccountID: 1, RoundID: "latest", RoundResult: "skipped", Action: "已跳过"},
		{AccountID: 2, RoundID: "latest", RoundResult: "skipped", Error: "账号出站身份不可用"},
		{AccountID: 2, RoundID: "latest", RoundResult: "skipped"},
	}
	checks := latestAccountChecks(history)
	if checks[1].state != accountCheckSkipped || checks[1].reason != "" {
		t.Fatalf("unknown cause should stay unknown despite an older skip: %+v", checks[1])
	}
	if checks[2].state != accountCheckSkipped || checks[2].reason != "账号出站身份不可用" {
		t.Fatalf("expected actual cause from the latest round: %+v", checks[2])
	}
}
