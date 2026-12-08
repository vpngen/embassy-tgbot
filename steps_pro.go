package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/vpngen/embassy-tgbot/telegram-bot-api"

	"github.com/vpngen/embassy-tgbot/logs"
)

// Session stages persisted in DB while the user claims PRO for an existing
// brigade (/getpro): identify it by brigadier name + 6 words, then the
// ministry `protrial` verb decides (trial for a regular brigade, a free first
// paid month for a VIP one). 110+ leaves room after the VIP range (100-106).
const (
	stageProStart = 110
	stageProName  = 111
	stageProWords = 112
	stageProDone  = 113
)

// Stage ids of the PRO flow JSON (admin-panel flows/pro.json). Every text and
// button lives there; nothing is hardcoded here.
const (
	flowStageProStart            = "pro_start"
	flowStageProName             = "pro_name"
	flowStageProNameFail         = "pro_name_fail"
	flowStageProWords            = "pro_words"
	flowStageProWordsFail        = "pro_words_fail"
	flowStageProIdentifyLocked   = "pro_identify_locked"
	flowStageProTrialStarted     = "pro_trial_started"
	flowStageProPaidStarted      = "pro_paid_started"
	flowStageProAlreadyActive    = "pro_already_active"
	flowStageProTrialUsed        = "pro_trial_used"
	flowStageProTrialOtherActive = "pro_trial_other_active"
	flowStageProBrigadeDeleted   = "pro_brigade_deleted"
	flowStageProClosed           = "pro_closed"
)

func init() {
	RegisterStep(&Step{
		ID:         "pro_start",
		FlowStage:  flowStageProStart,
		OnEnter:    stepProStartOnEnter,
		OnMessage:  stepProStartOnMessage,
		OnCallback: stepProStartOnCallback,
	})

	RegisterStep(&Step{
		ID:         "pro_name",
		FlowStage:  flowStageProName,
		Input:      InputText,
		OnEnter:    stepProNameOnEnter,
		OnMessage:  stepProNameOnMessage,
		OnCallback: stepProNameOnCallback,
	})

	RegisterStep(&Step{
		ID:         "pro_words",
		FlowStage:  flowStageProWords,
		Input:      InputText,
		OnEnter:    stepProWordsOnEnter,
		OnMessage:  stepProWordsOnMessage,
		OnCallback: stepProWordsOnCallback,
	})

	// Terminal step after the ministry answered: the outcome message is on
	// screen, its buttons lead back to the menu, to restore or to a retry.
	RegisterStep(&Step{
		ID:         "pro_done",
		OnCallback: stepProDoneOnCallback,
	})

	LegacyStageToStepID[stageProStart] = "pro_start"
	StepIDToLegacyStage["pro_start"] = stageProStart

	LegacyStageToStepID[stageProName] = "pro_name"
	StepIDToLegacyStage["pro_name"] = stageProName

	LegacyStageToStepID[stageProWords] = "pro_words"
	StepIDToLegacyStage["pro_words"] = stageProWords

	LegacyStageToStepID[stageProDone] = "pro_done"
	StepIDToLegacyStage["pro_done"] = stageProDone
}

// cmdGetPro handles /getpro and the /start getpro deep link: the entry point
// of the PRO claim flow from any stage, like /restore is for restore.
// proAllowed - PRO_CHAT_IDS gate: with the list set, only listed chats get
// the PRO claim flow; for everyone else /getpro is an unknown command.
func proAllowed(ctx *StepContext) bool {
	return ctx.Opts.proChatIDs == nil || ctx.Opts.proChatIDs[ctx.ChatID]
}

func cmdGetPro(ctx *StepContext, msg *tgbotapi.Message) error {
	if !proAllowed(ctx) {
		logs.Debugf("[d:%s] /getpro from a chat outside PRO_CHAT_IDS, ignored\n", ctx.Ecode)

		return cmdDefault(ctx, msg)
	}

	if ctx.CheckMaintenance(true) {
		return nil
	}

	if ctx.Session.Stage == stageMainTrackCleanup && ctx.Session.State == SessionStatePayloadBan {
		ctx.SendReply(msg.MessageID, ctx.FlowMessage("conversation_finished", MainTrackWarnConversationsFinished))

		return nil
	}

	return ctx.Transition("pro_start", SessionStatePayloadSomething, nil)
}

// --- pro_start ---

func stepProStartOnEnter(ctx *StepContext) error {
	text := ctx.FlowProMessage(flowStageProStart, "")
	kb := ctx.FlowProKeyboard(flowStageProStart, nil)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send pro_start: %w", err)
	}

	return ctx.SaveSession(newMsg, stageProStart, SessionStatePayloadSomething, nil)
}

