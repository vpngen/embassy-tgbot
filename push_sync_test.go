package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestPushAnswerVarsJSON(t *testing.T) {
	var push PushAnswer
	if err := json.Unmarshal([]byte(`{"telegram_id":1,"request_id":"9bfcc13f-86ca-4488-901e-2f49524ff009","event_type":"pro.card","lang":"ru","vars":{"card_url":"https://t.me/x?start=g_1"}}`), &push); err != nil {
		t.Fatal(err)
	}

	if push.Vars["card_url"] != "https://t.me/x?start=g_1" {
		t.Fatalf("vars = %v", push.Vars)
	}

	// readpush without the column (older build) still decodes
	if err := json.Unmarshal([]byte(`{"telegram_id":1,"request_id":"9bfcc13f-86ca-4488-901e-2f49524ff009","event_type":"pro.guide","lang":"ru"}`), &push); err != nil {
		t.Fatal(err)
	}
}

func TestExpandVars(t *testing.T) {
	got := expandVars("a {{x}} b {{y}} {{x}}", map[string]string{"x": "1", "y": "2"})
	if got != "a 1 b 2 1" {
		t.Fatal(got)
	}

	if expandVars("plain", nil) != "plain" {
		t.Fatal("nil vars")
	}
}

// The pro.card push: text and the URL button come from the PRO flow with the
// link from the push variables; the brigade reference stays available.
func TestPushContentCard(t *testing.T) {
	admin := adminStub(t)
	t.Cleanup(admin.Close)

	src := pushSources{
		flowMainUrl: admin.URL + "/api/flows/main",
		flowVipUrl:  admin.URL + "/api/flows/vip",
		flowProUrl:  admin.URL + "/api/flows/pro",
		supportURL:  "https://t.me/support",
	}

	const link = "https://t.me/DevCardBot3?start=g_test"

	for _, lang := range []string{"ru", "en"} {
		push := &PushAnswer{EventType: "pro.card", Lang: lang, RequestID: uuid.New(), Vars: map[string]string{"card_url": link}}

		text, kb, _ := pushContent(src, push)
		if text == "" || strings.Contains(text, "{{") {
			t.Fatalf("%s: text %q", lang, text)
		}

		if kb == nil || len(kb.InlineKeyboard) == 0 {
			t.Fatalf("%s: no keyboard", lang)
		}

		var found bool
		for _, row := range kb.InlineKeyboard {
			for _, b := range row {
				if b.URL != nil && *b.URL == link {
					found = true
				}
				if b.URL != nil && strings.Contains(*b.URL, "{{") {
					t.Fatalf("%s: unexpanded button %q", lang, *b.URL)
				}
			}
		}

		if !found {
			t.Fatalf("%s: no button with the card link", lang)
		}
	}

	// a push variable may not shadow the brigade reference
	push := &PushAnswer{EventType: "pro.card", Lang: "ru", RequestID: uuid.New(), Vars: map[string]string{"brigade_ref": "x", "card_url": link}}
	if vars := pushVars(push); vars["brigade_ref"] != push.RequestID.String() {
		t.Fatalf("brigade_ref = %q", vars["brigade_ref"])
	}
}

// The payment links are per user: the pay buttons of vip_get_urls and the
// links in the VIP lifecycle pushes carry the chat id as telegram_user_id.
func TestPayLinksCarryTelegramID(t *testing.T) {
	admin := adminStub(t)
	t.Cleanup(admin.Close)

	const chatID int64 = 5822483075
	billingUser := uuid.New()

	for _, lang := range []string{"ru", "en"} {
		kb, ok := flowKeyboard(admin.URL+"/api/flows/vip", "vip_get_urls", "https://t.me/support", lang, payLinkVars(chatID, billingUser))
		if !ok {
			t.Fatalf("%s: no vip_get_urls keyboard", lang)
		}

		var links int
		for _, row := range kb.InlineKeyboard {
			for _, b := range row {
				if b.URL == nil {
					continue
				}
				links++
				if strings.Contains(*b.URL, "{{") || !strings.Contains(*b.URL, "telegram_user_id=5822483075") {
					t.Fatalf("%s: pay button %q", lang, *b.URL)
				}
			}
		}

		if links != 2 {
			t.Fatalf("%s: %d pay buttons", lang, links)
		}
	}

	// lifecycle pushes: the flat ministry map, links inline in the text
	src := pushSources{
		flowMainUrl: admin.URL + "/api/flows/main",
		flowVipUrl:  admin.URL + "/api/flows/vip",
		flowProUrl:  admin.URL + "/api/flows/pro",
		supportURL:  "https://t.me/support",
	}

	for _, ev := range []string{"vip.subscription_expired", "vip.buy_vip_key"} {
		if pushFlowKey(ev) == "" {
			t.Fatalf("%s: no flow key", ev)
		}

		push := &PushAnswer{EventType: ev, Lang: "ru", RequestID: uuid.New(), TelegramID: chatID ^ telegramIDCover}

		text, _, _ := pushContent(src, push)
		if text == "" || strings.Contains(text, "{{") || !strings.Contains(text, "telegram_user_id=5822483075") {
			t.Fatalf("%s: text %q", ev, text)
		}
	}

	// a push variable may not shadow the chat id
	push := &PushAnswer{EventType: "pro.card", Lang: "ru", RequestID: uuid.New(), TelegramID: chatID ^ telegramIDCover, Vars: map[string]string{"telegram_id": "x"}}
	if vars := pushVars(push); vars["telegram_id"] != "5822483075" {
		t.Fatalf("telegram_id = %q", vars["telegram_id"])
	}
}
