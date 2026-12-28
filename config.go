package main

import (
	"crypto/sha256"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/vpngen/embassy-tgbot/logs"
	"golang.org/x/crypto/pbkdf2"
	"golang.org/x/crypto/ssh"
)

const (
	// DefaultUpdateTimeout - default messages updates timeout.
	DefaultUpdateTimeout = 3
	// DefaultSalt - salt.
	DefaultSalt = "we4;6prSfm_k+Gn"
	// DefaultIterations - KDF iters.
	DefaultIterations = 4096
	// DefaultKeyLen - default key len.
	DefaultKeyLen = 32
)

// MinistryOpts - opts to ministry conn
type MinistryOpts struct {
	sshConfig *ssh.ClientConfig
	controlIP string
	token     string
	fake      bool
	// proFake - PRO_TRIAL_FAKE=true: only the protrial verb is answered by the
	// local stub (outcome by a keyword in the brigadier name); every other
	// ministry call stays real. For testing /getpro on prod before the
	// ministry verb exists.
	proFake bool
}

// Config - config.
type Config struct {
	Token              string
	Token2             string
	UpdateTout         int
	DebugLevel         int
	BotDebug           bool
	DBDir              string
	DBKey              []byte
	SupportURL         string
	VIPBotURL          string
	BotAdminServiceUrl string
	AdminAPIKey        string
	FlowMainUrl        string
	FlowDecisionsUrl   string
	FlowVipUrl         string
	FlowProUrl         string
	MiniAppUrl         string
	ckChatID           int64
	Ministry           MinistryOpts
	Maintenance        *Maintenance
	LabelStorage       *LabelStorage
	sessionSecret      []byte
	queueSecret        []byte
	queue2Secret       []byte
	BetaChatIDs        map[int64]bool
	// ProChatIDs - PRO_CHAT_IDS=<id,id>: when set, /getpro, /start getpro and
	// the pro_start button work only for these chats; everyone else sees no
	// such command. Empty = open to all.
	ProChatIDs map[int64]bool
	// FreeBrigadesClosed - FREE_BRIGADES_CLOSED=true: no new free brigades
	// (quiz, receipts, createbrigade). Restore and VIP are unaffected.
	FreeBrigadesClosed bool
	TelegramIDCover    int64
	// DefaultStartLabel - DEFAULT_START_LABEL=<label>: the start label used
	// when /start comes without a deep-link argument. A partner bot (the
	// Kyrgyzstan one) sets it so every brigade it creates carries its mark
	// (the ministry sees "1_<label>" after the quiz prefix) and passes the
	// FREE_REGS_OPEN_LABELS gate while free registration is closed elsewhere.
	DefaultStartLabel string
	// MinistrySyncDisabled - MINISTRY_SYNC_DISABLED=true: this instance does
	// not drain the ministry's shared queues (readpush pushes, VIP pushes,
	// brigade message deliveries). Exactly one bot per ministry may run them;
	// a partner bot sharing the ministry (the Kyrgyzstan one) must set it,
	// otherwise it sends the main bot's pushes from its own token.
	MinistrySyncDisabled bool
	// VIPCompMode - VIP_COMP_MODE=true (demo / partner bots): after the
	// brigade is identified by name + six words and reserved at the ministry,
	// the bot does not show the payment screen; it answers with the
	// vip_welcome stage and lets the ministry comp the VIP (ckvip with the
	// chat in MOCK_TELEGRAM_IDS switches it on within a minute).
	VIPCompMode bool
}

