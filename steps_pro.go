package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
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
	stageProKey   = 114 // socket key: kind choice (deep link prokey_<brigade> from the keydesk, /prokey)
	stageProNew   = 115 // a brand-new PRO brigade for this chat: the confirm screen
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

	// New PRO brigade (the second button of pro_start, Yusup 2026-12-22):
	// the confirm screen, the "creating" notice, the welcome and the refusals.
	flowStageProNew           = "pro_new"
	flowStageProNewWait       = "pro_new_wait"
	flowStageProNewDone       = "pro_new_done"
	flowStageProNewHasBrigade = "pro_new_has_brigade"
	flowStageProNewTrialUsed  = "pro_new_trial_used"
	flowStageProNewNoSlots    = "pro_new_no_slots"
	flowStageProNewClosed     = "pro_new_closed"
	flowStageProNewFailed     = "pro_new_failed"

	// socket keys (ministry verb prokey, PRO_STATE_TRIAL.md 8.8)
	flowStageProKeyKind        = "pro_key_kind"
	flowStageProKeyIssued      = "pro_key_issued"
	flowStageProKeyNotPaid     = "pro_key_not_paid"
	flowStageProKeyRateLimited = "pro_key_rate_limited"
	flowStageProKeyCap         = "pro_key_cap"
	flowStageProKeyNotOwner    = "pro_key_not_owner"
	flowStageProKeyNoBilling   = "pro_key_no_billing"
	flowStageProKeyFailed      = "pro_key_failed"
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

	// Socket key: the kind choice; the payload is the obfuscated brigade id
	// from the deep link (empty = the chat's only PRO brigade).
	RegisterStep(&Step{
		ID:         "pro_key",
		FlowStage:  flowStageProKeyKind,
		OnEnter:    stepProKeyOnEnter,
		OnMessage:  stepProKeyOnMessage,
		OnCallback: stepProKeyOnCallback,
	})

	LegacyStageToStepID[stageProKey] = "pro_key"
	StepIDToLegacyStage["pro_key"] = stageProKey

	// New PRO brigade: the confirm screen; «Создать» calls the ministry
	// procreate verb and the outcome parks the session on pro_done.
	RegisterStep(&Step{
		ID:         "pro_new",
		FlowStage:  flowStageProNew,
		OnEnter:    stepProNewOnEnter,
		OnMessage:  stepProNewOnMessage,
		OnCallback: stepProNewOnCallback,
	})

	LegacyStageToStepID[stageProNew] = "pro_new"
	StepIDToLegacyStage["pro_new"] = stageProNew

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

	case "pro_new":
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if err := ctx.Transition("pro_new", ctx.Session.State, nil); err != nil {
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

	if answ.Code == 200 {
		afterProClaim(ctx, answ)
	}

	return sendProOutcome(ctx, answ)
}

// afterProClaim runs once PRO is on: the brigade is registered in the
// partner's billing under this chat (the payment links and the key creation
// are keyed by Telegram id), then the ministry issues the included socket
// keys. Both are best effort here: a failure is logged, the outcome message
// still goes out, and ckpro / the next prokey call retry what is missing.
func afterProClaim(ctx *StepContext, answ *proTrialAnswer) {
	ref, err := uuid.Parse(answ.BrigadeID)
	if err != nil {
		logs.Errf("[!:%s] protrial answered brigade_id %q: %s\n", ctx.Ecode, answ.BrigadeID, err)

		return
	}

	if err := reserveVIPWithMinistry(ctx.Dept, ref, ctx.ChatID); err != nil {
		logs.Errf("[!:%s] reserve brigade %s in billing after the claim: %s\n", ctx.Ecode, ref, err)
	}

	keys, err := RequestProKey(ctx.Dept, ctx.ChatID, ref, "", true, "")
	if err != nil {
		logs.Errf("[!:%s] included keys of %s: %s\n", ctx.Ecode, ref, err)

		return
	}

	logs.Infof("[%s] included keys of %s: %d %s (%d issued, %d had, %d active) %s\n", ctx.Ecode, ref, keys.Code, keys.Status, keys.Issued, keys.Had, keys.Active, keys.Message)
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
	case "pro_start", "pro_name", "pro_new":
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

// --- pro_new: a brand-new PRO brigade for this chat ---

func stepProNewOnEnter(ctx *StepContext) error {
	text := ctx.FlowProMessage(flowStageProNew, "")
	kb := ctx.FlowProKeyboard(flowStageProNew, nil)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send pro_new: %w", err)
	}

	return ctx.SaveSession(newMsg, stageProNew, SessionStatePayloadSomething, nil)
}