func stepProStartOnMessage(ctx *StepContext, _ *tgbotapi.Message) error {
	if ctx.CheckMaintenance(true) {
		return nil
	}

	// Text instead of a button: show the start again.
	return ctx.Transition("pro_start", ctx.Session.State, nil)
}

func stepProStartOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "pro_name":
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if checkProIdentifyLockout(ctx) {
			return nil
		}
		if err := ctx.Transition("pro_name", ctx.Session.State, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "reset":
		return stepResetCallback(ctx)

	default:
		logs.Debugf("[!:%s] unknown callback %q in pro_start\n", ctx.Ecode, data)
		return nil
	}
}

// --- pro_name ---

func stepProNameOnEnter(ctx *StepContext) error {
	text := ctx.FlowProMessage(flowStageProName, "")
	kb := ctx.FlowProKeyboard(flowStageProName, nil)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send pro_name: %w", err)
	}

	return ctx.SaveSession(newMsg, stageProName, SessionStatePayloadSomething, nil)
}

func stepProNameOnMessage(ctx *StepContext, msg *tgbotapi.Message) error {
	if ctx.CheckMaintenance(true) {
		return nil
	}

	name, ok := parseRestoreName(msg.Text)
	if !ok {
		text := ctx.FlowProMessage(flowStageProNameFail, "")
		kb := ctx.FlowProKeyboard(flowStageProNameFail, nil)

		newMsg, err := ctx.Send(text, &kb)
		if err != nil {
			return fmt.Errorf("send pro_name_fail: %w", err)
		}

		return ctx.SaveSession(newMsg, stageProName, ctx.Session.State, nil)
	}

	return ctx.Transition("pro_words", ctx.Session.State, []byte(name))
}

func stepProNameOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "pro_start":
		if err := ctx.Transition("pro_start", ctx.Session.State, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "reset":
		return stepResetCallback(ctx)

	default:
		logs.Debugf("[!:%s] unknown callback %q in pro_name\n", ctx.Ecode, data)
		return nil
	}
}

// --- pro_words ---

func stepProWordsOnEnter(ctx *StepContext) error {
	text := ctx.FlowProMessage(flowStageProWords, "")
	kb := ctx.FlowProKeyboard(flowStageProWords, nil)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send pro_words: %w", err)
	}

	return ctx.SaveSession(newMsg, stageProWords, SessionStatePayloadSomething, ctx.Session.Payload)
}

func stepProWordsOnMessage(ctx *StepContext, msg *tgbotapi.Message) error {
	if ctx.CheckMaintenance(true) {
		return nil
	}

	// Re-checked here, not only on the button, so nobody dodges the lockout
	// by staying on this step and resubmitting words against the same name.
	if checkProIdentifyLockout(ctx) {
		return nil
	}

	name := ctx.Session.Payload
	if name == nil {
		return sendProWordsFailed(ctx, nil)
	}

	words := normalizeWords(msg.Text)
	if words == "" || len(strings.Split(words, " ")) < 6 {
		return sendProWordsFailed(ctx, name)
	}

	answ, err := RequestProTrial(ctx.Dept, ctx.ChatID, ctx.Lang, string(name), words)
	if err != nil {
		// Transport or ministry failure, not the user's fault: generic error
		// with the code, the session stays here for a retry.
		return fmt.Errorf("protrial: %w", err)
	}

	if answ.Status == proStatusNotFound {
		recordVIPIdentifyFailure(ctx.Opts.db, ctx.ChatID)

		return sendProWordsFailed(ctx, name)
	}

	return sendProOutcome(ctx, answ)
}

func stepProWordsOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "pro_name", "pro_start":
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if err := ctx.Transition(data, ctx.Session.State, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "reset":
		return stepResetCallback(ctx)

	default:
		logs.Debugf("[!:%s] unknown callback %q in pro_words\n", ctx.Ecode, data)
		return nil
	}
}

// --- pro_done ---

func stepProDoneOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "pro_start", "pro_name":
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if err := ctx.Transition(data, SessionStatePayloadSomething, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "restore":
		// "Restore the brigade" button of pro_brigade_deleted.
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if err := ctx.Transition("restore_start", 0, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "reset":
		return stepResetCallback(ctx)

	default:
		logs.Debugf("[!:%s] unknown callback %q in pro_done\n", ctx.Ecode, data)
		return nil
	}
}

// --- helpers ---

