package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vpngen/ministry"

	badger "github.com/dgraph-io/badger/v4"
	tgbotapi "github.com/vpngen/embassy-tgbot/telegram-bot-api"
)

// tgStub stands in for the Telegram Bot API: every method succeeds, sent
// messages are recorded so the test can read what the user would see.
type tgStub struct {
	mu   sync.Mutex
	next int
	sent []tgSent
}

type tgSent struct {
	Method string
	Text   string // text, or the caption of a document
	File   string // sendDocument: the file_id or URL the bot passed
	Markup tgbotapi.InlineKeyboardMarkup
}

func (s *tgStub) handler(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	_ = r.ParseForm()

	s.mu.Lock()
	defer s.mu.Unlock()

	var result string

	switch method {
	case "getMe":
		result = `{"id":1,"is_bot":true,"first_name":"stub","username":"stubbot"}`
	case "sendMessage", "editMessageText":
		s.next++

		rec := tgSent{Method: method, Text: r.Form.Get("text")}
		if rm := r.Form.Get("reply_markup"); rm != "" {
			_ = json.Unmarshal([]byte(rm), &rec.Markup)
		}
		s.sent = append(s.sent, rec)

		result = fmt.Sprintf(`{"message_id":%d,"date":%d,"chat":{"id":%s,"type":"private"},"text":%q}`,
			s.next, time.Now().Unix()+int64(s.next), r.Form.Get("chat_id"), rec.Text)
	case "sendDocument":
		// "bad-file-id" is refused like Telegram refuses an unknown file_id;
		// anything else is accepted and answered with a stub file_id.
		if r.Form.Get("document") == "bad-file-id" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: wrong file identifier/HTTP URL specified"}`)

			return
		}

		s.next++

		rec := tgSent{Method: method, Text: r.Form.Get("caption"), File: r.Form.Get("document")}
		if rm := r.Form.Get("reply_markup"); rm != "" {
			_ = json.Unmarshal([]byte(rm), &rec.Markup)
		}
		s.sent = append(s.sent, rec)

		result = fmt.Sprintf(`{"message_id":%d,"date":%d,"chat":{"id":%s,"type":"private"},"caption":%q,"document":{"file_id":"stub-file-id","file_unique_id":"stub-unique"}}`,
			s.next, time.Now().Unix()+int64(s.next), r.Form.Get("chat_id"), rec.Text)
	default:
		result = "true"
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ok":true,"result":%s}`, result)
}

func (s *tgStub) last() tgSent {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.sent) == 0 {
		return tgSent{}
	}

	return s.sent[len(s.sent)-1]
}

func (s *tgStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.sent)
}

// all returns a copy of everything sent so far, in order.
func (s *tgStub) all() []tgSent {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]tgSent(nil), s.sent...)
}

func callbacks(kb tgbotapi.InlineKeyboardMarkup) []string {
	var out []string
	for _, row := range kb.InlineKeyboard {
		for _, b := range row {
			switch {
			case b.CallbackData != nil:
				out = append(out, *b.CallbackData)
			case b.URL != nil:
				out = append(out, "url:"+*b.URL)
			}
		}
	}

	return out
}

// adminStub serves the real flow JSON files of the admin-panel repo next to
// this one; the test is skipped when they are not checked out.
func adminStub(t *testing.T) *httptest.Server {
	dir := filepath.Join("..", "admin-panel", "flows")
	if _, err := os.Stat(filepath.Join(dir, "pro.json")); err != nil {
		t.Skipf("admin-panel flows not available: %s", err)
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := strings.CutPrefix(r.URL.Path, "/api/flows/")
		if !ok {
			// the flat ministry messages (lifecycle pushes, grants)
			if r.URL.Path != "/api/ministry" {
				http.NotFound(w, r)
				return
			}
			id = "ministry"
		}
		if r.URL.Query().Get("lang") == langEN {
			id += "_en"
		}
		http.ServeFile(w, r, filepath.Join(dir, id+".json"))
	}))
}