// configFromEnv - fill config from environment vars.
func configFromEnv() Config {
	var (
		debug bool
		ls    *LabelStorage
	)

	token := os.Getenv("EMBASSY_TOKEN")               // Telegram token
	token2 := os.Getenv("CHECKBOT_TOKEN")             // Telegram token 2
	updateTout := os.Getenv("EMBASSY_UPDATE_TIMEOUT") // DefaultUpdateTimeout = 3
	debugLevel := os.Getenv("EMBASSY_DEBUG")          // number now, 0 is silent
	botDebug := os.Getenv("BOT_DEBUG")                // st now, is debug
	dbDir := os.Getenv("EMBASSY_BADGER_DIR")          // Database dir, default db
	dbKey := os.Getenv("EMBASSY_BADGER_KEY")
	supportURL := os.Getenv("SUPPORT_URL")
	vipBotURL := os.Getenv("VIP_BOT_URL")
	botAdminServiceUrl := os.Getenv("BOT_ADMIN_SERVICE_URL")
	adminApiKey := os.Getenv("ADMIN_API_KEY")
	flowMainUrlSuffix := os.Getenv("FLOW_MAIN_URL")
	flowDecisionsUrlSuffix := os.Getenv("FLOW_DECISIONS_URL")
	flowVipUrlSuffix := os.Getenv("FLOW_VIP_URL")
	flowProUrlSuffix := os.Getenv("FLOW_PRO_URL")
	miniAppUrl := os.Getenv("MINIAPP_URL")
	ckChat := os.Getenv("CHECK_BILL_CHAT")
	ministryIP := os.Getenv("MINISTRY_IP")
	ministryToken := os.Getenv("MINISTRY_TOKEN")
	sshKeyPath := os.Getenv("SSHKEY_PATH")
	labelFilename := os.Getenv("LABEL_FILENAME")
	maintenanceStateFilesDir := os.Getenv("MAINTENANCE_STATE_FILES_DIR")

	sessionSecret := os.Getenv("SESSION_SECRET")
	queueSecret := os.Getenv("QUEUE_SECRET")
	betaChatIDsRaw := os.Getenv("BETA_CHAT_IDS")
	telegramIDCoverRaw := os.Getenv("TELEGRAM_ID_COVER")       // int64 XOR mask for chat ids sent to the ministry
	freeBrigadesClosedRaw := os.Getenv("FREE_BRIGADES_CLOSED") // "true" closes free brigade creation
	proTrialFakeRaw := os.Getenv("PRO_TRIAL_FAKE")             // "true" stubs the protrial verb only
	proChatIDsRaw := os.Getenv("PRO_CHAT_IDS")                 // comma-separated chat ids allowed to use /getpro
	defaultStartLabel := onlyBase64Symbols.ReplaceAllString(os.Getenv("DEFAULT_START_LABEL"), "")
	ministrySyncDisabledRaw := os.Getenv("MINISTRY_SYNC_DISABLED") // "true": no readpush / VIP push / msg sync loops
	vipCompModeRaw := os.Getenv("VIP_COMP_MODE")                   // "true": no pay screen after the VIP identification

	if sessionSecret == "" {
		log.Fatal("NO SESSION SECRET")
	}

	// No default on purpose: a wrong or zero cover would not fail loudly, it
	// would deliver every ministry push and VIP message to the wrong chat.
	if telegramIDCoverRaw == "" {
		log.Fatal("NO TELEGRAM ID COVER")
	}

	telegramIDCoverValue, err := strconv.ParseInt(strings.TrimSpace(telegramIDCoverRaw), 10, 64)
	if err != nil || telegramIDCoverValue == 0 {
		log.Fatalf("BAD TELEGRAM ID COVER: %q\n", telegramIDCoverRaw)
	}

	if queueSecret == "" {
		log.Fatal("NO QUEUE SECRET")
	}

	if dbKey == "" {
		log.Panic("NO ENCRYPTION KEY")
	}

	sshFake := false
	sshconf, err := createSSHConfig(sshKeyPath)
	if err != nil {
		if sshKeyPath != "FAKE" {
			log.Fatalf("NO SSH KEY: %s\n", err)
		}

		sshFake = true
	}

	if supportURL == "" {
		supportURL = DefaultSupportURLText
	}

	if botAdminServiceUrl == "" {
		botAdminServiceUrl = "http://localhost:8080"
	}

	if flowMainUrlSuffix == "" {
		flowMainUrlSuffix = "/api/flows/main"
	}

	if flowDecisionsUrlSuffix == "" {
		flowDecisionsUrlSuffix = "/api/decisions"
	}

	if flowVipUrlSuffix == "" {
		flowVipUrlSuffix = "/api/flows/vip"
	}

	if flowProUrlSuffix == "" {
		flowProUrlSuffix = "/api/flows/pro"
	}

	flowMainUrl := botAdminServiceUrl + flowMainUrlSuffix
	flowDecisionsUrl := botAdminServiceUrl + flowDecisionsUrlSuffix
	flowVipUrl := botAdminServiceUrl + flowVipUrlSuffix
	flowProUrl := botAdminServiceUrl + flowProUrlSuffix

	tout, _ := strconv.Atoi(updateTout)
	if tout <= 0 {
		tout = DefaultUpdateTimeout
	}

	dbg, _ := strconv.Atoi(debugLevel)
	if dbg > int(logs.LevelDebug) {
		dbg = int(logs.LevelDebug)
	}

	if botDebug != "0" && botDebug != "" {
		debug = true
	}

	ckChatID, _ := strconv.ParseInt(ckChat, 10, 64)

	betaChatIDs := parseChatIDs(betaChatIDsRaw)
	proChatIDs := parseChatIDs(proChatIDsRaw)

	ls, err = NewLabelStorage(labelFilename)
	if err != nil {
		log.Panic(err)
	}

	return Config{
		Token:              token,
		Token2:             token2,
		UpdateTout:         tout,
		DebugLevel:         dbg,
		BotDebug:           debug,
		DBDir:              dbDir,
		DBKey:              genKeyFromEnv(dbKey, DefaultIterations, DefaultKeyLen),
		SupportURL:         supportURL,
		VIPBotURL:          vipBotURL,
		BotAdminServiceUrl: botAdminServiceUrl,
		AdminAPIKey:        adminApiKey,
		FlowMainUrl:        flowMainUrl,
		FlowDecisionsUrl:   flowDecisionsUrl,
		FlowVipUrl:         flowVipUrl,
		FlowProUrl:         flowProUrl,
		MiniAppUrl:         miniAppUrl,
		ckChatID:           ckChatID,
		Ministry: MinistryOpts{
			controlIP: ministryIP,
			sshConfig: sshconf,
			token:     ministryToken,
			fake:      sshFake,
			proFake:   strings.TrimSpace(proTrialFakeRaw) == "true",
		},
		LabelStorage: ls,

		Maintenance: NewMantenance(maintenanceStateFilesDir),

		sessionSecret:   genKeyFromEnv(sessionSecret, DefaultIterations, DefaultKeyLen),
		queueSecret:     genKeyFromEnv(queueSecret, DefaultIterations, DefaultKeyLen),
		BetaChatIDs:     betaChatIDs,
		ProChatIDs:      proChatIDs,
		TelegramIDCover: telegramIDCoverValue,

		FreeBrigadesClosed: strings.TrimSpace(freeBrigadesClosedRaw) == "true",
		DefaultStartLabel:  defaultStartLabel,

		MinistrySyncDisabled: strings.TrimSpace(ministrySyncDisabledRaw) == "true",
		VIPCompMode:          strings.TrimSpace(vipCompModeRaw) == "true",
	}
}

// parseChatIDs - "id,id,..." -> set; nil when the variable is empty, so a
// nil map means "no restriction".
func parseChatIDs(raw string) map[int64]bool {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	ids := make(map[int64]bool)
	for _, part := range strings.Split(raw, ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
			ids[id] = true
		}
	}

	return ids
}

func genKeyFromEnv(key string, iter, sz int) []byte {
	parts := strings.Split(key, ":")
	switch len(parts) {
	case 1:
		return pbkdf2.Key(
			[]byte(key),
			[]byte(DefaultSalt),
			iter,
			sz,
			sha256.New,
		)
	case 2:
		return pbkdf2.Key(
			[]byte(parts[1]),
			[]byte(parts[0]),
			iter,
			sz,
			sha256.New,
		)
	default:
		return pbkdf2.Key(
			[]byte(strings.TrimPrefix(key, parts[0]+":")),
			[]byte(parts[0]),
			iter,
			sz,
			sha256.New,
		)
	}
}