func stepProNewOnMessage(ctx *StepContext, _ *tgbotapi.Message) error {
	if ctx.CheckMaintenance(true) {
		return nil
	}

	// Text instead of a button: show the confirm screen again.
	return ctx.Transition("pro_new", ctx.Session.State, nil)
}

func stepProNewOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "pro_new_create":
		if ctx.CheckMaintenance(true) {
			return nil
		}

		return createProBrigade(ctx)

	case "pro_start":
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if err := ctx.Transition("pro_start", ctx.Session.State, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "reset":
		return stepResetCallback(ctx)

	default:
		logs.Debugf("[!:%s] unknown callback %q in pro_new\n", ctx.Ecode, data)
		return nil
	}
}

// requestProCreate and sendProNewGrants are the ministry call and the
// grants delivery behind variables for the tests.
var (
	requestProCreate = RequestProCreate
	sendProNewGrants = SendBrigadierGrants
)

// createProBrigade asks the ministry for the brigade. The confirm screen
// goes away first and a "creating" notice takes its place, so a second tap
// has nothing to hit while the realm works (several seconds). On 201 the
// welcome is shown, the grants (name, person, six words, key, keydesk link)
// follow exactly like for a free brigade, and the included PRO keys are
// requested; every other status gets its own stage.
func createProBrigade(ctx *StepContext) error {
	waitID := 0

	if wait := ctx.FlowProMessage(flowStageProNewWait, ""); wait != "" {
		if msg, err := ctx.Send(wait, nil); err == nil {
			waitID = msg.MessageID
		}
	}

	ctx.RemoveMessage(ctx.Session.OurMsgID)

	answ, err := requestProCreate(ctx.Dept, ctx.ChatID, ctx.Lang, ctx.Session.Label)

	if waitID != 0 {
		ctx.RemoveMessage(waitID)
	}

	if err != nil {
		// Transport or ministry failure, not the user's fault: the failed
		// stage offers a retry, the error goes to the log with the ecode.
		logs.Errf("[!:%s] procreate for %d: %s\n", ctx.Ecode, ctx.ChatID, err)

		return sendProNewOutcome(ctx, &proCreateAnswer{})
	}

	logs.Infof("[%s] procreate for %d: code %d status %s\n", ctx.Ecode, ctx.ChatID, answ.Code, answ.Status)

	if answ.Code == http.StatusCreated {
		return sendProNewCreated(ctx, answ)
	}

	return sendProNewOutcome(ctx, answ)
}

// sendProNewCreated - the PRO welcome of the new brigade, then the grants
// trickle in from the main flow (the same messages a free brigade gets).
func sendProNewCreated(ctx *StepContext, answ *proCreateAnswer) error {
	vars := proVars(answ.Pro, ctx.Lang, time.Now().UTC())
	vars["name"] = answ.Name

	text := applyProVars(ctx.FlowProMessage(flowStageProNewDone, ""), vars)
	if text == "" {
		logs.Errf("[!:%s] PRO flow stage %q has no text\n", ctx.Ecode, flowStageProNewDone)

		return fmt.Errorf("stage %q has no text", flowStageProNewDone)
	}

	kb := ctx.FlowProKeyboard(flowStageProNewDone, nil, vars)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send %s: %w", flowStageProNewDone, err)
	}

	grants := answ.Answer
	ctx.Opts.wg.Add(1)

	go func() {
		if err := sendProNewGrants(ctx.Opts.bot, ctx.Opts.wg,
			ministryMessage(ctx.Opts.flowMainUrl, "grant_message", MainTrackGrantMessage, ctx.Lang),
			ctx.ChatID, ctx.Ecode, &grants, ctx.Lang, ctx.Opts.flowMainUrl); err != nil {
			logs.Errf("[!:%s] send grants of the new PRO brigade: %s\n", ctx.Ecode, err)
		}
	}()

	afterProClaim(ctx, answ.Pro)

	return ctx.SaveSession(newMsg, stageProDone, SessionStatePayloadSomething, nil)
}