type proHarness struct {
	t      *testing.T
	tg     *tgStub
	ctx    *StepContext
	msgID  int
	stages map[string]map[string]string // lang -> stage id -> message
}

func newProHarness(t *testing.T, chatID int64, lang string) *proHarness {
	t.Helper()

	admin := adminStub(t)
	t.Cleanup(admin.Close)

	tg := &tgStub{}
	tgSrv := httptest.NewServer(http.HandlerFunc(tg.handler))
	t.Cleanup(tgSrv.Close)

	bot, err := tgbotapi.NewBotAPIWithAPIEndpoint("token", tgSrv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatalf("stub bot: %s", err)
	}

	db, err := badger.Open(badger.DefaultOptions("").WithInMemory(true).WithLogger(nil))
	if err != nil {
		t.Fatalf("badger: %s", err)
	}
	t.Cleanup(func() { db.Close() })

	telegramIDCover = 0x5a5a
	supportURLGlobal = "https://t.me/stub_support"
	// main does this at startup; setLabel (reset button) needs the quiz prefixes.
	SetSupportMessages(supportURLGlobal)
	flowMainURLGlobal = admin.URL + "/api/flows/main"

	opts := handlerOpts{
		wg:            &sync.WaitGroup{},
		db:            db,
		bot:           bot,
		cw:            NewChatsWins(),
		supportURL:    supportURLGlobal,
		flowMainUrl:   admin.URL + "/api/flows/main",
		flowVipUrl:    admin.URL + "/api/flows/vip",
		flowProUrl:    admin.URL + "/api/flows/pro",
		sessionSecret: []byte("test-session-secret"),
	}

	h := &proHarness{t: t, tg: tg, stages: map[string]map[string]string{}}
	h.ctx = &StepContext{
		Opts:    opts,
		Session: &Session{},
		ChatID:  chatID,
		Ecode:   "test",
		Lang:    lang,
		Dept:    MinistryOpts{fake: true},
	}

	for _, l := range []string{langRU, langEN} {
		flow, err := fetchFlowRuntime(opts.flowProUrl, l)
		if err != nil {
			t.Fatalf("fetch pro flow %s: %s", l, err)
		}
		h.stages[l] = map[string]string{}
		for _, s := range flow.Stages {
			h.stages[l][s.ID] = strings.ReplaceAll(s.Message, "{{support_url}}", supportURLGlobal)
		}
	}

	return h
}

// reload mirrors the dispatcher: the session is read from the DB before
// every update, and OurMsgID is the message the button was pressed on.
func (h *proHarness) reload() {
	h.t.Helper()

	s, err := checkSession(h.ctx.Opts.db, h.ctx.Opts.sessionSecret, h.ctx.ChatID)
	if err != nil {
		h.t.Fatalf("check session: %s", err)
	}
	h.ctx.Session = s
	h.ctx.Session.OurMsgID = h.tg.count()
}

func (h *proHarness) text(msg string) *tgbotapi.Message {
	h.msgID++

	return &tgbotapi.Message{MessageID: h.msgID, Text: msg, Chat: &tgbotapi.Chat{ID: h.ctx.ChatID}}
}

func (h *proHarness) wantStage(stage int, stageID string) {
	h.t.Helper()
	h.reload()

	if h.ctx.Session.Stage != stage {
		h.t.Fatalf("session stage = %d, want %d (%s)", h.ctx.Session.Stage, stage, stageID)
	}

	want := h.stages[h.ctx.Lang][stageID]
	if want == "" {
		h.t.Fatalf("flow has no stage %q for %s", stageID, h.ctx.Lang)
	}

	last := h.tg.last()
	if last.Text != want {
		h.t.Fatalf("last message for %s:\n got %q\nwant %q", stageID, last.Text, want)
	}
}