// normalizeWords turns the user's six words into one space-separated line,
// the same way the restore and VIP identify steps do.
func normalizeWords(text string) string {
	return strings.Join(
		strings.Fields(
			strings.TrimSpace(
				strings.Replace(
					strings.Replace(text, ",", " ", -1),
					"\"", "", -1),
			),
		),
		" ",
	)
}

// sendProWordsFailed shows "couldn't identify your brigade" and stays on
// pro_words so the next text is retried against the same name.
func sendProWordsFailed(ctx *StepContext, name []byte) error {
	text := ctx.FlowProMessage(flowStageProWordsFail, "")
	kb := ctx.FlowProKeyboard(flowStageProWordsFail, nil)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send pro_words_fail: %w", err)
	}

	return ctx.SaveSession(newMsg, stageProWords, ctx.Session.State, name)
}

// proOutcomeStage maps a protrial status to the PRO flow stage that
// announces it; "" for statuses that are not terminal outcomes (not_found is
// handled by the words step, unknown statuses are errors).
func proOutcomeStage(status string) string {
	switch status {
	case proStatusTrial:
		return flowStageProTrialStarted
	case proStatusPaid:
		return flowStageProPaidStarted
	case proStatusAlreadyActive:
		return flowStageProAlreadyActive
	case proStatusTrialUsed:
		return flowStageProTrialUsed
	case proStatusOtherTrialActive:
		return flowStageProTrialOtherActive
	case proStatusDeleted:
		return flowStageProBrigadeDeleted
	case proStatusClosed:
		return flowStageProClosed
	default:
		return ""
	}
}

// proVars are the placeholders the PRO flow texts and button targets may
// use: {{until}} (end of the period, as a date), {{days}} (whole days of it)
// and {{brigade_ref}} (the obfuscated brigade id, for deep links).
func proVars(answ *proTrialAnswer, lang string, now time.Time) map[string]string {
	vars := map[string]string{
		"until":       formatProUntil(answ.UntilTime(), lang),
		"days":        strconv.Itoa(answ.DaysLeft(now)),
		"brigade_ref": answ.BrigadeID,
	}

	return vars
}

// formatProUntil renders the end of a PRO period as a date in the user's
// language; "" for the zero time so a missing value never shows as 0001.
func formatProUntil(until time.Time, lang string) string {
	if until.IsZero() {
		return ""
	}

	if lang == langEN {
		return until.Format("January 2, 2006")
	}

	return until.Format("02.01.2006")
}

func applyProVars(text string, vars map[string]string) string {
	for k, v := range vars {
		text = strings.ReplaceAll(text, "{{"+k+"}}", v)
	}

	return text
}

// sendProOutcome renders the ministry's answer from the PRO flow and parks
// the session on pro_done.
func sendProOutcome(ctx *StepContext, answ *proTrialAnswer) error {
	stage := proOutcomeStage(answ.Status)
	if stage == "" {
		return fmt.Errorf("protrial: code %d status %q: %s", answ.Code, answ.Status, answ.Message)
	}

	logs.Infof("[%s] protrial for %d: code %d status %s until %s\n", ctx.Ecode, ctx.ChatID, answ.Code, answ.Status, answ.Until)

	vars := proVars(answ, ctx.Lang, time.Now().UTC())

	text := applyProVars(ctx.FlowProMessage(stage, ""), vars)
	if text == "" {
		// Flow JSON without this stage: the ministry may already have
		// switched PRO on, so say that something went wrong instead of
		// staying silent, and log which stage is missing.
		logs.Errf("[!:%s] PRO flow stage %q has no text\n", ctx.Ecode, stage)

		return fmt.Errorf("stage %q has no text", stage)
	}

	kb := ctx.FlowProKeyboard(stage, nil, vars)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send %s: %w", stage, err)
	}

	return ctx.SaveSession(newMsg, stageProDone, SessionStatePayloadSomething, nil)
}

// checkProIdentifyLockout is checkVIPIdentifyLockout with the PRO flow's
// text: the counter is shared, both flows guess the same name + 6 words.
func checkProIdentifyLockout(ctx *StepContext) bool {
	hours := vipIdentifyLockRemainingHours(ctx.Opts.db, ctx.ChatID)
	if hours <= 0 {
		return false
	}

	text := ctx.FlowProMessage(flowStageProIdentifyLocked, VIPIdentifyLockedFallback)
	text = strings.NewReplacer("{{hours}}", strconv.Itoa(hours), "%d", strconv.Itoa(hours)).Replace(text)

	kb := ctx.FlowProKeyboard(flowStageProIdentifyLocked, nil)

	if _, err := ctx.Send(text, &kb); err != nil {
		logs.Errf("[!:%s] send pro_identify_locked: %s\n", ctx.Ecode, err)
	}

	return true
}
