package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/vpngen/keydesk/keydesk"
	"github.com/vpngen/ministry"
)

// Outcomes of the ministry `procreate` verb (field "status" of its JSON
// answer): a brand-new brigade born PRO for this chat. Success is code 201
// with status "success", the createbrigade shape (configs, name, six words,
// person) plus a "pro" object (brigade id, state, until, days).
const (
	proCreateStatusClosed     = "closed"      // 423: new PRO brigades switched off
	proCreateStatusTrialUsed  = "trial_used"  // 422: this Telegram id already ran a PRO trial
	proCreateStatusHasBrigade = "has_brigade" // 409: this chat owns a live brigade, add PRO to it instead
	proCreateStatusNoSlots    = "no_slots"    // 507: the PRO servers are at the floor
	proCreateStatusDenied     = "denied"      // 403: bad partner token
)

// proCreateAnswer is the JSON the ministry `procreate` verb prints (chunked):
//
//	procreate -ch -j -tgid <covered telegram id> -lang <ru|en> -l <label> -lt <unix> -lu <uuid> <token>
//	{"code":201,"status":"success","configs":{...},"name":"...","mnemo.omitempty":"...","person":{...},
//	 "pro":{"brigade_id":"<obfuscated uuid>","state":"trial","until":"2027-01-05T10:00:00Z","days":14}}
//
// Errors carry code, status and message only (has_brigade also the owned
// brigade in pro.brigade_id).
type proCreateAnswer struct {
	ministry.Answer
	Pro *proTrialAnswer `json:"pro,omitempty"`
}

// fakeProCreateOutcome - test hook: a non-empty status makes the FAKE
// ministry answer that error instead of creating a brigade.
var fakeProCreateOutcome string

// RequestProCreate asks the ministry for a brand-new PRO brigade owned by
// chatID, with the session's start label for attribution. The ministry
// enforces the rules (one per Telegram id, no second brigade for a chat
// that has one, the free-slot floor of the PRO servers); the bot renders
// the outcome. Transport and ministry failures come back as an error.
func RequestProCreate(dept MinistryOpts, chatID int64, lang string, label SessionLabel) (*proCreateAnswer, error) {
	if lang == "" {
		lang = langRU
	}

	if dept.fake || dept.proFake {
		return fakeProCreate(chatID)
	}

	if label.Label == "" {
		label.Label = LabdelUnknown
	}

	telegramID := chatID ^ telegramIDCover

	flags := fmt.Sprintf("procreate -ch -j -tgid %d -lang %s -l %s -lt %d -lu %s", telegramID, lang, label.Label, label.Time.Unix(), label.ID.String())
	cmd := flags + " " + dept.token
	// The log line keeps the verb and flags but not the partner token.
	logCmd := flags + " <token>"

	payload, err := runMinistryVerb(dept, cmd, logCmd, "tgembass-procreate")
	if err != nil {
		return nil, err
	}

	answ := &proCreateAnswer{}
	if err := json.Unmarshal(payload, answ); err != nil {
		fmt.Fprintf(os.Stderr, "*** procreate payload raw: %q\n", payload)

		return nil, fmt.Errorf("procreate json unmarshal: %w", err)
	}

	if answ.Status == "" {
		return nil, fmt.Errorf("procreate: code %d without status: %s", answ.Code, answ.Message)
	}

	if answ.Code == http.StatusCreated && (answ.Status != keydesk.AnswerStatusSuccess || answ.Pro == nil) {
		return nil, fmt.Errorf("procreate: code 201 with status %q and pro %v", answ.Status, answ.Pro != nil)
	}

	return answ, nil
}

// fakeProCreate is the SSHKEY_PATH=FAKE / PRO_TRIAL_FAKE stand-in: a
// generated brigade (as the free flow's fake grants) with a 14-day trial, or
// the error status set in fakeProCreateOutcome.
func fakeProCreate(chatID int64) (*proCreateAnswer, error) {
	fmt.Fprintf(os.Stderr, "FAKE procreate for %d\n", chatID)

	if fakeProCreateOutcome != "" {
		answ := &proCreateAnswer{}
		answ.Status = fakeProCreateOutcome
		answ.Message = "fake"

		switch fakeProCreateOutcome {
		case proCreateStatusClosed:
			answ.Code = http.StatusLocked
		case proCreateStatusTrialUsed:
			answ.Code = http.StatusUnprocessableEntity
		case proCreateStatusHasBrigade:
			answ.Code = http.StatusConflict
			answ.Pro = &proTrialAnswer{BrigadeID: "00000000-0000-4000-8000-000000000001"}
		case proCreateStatusNoSlots:
			answ.Code = http.StatusInsufficientStorage
		default:
			answ.Code = http.StatusInternalServerError
		}

		return answ, nil
	}

	grants, err := genGrantsV2()
	if err != nil {
		return nil, fmt.Errorf("fake grants: %w", err)
	}

	grants.Code = http.StatusCreated
	grants.Desc = http.StatusText(http.StatusCreated)
	grants.Status = keydesk.AnswerStatusSuccess

	now := time.Now().UTC()

	return &proCreateAnswer{
		Answer: *grants,
		Pro: &proTrialAnswer{Code: http.StatusCreated, Status: proStatusTrial, State: proStatusTrial, Days: 14,
			BrigadeID: "00000000-0000-4000-8000-000000000003", Until: now.AddDate(0, 0, 14).Format(time.RFC3339)},
	}, nil
}