// wantOutcome checks a terminal message whose text carries substituted
// placeholders: it must start like the stage text up to the first one and
// contain no unresolved {{...}}.
func (h *proHarness) wantOutcome(stageID string) string {
	h.t.Helper()
	h.reload()

	if h.ctx.Session.Stage != stageProDone {
		h.t.Fatalf("session stage = %d, want pro_done", h.ctx.Session.Stage)
	}

	want := h.stages[h.ctx.Lang][stageID]
	prefix, _, _ := strings.Cut(want, "{{")

	last := h.tg.last()
	if !strings.HasPrefix(last.Text, prefix) {
		h.t.Fatalf("outcome %s:\n got %q\nwant prefix %q", stageID, last.Text, prefix)
	}
	if strings.Contains(last.Text, "{{") {
		h.t.Fatalf("outcome %s has an unresolved placeholder: %q", stageID, last.Text)
	}

	return last.Text
}

func TestProFlowVIPBrigadeGetsPaidMonth(t *testing.T) {
	h := newProHarness(t, 1001, langRU)
	ctx := h.ctx

	if err := cmdGetPro(ctx, h.text("/getpro")); err != nil {
		t.Fatalf("/getpro: %s", err)
	}
	h.wantStage(stageProStart, flowStageProStart)

	if got := callbacks(h.tg.last().Markup); strings.Join(got, ",") != "pro_name,pro_new,reset" {
		t.Fatalf("pro_start buttons = %v", got)
	}

	if err := stepProStartOnCallback(ctx, "pro_name"); err != nil {
		t.Fatalf("start -> name: %s", err)
	}
	h.wantStage(stageProName, flowStageProName)

	if err := stepProNameOnMessage(ctx, h.text("Эйнштейн")); err != nil {
		t.Fatalf("bad name: %s", err)
	}
	h.wantStage(stageProName, flowStageProNameFail)

	if err := stepProNameOnMessage(ctx, h.text("VIP Эйнштейн")); err != nil {
		t.Fatalf("good name: %s", err)
	}
	h.wantStage(stageProWords, flowStageProWords)
	if string(ctx.Session.Payload) != "VIP Эйнштейн" {
		t.Fatalf("payload = %q", ctx.Session.Payload)
	}

	if err := stepProWordsOnMessage(ctx, h.text("один два три")); err != nil {
		t.Fatalf("short words: %s", err)
	}
	h.wantStage(stageProWords, flowStageProWordsFail)
	if string(ctx.Session.Payload) != "VIP Эйнштейн" {
		t.Fatalf("payload after fail = %q", ctx.Session.Payload)
	}

	if err := stepProWordsOnMessage(ctx, h.text("один, два, три, четыре, пять, шесть")); err != nil {
		t.Fatalf("words: %s", err)
	}
	text := h.wantOutcome(flowStageProPaidStarted)

	until := time.Now().UTC().AddDate(0, 1, 0).Format("02.01.2006")
	if !strings.Contains(text, until) {
		t.Fatalf("paid outcome lacks the date %s: %q", until, text)
	}

	// Buttons of the outcome come from the flow with {{support_url}} applied.
	if got := callbacks(h.tg.last().Markup); strings.Join(got, ",") != "reset,url:"+supportURLGlobal {
		t.Fatalf("outcome buttons = %v", got)
	}

	// Main menu from pro_done lands on welcome (main flow).
	if err := stepProDoneOnCallback(ctx, "reset"); err != nil {
		t.Fatalf("reset: %s", err)
	}
	h.reload()
	if ctx.Session.Stage != stageMainTrackWaitForWanting {
		t.Fatalf("after reset stage = %d", ctx.Session.Stage)
	}
}

