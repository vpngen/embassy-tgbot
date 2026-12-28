package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	badger "github.com/dgraph-io/badger/v4"

	"github.com/vpngen/embassy-tgbot/logs"
)

const (
	dataKeyRotationDuration = 10 * 24 * time.Hour // 10 days
	defaultIndexCacheSize   = 100 << 20           // 100 Mb
)

func main() {
	cfg := configFromEnv()

	adminAPIKey = cfg.AdminAPIKey // set package-level key for admin-panel requests
	supportURLGlobal = cfg.SupportURL
	flowMainURLGlobal = cfg.FlowMainUrl
	telegramIDCover = cfg.TelegramIDCover
	freeBrigadesClosed = cfg.FreeBrigadesClosed

	SetSupportMessages(cfg.SupportURL) // i dont know howto do this more clearely
	SetVIPBotURL(cfg.VIPBotURL)

	// Load decision comments from admin-panel JSON for all languages.
	for _, lang := range []string{langRU, langEN} {
		if dc := flowDecisionComments(cfg.FlowDecisionsUrl, cfg.SupportURL, lang); dc != nil {
			LocalizedDecisionComments[lang] = dc
			fmt.Fprintf(os.Stderr, "[startup] Loaded %d decision comments for lang=%s\n", len(dc), lang)
			if lang == langRU {
				// Also use as the legacy DecisionComments fallback map.
				for k, v := range dc {
					DecisionComments[k] = v
				}
			}
		} else {
			fmt.Fprintf(os.Stderr, "[startup] WARNING: failed to load decision comments for lang=%s\n", lang)
		}
	}

	// set logs
	logs.SetLogLevel(int32(cfg.DebugLevel))

	// create a bot
	bot, err := createBot(cfg.Token)
	if err != nil {
		log.Panic(err)
	}

	// create a bot2
	bot2, err := createBot2(cfg.Token2)
	if err != nil {
		log.Panic(err)
	}

	dbopts := badger.DefaultOptions(cfg.DBDir).
		WithIndexCacheSize(defaultIndexCacheSize).
		WithEncryptionKey(cfg.DBKey).
		WithEncryptionKeyRotationDuration(dataKeyRotationDuration) // 10 days

	dbase, err := badger.Open(dbopts)
	if err != nil {
		log.Fatal(err)
	}

	defer dbase.Close()

	waitGroup := &sync.WaitGroup{}
	stop := make(chan struct{})

	// run the badger gc
	waitGroup.Add(1)

	go badgerGC(waitGroup, stop, dbase)

	// run the maintenance check
	if cfg.Maintenance != nil {
		fmt.Fprintf(os.Stderr, "[i] Maintenance check is enabled\n")

		waitGroup.Add(1)

		go checkMantenance(waitGroup, stop, bot2, cfg.ckChatID, cfg.Maintenance)
	}
	// run the bot
	waitGroup.Add(1)

	go runBot(waitGroup, stop, dbase, bot, cfg.UpdateTout, cfg.DebugLevel, cfg.Ministry, cfg.Maintenance, cfg.LabelStorage, cfg.SupportURL, cfg.FlowMainUrl, cfg.FlowDecisionsUrl, cfg.FlowVipUrl, cfg.FlowProUrl, cfg.MiniAppUrl, cfg.sessionSecret, cfg.queueSecret, cfg.BetaChatIDs, cfg.ProChatIDs, cfg.DefaultStartLabel, cfg.VIPCompMode)

	// run the bot2
	waitGroup.Add(1)

	go runBot2(waitGroup, stop, dbase, bot2, cfg.UpdateTout, cfg.DebugLevel, cfg.Maintenance)

	// run the QRun(2)
	waitGroup.Add(2)

	go ReceiptQueueLoop(waitGroup, dbase, stop, bot, bot2, cfg.ckChatID, cfg.Ministry, cfg.sessionSecret, cfg.queue2Secret, cfg.Maintenance, cfg.FlowMainUrl, cfg.FlowDecisionsUrl)
	go ReceiptQueueLoop2(waitGroup, dbase, stop, bot, bot2, cfg.ckChatID)

	// The ministry's shared queues (brigade message deliveries, pushes, VIP
	// pushes) are drained by exactly one bot instance per ministry; a partner
	// bot sets MINISTRY_SYNC_DISABLED=true and skips them.
	if cfg.MinistrySyncDisabled {
		fmt.Fprintf(os.Stderr, "[i] MINISTRY_SYNC_DISABLED: msg sync, push sync and vip push sync are off\n")
	} else {
		// run the msg sync
		waitGroup.Add(1)

		go msgSyncLoop(waitGroup, bot, stop, cfg.Ministry, cfg.FlowMainUrl)

		// run the push sync
		pushSrc := pushSources{
			flowMainUrl: cfg.FlowMainUrl,
			flowVipUrl:  cfg.FlowVipUrl,
			flowProUrl:  cfg.FlowProUrl,
			supportURL:  cfg.SupportURL,
		}

		waitGroup.Add(1)

		go pushSyncLoop(waitGroup, bot, stop, dbase, cfg.Ministry, pushSrc)

		// run the vip push sync
		waitGroup.Add(1)

		go pushVipSyncLoop(waitGroup, bot, stop, dbase, cfg.Ministry, pushSrc)
	}

	// run the stat sync
	waitGroup.Add(1)

	go statSyncLoop(waitGroup, stop, cfg.LabelStorage, cfg.Ministry)

	// catch exit signals
	kill := make(chan os.Signal, 1)
	signal.Notify(kill, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT)

	for range kill {
		logs.Criticln("[-] Main: Stop signal was received")
		// avoid message loosing
		bot.StopReceivingUpdates()
		time.Sleep(time.Second * time.Duration(cfg.UpdateTout))
		// stop!
		close(stop)
		// bye bye!
		break
	}

	// stop app
	waitGroup.Wait()
	logs.Criticln("[-] Main routine was finished")
}

func badgerGC(wg *sync.WaitGroup, stop <-chan struct{}, db *badger.DB) {
	defer wg.Done()

	timer := time.NewTimer(5 * time.Minute)

	defer timer.Stop()

	for {
		select {
		case <-timer.C:
		again:
			err := db.RunValueLogGC(0.5)
			if err == nil {
				goto again
			}

			timer.Reset(5 * time.Minute)
		case <-stop:
			return
		}
	}
}
