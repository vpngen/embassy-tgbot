package main

import (
	"fmt"
	"sync"

	"github.com/dgraph-io/badger/v4"
	tgbotapi "github.com/vpngen/embassy-tgbot/telegram-bot-api"

	"github.com/vpngen/embassy-tgbot/logs"
)

func createBot(token string) (*tgbotapi.BotAPI, error) {
	bot, err := tgbotapi.NewBotAPI(token)
	if err != nil {
		return nil, fmt.Errorf("create bot: %w", err)
	}

	// bot.Debug = debug

	logs.Criticf("[i] Authorized on account %s\n", bot.Self.UserName)

	return bot, nil
}

func runBot(
	waitGroup *sync.WaitGroup,
	stop <-chan struct{},
	dbase *badger.DB,
	bot *tgbotapi.BotAPI,
	updateTout,
	debugLevel int,
	ministry MinistryOpts,
	maintenance *Maintenance,
	labelStorage *LabelStorage,
	supportURL string,
	flowMainUrl string,
	flowDecisionsUrl string,
	flowVipUrl string,
	flowProUrl string,
	miniAppUrl string,
	sessionSecret []byte,
	queueSecret []byte,
	betaChatIDs map[int64]bool,
	proChatIDs map[int64]bool,
	defaultStartLabel string,
	vipCompMode bool,
) {
	defer waitGroup.Done()

	opts := handlerOpts{
		wg:               waitGroup,
		db:               dbase,
		bot:              bot,
		cw:               NewChatsWins(),
		debug:            debugLevel,
		ls:               labelStorage,
		mnt:              maintenance,
		supportURL:       supportURL,
		flowMainUrl:      flowMainUrl,
		flowDecisionsUrl: flowDecisionsUrl,
		flowVipUrl:       flowVipUrl,
		flowProUrl:       flowProUrl,
		miniAppUrl:       miniAppUrl,

		sessionSecret: sessionSecret,
		queueSecret:   queueSecret,
		betaChatIDs:   betaChatIDs,
		proChatIDs:    proChatIDs,

		defaultStartLabel: defaultStartLabel,
		vipCompMode:       vipCompMode,
	}

	u := tgbotapi.NewUpdate(0)
	u.Timeout = updateTout
	u.AllowedUpdates = []string{"message", "callback_query", "message_reaction"}

	updates := bot.GetUpdatesChan(u)

	for {
		select {
		case update := <-updates:
			switch {
			case update.MessageReaction != nil:
				if update.MessageReaction.User == nil {
					logs.Debugf("[i] Reactions with annonimous: ChatID: %d MessageID: %d\n", update.MessageReaction.Chat.ID, update.MessageReaction.MessageID)

					break
				}

				if update.MessageReaction.Chat.Type == "private" {
					logs.Debugf("[i] Reactions: User: %s ChatID: %d MessageID: %d\n", update.MessageReaction.User.UserName, update.MessageReaction.Chat.ID, update.MessageReaction.MessageID)

					waitGroup.Add(1)

					go DispatchReaction(opts, update)

					break
				}
			case update.Message != nil: // If we got a message
				if update.Message.Chat.Type == "private" {
					logs.Debugf("[i] User: %s Message: %s\n", update.Message.From.UserName, update.Message.Text)

					waitGroup.Add(1)

					go DispatchMessage(opts, update, ministry)

					break
				}

				msg := tgbotapi.NewMessage(update.Message.Chat.ID, InfoGroupsNotAllowedMessage)
				msg.ReplyToMessageID = update.Message.MessageID

				if _, err := bot.Send(msg); err != nil {
					logs.Debugf("[!] send: %s\n", err)
				}
			case update.CallbackQuery != nil:
				// Respond to the callback query, telling Telegram to show the user
				// a message with the data received.
				callback := tgbotapi.NewCallback(update.CallbackQuery.ID, update.CallbackQuery.Data)
				if _, err := bot.Request(callback); err != nil {
					logs.Debugf("[!] callback: %s\n", err)
				}

				waitGroup.Add(1)

				go DispatchCallback(opts, update, ministry)
			}
		case <-stop:
			logs.Infoln("[-] Run: Stop signal was received")

			return
		}
	}
}