func TestProFlowRegularBrigadeGetsTrialEN(t *testing.T) {
	h := newProHarness(t, 1002, langEN)
	ctx := h.ctx

	// /start getpro deep link uses the same entry point.
	if err := cmdStart(ctx, &tgbotapi.Message{MessageID: 1, Text: "/start getpro", Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Offset: 0, Length: 6}}}); err != nil {
		t.Fatalf("/start getpro: %s", err)
	}
	h.wantStage(stageProStart, flowStageProStart)

	if err := stepProStartOnCallback(ctx, "pro_name"); err != nil {
		t.Fatalf("start -> name: %s", err)
	}
	if err := stepProNameOnMessage(ctx, h.text("Весёлый Эйнштейн")); err != nil {
		t.Fatalf("name: %s", err)
	}
	h.wantStage(stageProWords, flowStageProWords)

	if err := stepProWordsOnMessage(ctx, h.text("one two three four five six")); err != nil {
		t.Fatalf("words: %s", err)
	}
	text := h.wantOutcome(flowStageProTrialStarted)

	// Nataliia's day-0 welcome (2026-12-09) carries the trial length, not the end date.
	if !strings.Contains(text, "14 days") || strings.Contains(text, "{{") {
		t.Fatalf("trial outcome: %q", text)
	}
}

func TestProFlowWrongWordsLockOut(t *testing.T) {
	h := newProHarness(t, 1003, langRU)
	ctx := h.ctx

	if err := cmdGetPro(ctx, h.text("/getpro")); err != nil {
		t.Fatalf("/getpro: %s", err)
	}
	if err := stepProStartOnCallback(ctx, "pro_name"); err != nil {
		t.Fatalf("start -> name: %s", err)
	}
	if err := stepProNameOnMessage(ctx, h.text("Nope Эйнштейн")); err != nil {
		t.Fatalf("name: %s", err)
	}
	h.wantStage(stageProWords, flowStageProWords)

	if err := stepProWordsOnMessage(ctx, h.text("один два три четыре пять шесть")); err != nil {
		t.Fatalf("wrong words: %s", err)
	}
	h.wantStage(stageProWords, flowStageProWordsFail)

	// One genuine miss arms a one-hour lockout; the next try is refused with
	// the hours substituted into the PRO flow text.
	if err := stepProWordsOnMessage(ctx, h.text("один два три четыре пять шесть")); err != nil {
		t.Fatalf("locked words: %s", err)
	}
	want := strings.ReplaceAll(h.stages[langRU][flowStageProIdentifyLocked], "{{hours}}", "1")
	if got := h.tg.last().Text; got != want {
		t.Fatalf("locked text:\n got %q\nwant %q", got, want)
	}
	h.reload()
	if ctx.Session.Stage != stageProWords {
		t.Fatalf("stage after lockout = %d", ctx.Session.Stage)
	}

	// The start button is refused too while locked.
	before := h.tg.count()
	if err := stepProStartOnCallback(ctx, "pro_name"); err != nil {
		t.Fatalf("locked start: %s", err)
	}
	if h.tg.last().Text != want || h.tg.count() != before+1 {
		t.Fatalf("locked start did not show the lockout text")
	}
}

func TestProFlowOtherOutcomes(t *testing.T) {
	cases := []struct {
		name  string
		stage string
	}{
		{"Used Эйнштейн", flowStageProTrialUsed},
		{"Active Эйнштейн", flowStageProAlreadyActive},
		{"Other Эйнштейн", flowStageProTrialOtherActive},
		{"Deleted Эйнштейн", flowStageProBrigadeDeleted},
		{"Closed Эйнштейн", flowStageProClosed},
	}

	for i, c := range cases {
		h := newProHarness(t, 2000+int64(i), langRU)
		ctx := h.ctx

		if err := cmdGetPro(ctx, h.text("/getpro")); err != nil {
			t.Fatalf("%s: /getpro: %s", c.name, err)
		}
		if err := stepProStartOnCallback(ctx, "pro_name"); err != nil {
			t.Fatalf("%s: start: %s", c.name, err)
		}
		if err := stepProNameOnMessage(ctx, h.text(c.name)); err != nil {
			t.Fatalf("%s: name: %s", c.name, err)
		}
		if err := stepProWordsOnMessage(ctx, h.text("один два три четыре пять шесть")); err != nil {
			t.Fatalf("%s: words: %s", c.name, err)
		}
		h.wantOutcome(c.stage)

		if c.stage == flowStageProBrigadeDeleted {
			if got := callbacks(h.tg.last().Markup); got[0] != "restore" {
				t.Fatalf("deleted outcome buttons = %v", got)
			}
			if err := stepProDoneOnCallback(ctx, "restore"); err != nil {
				t.Fatalf("restore from deleted: %s", err)
			}
			h.reload()
			if ctx.Session.Stage != stageRestoreTrackStart {
				t.Fatalf("after restore button stage = %d", ctx.Session.Stage)
			}
		}
	}
}

