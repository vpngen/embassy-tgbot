package main

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/vpngen/embassy-tgbot/logs"
	tgbotapi "github.com/vpngen/embassy-tgbot/telegram-bot-api"
)

// telegramCaptionLimit is Telegram's cap on a media caption, in characters.
const telegramCaptionLimit = 1024

// documentFileIDs remembers, per URL, the file_id Telegram answered with on
// the first send, so a URL document is fetched by Telegram once and reused
// afterwards like an upload. Lost on restart, which only costs one fetch.
var documentFileIDs sync.Map

// pushDocumentFile turns the stage's file reference into what sendDocument
// takes: a remembered file_id, else the URL itself, else the value as a file_id.
func pushDocumentFile(file string) tgbotapi.RequestFileData {
	if id, ok := documentFileIDs.Load(file); ok {
		return tgbotapi.FileID(id.(string))
	}

	if isDocumentURL(file) {
		return tgbotapi.FileURL(file)
	}

	return tgbotapi.FileID(file)
}

func isDocumentURL(file string) bool {
	return strings.HasPrefix(file, "https://") || strings.HasPrefix(file, "http://")
}

// rememberDocumentFileID keeps the file_id of a document sent by URL.
func rememberDocumentFileID(file string, msg *tgbotapi.Message) {
	if msg == nil || msg.Document == nil || msg.Document.FileID == "" || !isDocumentURL(file) {
		return
	}

	documentFileIDs.Store(file, msg.Document.FileID)
}

// sendPushDocument sends a push that carries a file. When the text fits a
// caption it is one message: the file, the text as its caption and the
// keyboard. A longer text goes out first as a plain push and the file
// follows it. A file that Telegram refuses (wrong file_id, unreachable URL)
// must not hold the push back: the error is logged and the text goes out
// alone, as it would without the document. A block or a rate limit is
// returned to the loop as before, it handles both.
func sendPushDocument(bot *tgbotapi.BotAPI, chatID int64, text string, kb *tgbotapi.InlineKeyboardMarkup, doc *flowRuntimeDocument, ecode string) (*tgbotapi.Message, error) {
	if utf8.RuneCountInString(text) > telegramCaptionLimit {
		msg, err := sendPushText(bot, chatID, text, kb, ecode)
		if err != nil {
			return nil, err
		}

		if _, err := sendDocument(bot, chatID, "", nil, doc, ecode); err != nil {
			logs.Errf("[!:%s] push document %q after the text: %s\n", ecode, doc.File, err)
		}

		return msg, nil
	}

	msg, err := sendDocument(bot, chatID, text, kb, doc, ecode)
	if err == nil {
		return msg, nil
	}

	if IsForbiddenError(err) {
		return nil, err
	}

	if ok, _ := IsRateLimitedError(err); ok {
		return nil, err
	}

	logs.Errf("[!:%s] push document %q: %s, sending the text alone\n", ecode, doc.File, err)

	return sendPushText(bot, chatID, text, kb, ecode)
}

// sendDocument sends one Telegram document, with a caption and a keyboard
// when given, and remembers the file_id of a URL document.
func sendDocument(bot *tgbotapi.BotAPI, chatID int64, caption string, kb *tgbotapi.InlineKeyboardMarkup, doc *flowRuntimeDocument, ecode string) (*tgbotapi.Message, error) {
	logs.Debugf("[!:%s] send push document\n", ecode)

	cfg := tgbotapi.NewDocument(chatID, pushDocumentFile(doc.File))
	if caption != "" {
		cfg.Caption = caption
		cfg.ParseMode = tgbotapi.ModeMarkdown
	}

	if kb != nil && len(kb.InlineKeyboard) > 0 {
		cfg.ReplyMarkup = *kb
	}

	msg, err := bot.Send(cfg)
	if err != nil {
		return nil, err
	}

	rememberDocumentFileID(doc.File, &msg)

	return &msg, nil
}
