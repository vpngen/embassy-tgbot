package main

import (
	"testing"
	"time"
)

func TestProOutcomeStage(t *testing.T) {
	cases := map[string]string{
		proStatusTrial:            flowStageProTrialStarted,
		proStatusPaid:             flowStageProPaidStarted,
		proStatusAlreadyActive:    flowStageProAlreadyActive,
		proStatusTrialUsed:        flowStageProTrialUsed,
		proStatusOtherTrialActive: flowStageProTrialOtherActive,
		proStatusDeleted:          flowStageProBrigadeDeleted,
		proStatusClosed:           flowStageProClosed,
		proStatusNotFound:         "", // handled by the words step, never rendered as an outcome
		"":                        "",
		"something_new":           "",
	}

	for status, want := range cases {
		if got := proOutcomeStage(status); got != want {
			t.Errorf("proOutcomeStage(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestProTrialAnswerUntilAndDays(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	a := &proTrialAnswer{Until: "2026-12-22T10:00:00Z"}
	if got := a.UntilTime(); !got.Equal(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("UntilTime() = %s", got)
	}
	if got := a.DaysLeft(now); got != 14 {
		t.Errorf("DaysLeft() computed = %d, want 14", got)
	}

	// A partial day still counts as a day left.
	b := &proTrialAnswer{Until: "2026-12-22T09:00:00Z"}
	if got := b.DaysLeft(now); got != 14 {
		t.Errorf("DaysLeft() partial day = %d, want 14", got)
	}

	// Days from the ministry wins over the computed value.
	c := &proTrialAnswer{Until: "2026-12-22T10:00:00Z", Days: 30}
	if got := c.DaysLeft(now); got != 30 {
		t.Errorf("DaysLeft() explicit = %d, want 30", got)
	}

	// Missing or malformed until: zero time, zero days, empty date.
	for _, until := range []string{"", "yesterday"} {
		d := &proTrialAnswer{Until: until}
		if !d.UntilTime().IsZero() || d.DaysLeft(now) != 0 || formatProUntil(d.UntilTime(), langRU) != "" {
			t.Errorf("until %q: want zero time, 0 days, empty date", until)
		}
	}
}

func TestFormatProUntil(t *testing.T) {
	until := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	if got := formatProUntil(until, langRU); got != "22.12.2026" {
		t.Errorf("ru = %q", got)
	}
	if got := formatProUntil(until, langEN); got != "December 22, 2026" {
		t.Errorf("en = %q", got)
	}
}

func TestProVarsApplied(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	a := &proTrialAnswer{Code: 200, Status: proStatusTrial, Until: "2026-12-22T10:00:00Z", BrigadeID: "abc"}

	vars := proVars(a, langRU, now)
	text := applyProVars("до {{until}}, {{days}} дней, ref {{brigade_ref}}", vars)
	if text != "до 22.12.2026, 14 дней, ref abc" {
		t.Errorf("applied = %q", text)
	}
}

func TestNormalizeWords(t *testing.T) {
	got := normalizeWords("  \"один, два\"  три\nчетыре,пять шесть ")
	if got != "один два три четыре пять шесть" {
		t.Errorf("normalizeWords = %q", got)
	}
}

func TestFakeProTrial(t *testing.T) {
	dept := MinistryOpts{fake: true}

	cases := map[string]string{
		"Весёлый Эйнштейн": proStatusTrial,
		"VIP Эйнштейн":     proStatusPaid,
		"Used Эйнштейн":    proStatusTrialUsed,
		"Active Эйнштейн":  proStatusAlreadyActive,
		"Other Эйнштейн":   proStatusOtherTrialActive,
		"Deleted Эйнштейн": proStatusDeleted,
		"Closed Эйнштейн":  proStatusClosed,
		"Nope Эйнштейн":    proStatusNotFound,
	}

	for name, want := range cases {
		answ, err := RequestProTrial(dept, 42, langRU, name, "a b c d e f")
		if err != nil {
			t.Fatalf("%q: %s", name, err)
		}
		if answ.Status != want {
			t.Errorf("%q: status %q, want %q", name, answ.Status, want)
		}
		if (answ.Code == 200) != (want == proStatusTrial || want == proStatusPaid) {
			t.Errorf("%q: code %d does not match status %q", name, answ.Code, answ.Status)
		}
		if stage := proOutcomeStage(answ.Status); stage == "" && want != proStatusNotFound {
			t.Errorf("%q: status %q has no outcome stage", name, answ.Status)
		}
	}
}

func TestFlowTargetToCallbackPro(t *testing.T) {
	for _, target := range []string{"pro_start", "pro_name", "pro_words"} {
		cb, ok := flowTargetToCallback("goto", target)
		if !ok || cb != target {
			t.Errorf("goto %s -> %q, %v", target, cb, ok)
		}
	}

	// The buttons the PRO flow drafts use besides their own stages.
	if cb, _ := flowTargetToCallback("goto", "restore_start"); cb != "restore" {
		t.Errorf("goto restore_start -> %q", cb)
	}
	if cb, _ := flowTargetToCallback("goto", "welcome"); cb != "reset" {
		t.Errorf("goto welcome -> %q", cb)
	}
}

func TestProStepsRegistered(t *testing.T) {
	for stage, id := range map[int]string{stageProStart: "pro_start", stageProName: "pro_name", stageProWords: "pro_words", stageProDone: "pro_done"} {
		if LegacyStageToStepID[stage] != id || StepIDToLegacyStage[id] != stage {
			t.Errorf("stage %d <-> %q mapping broken", stage, id)
		}
		if GetStep(id) == nil {
			t.Errorf("step %q not registered", id)
		}
	}

	// No collision with the other 100+ stages.
	seen := map[int]string{}
	for id, stage := range StepIDToLegacyStage {
		if other, dup := seen[stage]; dup {
			t.Errorf("stage %d used by %q and %q", stage, other, id)
		}
		seen[stage] = id
	}
}

func TestProAllowedGate(t *testing.T) {
	ctx := &StepContext{ChatID: 42}

	if !proAllowed(ctx) {
		t.Fatal("nil PRO_CHAT_IDS must allow everyone")
	}

	ctx.Opts.proChatIDs = map[int64]bool{7: true}
	if proAllowed(ctx) {
		t.Fatal("chat 42 is not listed, must be denied")
	}

	ctx.Opts.proChatIDs[42] = true
	if !proAllowed(ctx) {
		t.Fatal("listed chat must be allowed")
	}
}

func TestParseChatIDs(t *testing.T) {
	if parseChatIDs("") != nil || parseChatIDs("  ") != nil {
		t.Fatal("empty list must be nil (no restriction)")
	}

	ids := parseChatIDs(" 7, 42 ,bad, ")
	if len(ids) != 2 || !ids[7] || !ids[42] {
		t.Fatalf("parsed %v, want {7, 42}", ids)
	}
}

// PRO_TRIAL_FAKE stubs protrial alone: no SSH config is needed and the
// outcome follows the name keyword, exactly like SSHKEY_PATH=FAKE.
func TestRequestProTrialProFakeOnly(t *testing.T) {
	dept := MinistryOpts{proFake: true} // fake=false, sshConfig=nil: a real call would fail

	answ, err := RequestProTrial(dept, 1, langRU, "Vip Эйнштейн", "a b c d e f")
	if err != nil {
		t.Fatalf("proFake: %s", err)
	}
	if answ.Status != proStatusPaid {
		t.Fatalf("status = %q, want %q", answ.Status, proStatusPaid)
	}

	answ, err = RequestProTrial(dept, 1, langRU, "Иван Петров", "a b c d e f")
	if err != nil || answ.Status != proStatusTrial || answ.Days != 14 {
		t.Fatalf("regular name: %+v, %v", answ, err)
	}
}