// With PRO_CHAT_IDS set, an unlisted chat gets nothing from /getpro, the
// deep link falls through to the ordinary welcome, and the welcome button
// is ignored; a listed chat enters the flow as usual.
func TestProFlowChatGate(t *testing.T) {
	h := newProHarness(t, 500100, langRU)
	ctx := h.ctx
	ctx.Opts.proChatIDs = map[int64]bool{1: true}

	if err := cmdGetPro(ctx, h.text("/getpro")); err != nil {
		t.Fatalf("/getpro unlisted: %s", err)
	}
	// An unlisted chat is treated like any unknown command: cmdDefault
	// re-renders the current step (welcome here), never the PRO start.
	h.reload()
	if ctx.Session.Stage == stageProStart {
		t.Fatalf("unlisted chat entered the PRO flow, stage %d", ctx.Session.Stage)
	}
	for _, m := range h.tg.sent {
		if m.Text == h.stages[langRU][flowStageProStart] {
			t.Fatal("unlisted chat got the pro_start text")
		}
	}

	ctx.Session.Stage = stageMainTrackWaitForWanting
	if err := stepWelcomeOnCallback(ctx, "pro_start"); err != nil {
		t.Fatalf("welcome pro_start unlisted: %s", err)
	}
	h.reload()
	if ctx.Session.Stage == stageProStart {
		t.Fatal("welcome button must be ignored for an unlisted chat")
	}

	ctx.Opts.proChatIDs[500100] = true
	if err := cmdGetPro(ctx, h.text("/getpro")); err != nil {
		t.Fatalf("/getpro listed: %s", err)
	}
	h.wantStage(stageProStart, flowStageProStart)
}

// TestProKeyFlowFromKeydeskDeepLink: the keydesk's "socket key" button opens
// /start prokey_<brigade>, the bot offers Basic / Unlim, the ministry answer
// (FAKE here) is rendered from the flow with every placeholder filled.
func TestProKeyFlowFromKeydeskDeepLink(t *testing.T) {
	h := newProHarness(t, 1003, langRU)
	ctx := h.ctx

	ref := "0f3ab7a5-6e6f-4b14-9a33-8c8d2f1b1c2d"

	if got, kind, ok := parseProKeyArg("prokey_" + ref); !ok || kind != "" || got.String() != ref {
		t.Fatalf("parseProKeyArg: %v %v", got, ok)
	}

	if _, _, ok := parseProKeyArg("prokey"); ok {
		t.Fatal("bare prokey must carry no brigade")
	}

	if _, _, ok := parseProKeyArg("prokey_not-a-uuid"); ok {
		t.Fatal("garbage after prokey_ must carry no brigade")
	}
	if got, kind, ok := parseProKeyArg("prokey_" + ref + "_unlim"); !ok || kind != "unlim" || got.String() != ref {
		t.Fatalf("parseProKeyArg with kind: %v %q %v", got, kind, ok)
	}
	if _, kind, ok := parseProKeyArg("prokey_" + ref + "_gold"); !ok || kind != "" {
		t.Fatalf("unknown kind must be dropped, got %q %v", kind, ok)
	}

	msg := &tgbotapi.Message{MessageID: 1, Text: "/start prokey_" + ref, Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Offset: 0, Length: 6}}}
	if err := cmdStart(ctx, msg); err != nil {
		t.Fatalf("/start prokey_: %s", err)
	}

	h.wantStage(stageProKey, flowStageProKeyKind)

	if string(ctx.Session.Payload) != ref {
		t.Fatalf("payload = %q, want the brigade ref", ctx.Session.Payload)
	}

	if got := callbacks(h.tg.last().Markup); strings.Join(got, ",") != "pro_key_basic,pro_key_unlim,reset" {
		t.Fatalf("kind buttons = %v", got)
	}

	// a stray text re-shows the choice and keeps the brigade
	if err := stepProKeyOnMessage(ctx, h.text("hello")); err != nil {
		t.Fatalf("text in pro_key: %s", err)
	}

	h.wantStage(stageProKey, flowStageProKeyKind)

	if string(ctx.Session.Payload) != ref {
		t.Fatalf("payload after text = %q", ctx.Session.Payload)
	}

	if err := stepProKeyOnCallback(ctx, "pro_key_unlim"); err != nil {
		t.Fatalf("unlim: %s", err)
	}

	text := h.wantOutcome(flowStageProKeyIssued)
	if !strings.Contains(text, "Unlim") || !strings.Contains(text, "VPN_0_") || !strings.Contains(text, " 4") {
		t.Fatalf("issued text lacks the kind, the key name or the count: %q", text)
	}

	if got := callbacks(h.tg.last().Markup); strings.Join(got, ",") != "url:https://vpn.works,reset" {
		t.Fatalf("issued buttons = %v", got)
	}

	// /prokey without a link: the ministry takes the chat's only PRO brigade
	if err := cmdProKey(ctx, h.text("/prokey"), ""); err != nil {
		t.Fatalf("/prokey: %s", err)
	}

	h.wantStage(stageProKey, flowStageProKeyKind)

	if len(ctx.Session.Payload) != 0 {
		t.Fatalf("payload without a link = %q", ctx.Session.Payload)
	}
}