// proCreateOutcomeStage maps a procreate status to the stage that explains
// it; anything unknown (and a transport failure) is the failed stage.
func proCreateOutcomeStage(status string) string {
	switch status {
	case proCreateStatusClosed:
		return flowStageProNewClosed
	case proCreateStatusTrialUsed:
		return flowStageProNewTrialUsed
	case proCreateStatusHasBrigade:
		return flowStageProNewHasBrigade
	case proCreateStatusNoSlots:
		return flowStageProNewNoSlots
	default:
		return flowStageProNewFailed
	}
}

// sendProNewOutcome renders a refusal of procreate and parks the session on
// pro_done (its buttons lead to «I have a brigade», a retry or the menu).
func sendProNewOutcome(ctx *StepContext, answ *proCreateAnswer) error {
	stage := proCreateOutcomeStage(answ.Status)

	vars := map[string]string{}
	if answ.Pro != nil {
		vars = proVars(answ.Pro, ctx.Lang, time.Now().UTC())
	}

	text := applyProVars(ctx.FlowProMessage(stage, ""), vars)
	if text == "" {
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

// --- pro_key: a PRO key (partner network) on the brigadier's request ---

// cmdProKey handles /prokey and the keydesk's deep link
// /start prokey_<obfuscated brigade id> (the keydesk knows the id as the JWT
// subject). The brigade id goes into the session payload; the ministry
// checks that this chat owns it.
func cmdProKey(ctx *StepContext, msg *tgbotapi.Message, startArg string) error {
	if !proAllowed(ctx) {
		logs.Debugf("[d:%s] /prokey from a chat outside PRO_CHAT_IDS, ignored\n", ctx.Ecode)

		return cmdDefault(ctx, msg)
	}

	if ctx.CheckMaintenance(true) {
		return nil
	}

	if ctx.Session.Stage == stageMainTrackCleanup && ctx.Session.State == SessionStatePayloadBan {
		ctx.SendReply(msg.MessageID, ctx.FlowMessage("conversation_finished", MainTrackWarnConversationsFinished))

		return nil
	}

	ref, kind, ok := parseProKeyArg(startArg)
	if ok && kind != "" {
		// The keydesk's chooser already picked Basic / Unlim: no question,
		// the ministry answers and the bot tells the outcome.
		return requestProKeyAndTell(ctx, ref, kind)
	}

	var payload []byte

	if ok {
		payload = []byte(ref.String())
	}

	return ctx.Transition("pro_key", SessionStatePayloadSomething, payload)
}

// parseProKeyArg reads the brigade id and an optional key kind out of
// "prokey_<uuid>" or "prokey_<uuid>_basic" / "_unlim" (the keydesk sends the
// kind when the brigadier chose it there). ok is false for a bare "prokey"
// or anything that is not a uuid; an unknown kind is dropped, the bot asks.
func parseProKeyArg(startArg string) (uuid.UUID, string, bool) {
	rest, ok := strings.CutPrefix(startArg, "prokey")
	if !ok {
		return uuid.Nil, "", false
	}

	rest = strings.TrimLeft(rest, "_-")
	if rest == "" {
		return uuid.Nil, "", false
	}

	idPart, kind, _ := strings.Cut(rest, "_")

	id, err := uuid.Parse(idPart)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, "", false
	}

	switch kind {
	case "basic", "unlim":
	default:
		kind = ""
	}

	return id, kind, true
}

// requestProKeyAndTell asks the ministry for a key of the kind and renders
// the answer; shared by the Basic / Unlim buttons and the keydesk deep link
// that carries the kind.
func requestProKeyAndTell(ctx *StepContext, ref uuid.UUID, kind string) error {
	answ, err := RequestProKey(ctx.Dept, ctx.ChatID, ref, kind, false, "")
	if err != nil {
		// Transport or ministry failure: generic error with the code, the
		// choice (if any) stays on screen for a retry.
		return fmt.Errorf("prokey: %w", err)
	}

	return sendProKeyOutcome(ctx, answ)
}

func stepProKeyOnEnter(ctx *StepContext) error {
	text := ctx.FlowProMessage(flowStageProKeyKind, "")
	kb := ctx.FlowProKeyboard(flowStageProKeyKind, nil)

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send pro_key_kind: %w", err)
	}

	return ctx.SaveSession(newMsg, stageProKey, SessionStatePayloadSomething, ctx.Session.Payload)
}

