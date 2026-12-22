package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	tgbotapi "github.com/vpngen/embassy-tgbot/telegram-bot-api"
)

// flowStubWithDocument serves one flow, for every id and language: a push
// stage with a document, one without, one with a blank file.
func flowStubWithDocument(t *testing.T) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"pro","name":"PRO","stages":[`+
			`{"id":"push_pro_guide","message":"guide text","buttons":[{"label":"Close","action":"call","target":"close"}],"document":{"file":" BQACAgIAAxkDAAIguide "}},`+
			`{"id":"push_pro_card","message":"card text"},`+
			`{"id":"push_pro_blank","message":"blank text","document":{"file":"   "}}]}`)
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestFlowDocument(t *testing.T) {
	srv := flowStubWithDocument(t)
	url := srv.URL + "/api/flows/pro"

	if d := flowDocument(url, "push_pro_guide", langRU); d == nil || d.File != "BQACAgIAAxkDAAIguide" {
		t.Fatalf("guide: %+v", d)
	}

	for _, id := range []string{"push_pro_card", "push_pro_blank", "missing"} {
		if d := flowDocument(url, id, langRU); d != nil {
			t.Fatalf("%s: %+v", id, d)
		}
	}

	if d := flowDocument("http://127.0.0.1:1/api/flows/pro", "push_pro_guide", langRU); d != nil {
		t.Fatalf("unreachable panel: %+v", d)
	}
}

// The push renderer hands the stage's document on with the text and the keyboard.
func TestPushContentDocument(t *testing.T) {
	srv := flowStubWithDocument(t)
	src := pushSources{
		flowMainUrl: srv.URL + "/api/flows/main",
		flowVipUrl:  srv.URL + "/api/flows/vip",
		flowProUrl:  srv.URL + "/api/flows/pro",
		supportURL:  "https://t.me/support",
	}

	text, kb, doc := pushContent(src, &PushAnswer{EventType: "pro.guide", Lang: langRU, RequestID: uuid.New()})
	if text != "guide text" || kb == nil || doc == nil || doc.File != "BQACAgIAAxkDAAIguide" {
		t.Fatalf("guide: text %q kb %v doc %+v", text, kb != nil, doc)
	}

	text, _, doc = pushContent(src, &PushAnswer{EventType: "pro.card", Lang: langRU, RequestID: uuid.New()})
	if text != "card text" || doc != nil {
		t.Fatalf("card: text %q doc %+v", text, doc)
	}
}

func TestPushDocumentFile(t *testing.T) {
	documentFileIDs = sync.Map{}

	const url = "https://files.example.org/guide.pdf"

	if f, ok := pushDocumentFile(url).(tgbotapi.FileURL); !ok || string(f) != url {
		t.Fatalf("url first: %#v", pushDocumentFile(url))
	}

	if f, ok := pushDocumentFile("BQAC1").(tgbotapi.FileID); !ok || string(f) != "BQAC1" {
		t.Fatalf("file id: %#v", pushDocumentFile("BQAC1"))
	}

	rememberDocumentFileID(url, &tgbotapi.Message{Document: &tgbotapi.Document{FileID: "fid-1"}})
	if f, ok := pushDocumentFile(url).(tgbotapi.FileID); !ok || string(f) != "fid-1" {
		t.Fatalf("url remembered: %#v", pushDocumentFile(url))
	}

	// a file_id reference is never rewritten; nil and empty answers are ignored
	rememberDocumentFileID("BQAC1", &tgbotapi.Message{Document: &tgbotapi.Document{FileID: "other"}})
	rememberDocumentFileID(url, nil)
	rememberDocumentFileID(url, &tgbotapi.Message{})
	if f := pushDocumentFile("BQAC1").(tgbotapi.FileID); string(f) != "BQAC1" {
		t.Fatalf("file id rewritten: %s", f)
	}
	if f := pushDocumentFile(url).(tgbotapi.FileID); string(f) != "fid-1" {
		t.Fatalf("url forgotten: %s", f)
	}
}

func TestSendPushDocument(t *testing.T) {
	documentFileIDs = sync.Map{}

	tg := &tgStub{}
	srv := httptest.NewServer(http.HandlerFunc(tg.handler))
	t.Cleanup(srv.Close)

	bot, err := tgbotapi.NewBotAPIWithAPIEndpoint("token", srv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatalf("stub bot: %s", err)
	}

	kb := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonURL("Open", "https://example.org")))
	doc := &flowRuntimeDocument{File: "https://files.example.org/guide.pdf"}

	// short text: one message, the file by URL with the text as caption and the keyboard
	if _, err := sendPush(bot, 42, "short text", &kb, doc, "t1"); err != nil {
		t.Fatalf("short: %s", err)
	}

	sent := tg.all()
	if len(sent) != 1 || sent[0].Method != "sendDocument" || sent[0].File != doc.File || sent[0].Text != "short text" || len(sent[0].Markup.InlineKeyboard) != 1 {
		t.Fatalf("short: %+v", sent)
	}

	// the next send reuses the file_id Telegram answered with
	if _, err := sendPush(bot, 42, "again", nil, doc, "t2"); err != nil {
		t.Fatalf("again: %s", err)
	}

	if last := tg.last(); last.Method != "sendDocument" || last.File != "stub-file-id" || len(last.Markup.InlineKeyboard) != 0 {
		t.Fatalf("again: %+v", last)
	}

	// a text over the caption limit: the text with the keyboard first, the file after it
	long := strings.Repeat("я", telegramCaptionLimit+1)
	before := tg.count()

	if _, err := sendPush(bot, 42, long, &kb, doc, "t3"); err != nil {
		t.Fatalf("long: %s", err)
	}

	sent = tg.all()[before:]
	if len(sent) != 2 || sent[0].Method != "sendMessage" || sent[0].Text != long || len(sent[0].Markup.InlineKeyboard) != 1 ||
		sent[1].Method != "sendDocument" || sent[1].Text != "" || len(sent[1].Markup.InlineKeyboard) != 0 {
		t.Fatalf("long: %+v", sent)
	}

	// a file Telegram refuses: the text goes out alone, the push counts as sent
	before = tg.count()

	if _, err := sendPush(bot, 42, "fallback text", &kb, &flowRuntimeDocument{File: "bad-file-id"}, "t4"); err != nil {
		t.Fatalf("fallback: %s", err)
	}

	sent = tg.all()[before:]
	if len(sent) != 1 || sent[0].Method != "sendMessage" || sent[0].Text != "fallback text" || len(sent[0].Markup.InlineKeyboard) != 1 {
		t.Fatalf("fallback: %+v", sent)
	}

	// no document: the plain push as before
	before = tg.count()

	if _, err := sendPush(bot, 42, "plain", &kb, nil, "t5"); err != nil {
		t.Fatalf("plain: %s", err)
	}

	if sent = tg.all()[before:]; len(sent) != 1 || sent[0].Method != "sendMessage" {
		t.Fatalf("plain: %+v", sent)
	}
}