// TestProKeyOutcomeStages: every ministry status has a stage in both flows
// and the placeholders resolve.
func TestProKeyOutcomeStages(t *testing.T) {
	h := newProHarness(t, 1004, langEN)

	cases := map[string]string{
		proKeyStatusIssued: flowStageProKeyIssued, proKeyStatusIncluded: flowStageProKeyIssued,
		proKeyStatusNotPaid: flowStageProKeyNotPaid, proKeyStatusRateLimited: flowStageProKeyRateLimited,
		proKeyStatusDuplicate: flowStageProKeyRateLimited, proKeyStatusCapReached: flowStageProKeyCap,
		proKeyStatusNotOwner: flowStageProKeyNotOwner, proKeyStatusNotFound: flowStageProKeyNotOwner,
		proKeyStatusDeleted: flowStageProKeyNotOwner, proKeyStatusBadArgs: flowStageProKeyNotOwner,
		proKeyStatusNoBillingUser: flowStageProKeyNoBilling, proKeyStatusBillingMismatch: flowStageProKeyNoBilling,
		proKeyStatusPartnerError: flowStageProKeyFailed, proKeyStatusPartnerOff: flowStageProKeyFailed, "error": flowStageProKeyFailed,
	}

	for status, stage := range cases {
		if got := proKeyOutcomeStage(status); got != stage {
			t.Errorf("%s -> %s, want %s", status, got, stage)
		}

		for _, lang := range []string{langRU, langEN} {
			if h.stages[lang][stage] == "" {
				t.Errorf("flow %s has no stage %s", lang, stage)
			}
		}
	}

	until := time.Date(2026, 12, 19, 10, 5, 0, 0, time.UTC)
	answ := &proKeyAnswer{Code: 429, Status: proKeyStatusRateLimited, Until: until.Format(time.RFC3339), Kind: "basic"}

	vars := proKeyVars(answ, langEN)
	if vars["until"] != "December 19, 2026 10:05 UTC" || vars["kind"] != "Basic" || vars["code"] != "429" {
		t.Fatalf("vars: %v", vars)
	}

	text := applyProVars(h.stages[langEN][flowStageProKeyRateLimited], vars)
	if strings.Contains(text, "{{") || !strings.Contains(text, "December 19, 2026 10:05 UTC") {
		t.Fatalf("rate limited text: %q", text)
	}
}