func stepProKeyOnMessage(ctx *StepContext, _ *tgbotapi.Message) error {
	if ctx.CheckMaintenance(true) {
		return nil
	}

	// Text instead of a button: show the choice again, same brigade.
	return ctx.Transition("pro_key", ctx.Session.State, ctx.Session.Payload)
}

func stepProKeyOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "pro_key_basic", "pro_key_unlim":
		if ctx.CheckMaintenance(true) {
			return nil
		}

		kind := strings.TrimPrefix(data, "pro_key_")

		ref := uuid.Nil
		if len(ctx.Session.Payload) > 0 {
			if id, err := uuid.Parse(string(ctx.Session.Payload)); err == nil {
				ref = id
			}
		}

		defer ctx.RemoveMessage(ctx.Session.OurMsgID)

		return requestProKeyAndTell(ctx, ref, kind)

	case "pro_start":
		if ctx.CheckMaintenance(true) {
			return nil
		}
		if err := ctx.Transition("pro_start", SessionStatePayloadSomething, nil); err != nil {
			return err
		}
		defer ctx.RemoveMessage(ctx.Session.OurMsgID)
		return nil

	case "reset":
		return stepResetCallback(ctx)

	default:
		logs.Debugf("[!:%s] unknown callback %q in pro_key\n", ctx.Ecode, data)
		return nil
	}
}

// proKeyOutcomeStage maps a prokey status to the PRO flow stage that
// announces it. Every status has a stage: the ministry decided, the bot only
// tells.
func proKeyOutcomeStage(status string) string {
	switch status {
	case proKeyStatusIssued, proKeyStatusIncluded:
		return flowStageProKeyIssued
	case proKeyStatusNotPaid:
		return flowStageProKeyNotPaid
	case proKeyStatusRateLimited, proKeyStatusDuplicate:
		return flowStageProKeyRateLimited
	case proKeyStatusCapReached:
		return flowStageProKeyCap
	case proKeyStatusNotOwner, proKeyStatusNotFound, proKeyStatusDeleted, proKeyStatusBadArgs:
		return flowStageProKeyNotOwner
	case proKeyStatusNoBillingUser, proKeyStatusBillingMismatch:
		return flowStageProKeyNoBilling
	default:
		return flowStageProKeyFailed
	}
}

// proKeyVars are the placeholders of the PRO key texts: {{kind}} (Basic /
// Unlim), {{key_name}}, {{active}}, {{until}} (rate limit, as a local date
// and time) and {{code}}.
func proKeyVars(answ *proKeyAnswer, lang string) map[string]string {
	kind := answ.Kind
	switch kind {
	case "basic":
		kind = "Basic"
	case "unlim":
		kind = "Unlim"
	}

	until := ""
	if t := answ.UntilTime(); !t.IsZero() {
		if lang == langEN {
			until = t.Format("January 2, 2006 15:04 UTC")
		} else {
			until = t.Format("02.01.2006 15:04 UTC")
		}
	}

	return map[string]string{
		"kind":     kind,
		"key_name": answ.KeyName,
		"active":   strconv.Itoa(answ.Active),
		"until":    until,
		"code":     strconv.Itoa(answ.Code),
	}
}

// sendProKeyOutcome renders the ministry's answer to a key request and parks
// the session on pro_done.
func sendProKeyOutcome(ctx *StepContext, answ *proKeyAnswer) error {
	stage := proKeyOutcomeStage(answ.Status)
	vars := proKeyVars(answ, ctx.Lang)

	logs.Infof("[%s] prokey for %d: code %d status %s kind %s key %s active %d %s\n", ctx.Ecode, ctx.ChatID, answ.Code, answ.Status, answ.Kind, answ.KeyName, answ.Active, answ.Message)

	text := applyProVars(ctx.FlowProMessage(stage, ""), vars)
	if text == "" {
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