// The second button of pro_start: a brand-new brigade born PRO. The FAKE
// ministry answers like procreate; the grants delivery is stubbed so the
// test does not sit through the real message pacing.
func TestProFlowNewBrigade(t *testing.T) {
	h := newProHarness(t, 1004, langRU)
	ctx := h.ctx

	var (
		mu     sync.Mutex
		grants *ministry.Answer
	)

	delivered := make(chan struct{}, 8)

	sendProNewGrants = func(_ *tgbotapi.BotAPI, wg *sync.WaitGroup, _ string, _ int64, _ string, opts *ministry.Answer, _ string, _ string) error {
		defer wg.Done()

		mu.Lock()
		grants = opts
		mu.Unlock()

		delivered <- struct{}{}

		return nil
	}
	t.Cleanup(func() { sendProNewGrants = SendBrigadierGrants; fakeProCreateOutcome = "" })

	if err := cmdGetPro(ctx, h.text("/getpro")); err != nil {
		t.Fatalf("/getpro: %s", err)
	}
	h.wantStage(stageProStart, flowStageProStart)

	if err := stepProStartOnCallback(ctx, "pro_new"); err != nil {
		t.Fatalf("start -> new: %s", err)
	}
	h.wantStage(stageProNew, flowStageProNew)

	if got := callbacks(h.tg.last().Markup); strings.Join(got, ",") != "pro_new_create,pro_start,reset" {
		t.Fatalf("pro_new buttons = %v", got)
	}

	// Text instead of a button shows the confirm screen again.
	if err := stepProNewOnMessage(ctx, h.text("да")); err != nil {
		t.Fatalf("text on pro_new: %s", err)
	}
	h.wantStage(stageProNew, flowStageProNew)

	if err := stepProNewOnCallback(ctx, "pro_new_create"); err != nil {
		t.Fatalf("create: %s", err)
	}
	text := h.wantOutcome(flowStageProNewDone)

	until := time.Now().UTC().AddDate(0, 0, 14).Format("02.01.2006")
	if !strings.Contains(text, "14 дней") || !strings.Contains(text, until) {
		t.Fatalf("welcome lacks the period: %q", text)
	}

	select {
	case <-delivered:
	case <-time.After(5 * time.Second):
		t.Fatal("grants were not delivered")
	}

	mu.Lock()
	defer mu.Unlock()

	if grants == nil || grants.Name == "" || grants.Mnemo == "" || grants.Configs.WireguardConfig == nil {
		t.Fatalf("grants = %+v", grants)
	}

	// Every refusal has its own stage and parks the session on pro_done,
	// from where «Попробовать ещё раз» leads back to the confirm screen.
	for status, stage := range map[string]string{
		proCreateStatusHasBrigade: flowStageProNewHasBrigade,
		proCreateStatusTrialUsed:  flowStageProNewTrialUsed,
		proCreateStatusNoSlots:    flowStageProNewNoSlots,
		proCreateStatusClosed:     flowStageProNewClosed,
		"weird":                   flowStageProNewFailed,
	} {
		if err := stepProDoneOnCallback(ctx, "pro_new"); err != nil {
			t.Fatalf("%s: done -> new: %s", status, err)
		}
		h.wantStage(stageProNew, flowStageProNew)

		fakeProCreateOutcome = status

		if err := stepProNewOnCallback(ctx, "pro_new_create"); err != nil {
			t.Fatalf("%s: create: %s", status, err)
		}
		h.wantOutcome(stage)
	}

	// has_brigade offers «I have a brigade» first.
	fakeProCreateOutcome = proCreateStatusHasBrigade
	if err := stepProDoneOnCallback(ctx, "pro_new"); err != nil {
		t.Fatalf("done -> new: %s", err)
	}
	if err := stepProNewOnCallback(ctx, "pro_new_create"); err != nil {
		t.Fatalf("create: %s", err)
	}
	if got := callbacks(h.tg.last().Markup); strings.Join(got, ",") != "pro_name,reset" {
		t.Fatalf("has_brigade buttons = %v", got)
	}
}
