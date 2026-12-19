package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// Outcomes of the ministry `prokey` verb (field "status" of its JSON answer).
const (
	proKeyStatusIssued          = "issued"            // 200: an extra key was created
	proKeyStatusIncluded        = "included"          // 200: the included set is complete
	proKeyStatusBadArgs         = "bad_args"          // 400
	proKeyStatusNotOwner        = "not_owner"         // 403: the chat has no PRO brigade / not this one
	proKeyStatusNotFound        = "not_found"         // 404
	proKeyStatusNotPaid         = "not_paid"          // 409: extra keys need paid PRO
	proKeyStatusDuplicate       = "duplicate_request" // 409
	proKeyStatusDeleted         = "deleted"           // 410
	proKeyStatusNoBillingUser   = "no_billing_user"   // 422
	proKeyStatusBillingMismatch = "billing_mismatch"  // 422
	proKeyStatusCapReached      = "cap_reached"       // 423
	proKeyStatusRateLimited     = "rate_limited"      // 429
	proKeyStatusPartnerError    = "partner_error"     // 502
	proKeyStatusPartnerOff      = "partner_off"       // 503
)

// proKeyAnswer is the JSON the ministry `prokey` verb prints (chunked):
//
//	prokey -ch -j -tgid <covered id> -tg <chat id> -bid <obfuscated brigade id> -kind basic -request <uuid>
//	{"code":200,"status":"issued","brigade_id":"<obfuscated uuid>","kind":"basic",
//	 "key_name":"VPN_12_1797609161","stored":true,"active":4}
//	prokey -ch -j -tgid <covered id> -tg <chat id> -bid <obfuscated brigade id> -included
//	{"code":200,"status":"included","brigade_id":"...","kind":"basic","issued":3,"had":0,"active":3}
type proKeyAnswer struct {
	Code      int    `json:"code"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	BrigadeID string `json:"brigade_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	KeyName   string `json:"key_name,omitempty"`
	Stored    bool   `json:"stored,omitempty"`
	Active    int    `json:"active,omitempty"`
	Issued    int    `json:"issued,omitempty"`
	Had       int    `json:"had,omitempty"`
	Until     string `json:"until,omitempty"` // RFC 3339, rate_limited
}

// UntilTime parses Until; the zero time when absent or malformed.
func (a *proKeyAnswer) UntilTime() time.Time {
	if a == nil || a.Until == "" {
		return time.Time{}
	}

	t, err := time.Parse(time.RFC3339, a.Until)
	if err != nil {
		return time.Time{}
	}

	return t
}

// RequestProKey asks the ministry for PRO socket keys on behalf of chatID:
// the included set right after a claim (included = true) or one extra key of
// a kind. brigadeRef is the obfuscated brigade id (protrial's brigade_id, the
// keydesk's deep link); uuid.Nil lets the ministry take the chat's only PRO
// brigade. The ministry owns every rule (ownership, state, limits, the
// billing binding); the bot renders the outcome. The raw chat id travels in
// the command because the partner's billing is keyed by it; the ministry uses
// it for the call and keeps nothing.
func RequestProKey(dept MinistryOpts, chatID int64, brigadeRef uuid.UUID, kind string, included bool, requestID string) (*proKeyAnswer, error) {
	if dept.fake || dept.proFake {
		return fakeProKey(kind, included), nil
	}

	telegramID := chatID ^ telegramIDCover

	cmd := fmt.Sprintf("prokey -ch -j -tgid %d -tg %d", telegramID, chatID)
	if brigadeRef != uuid.Nil {
		cmd += " -bid " + brigadeRef.String()
	}

	switch {
	case included:
		cmd += " -included"
	default:
		if requestID == "" {
			requestID = uuid.New().String()
		}

		cmd += " -kind " + kind + " -request " + requestID
	}

	payload, err := runMinistryVerb(dept, cmd, cmd, "tgembass-prokey")
	if err != nil {
		return nil, err
	}

	answ := &proKeyAnswer{}
	if err := json.Unmarshal(payload, answ); err != nil {
		fmt.Fprintf(os.Stderr, "*** prokey payload raw: %q\n", payload)

		return nil, fmt.Errorf("prokey json unmarshal: %w", err)
	}

	if answ.Status == "" {
		return nil, fmt.Errorf("prokey: code %d without status: %s", answ.Code, answ.Message)
	}

	return answ, nil
}

// fakeProKey is the SSHKEY_PATH=FAKE / PRO_TRIAL_FAKE stand-in: the included
// set is complete, an extra key is issued.
func fakeProKey(kind string, included bool) *proKeyAnswer {
	fmt.Fprintf(os.Stderr, "FAKE prokey: kind %s included %t\n", kind, included)

	if included {
		return &proKeyAnswer{Code: 200, Status: proKeyStatusIncluded, Kind: kind, Issued: 3, Active: 3,
			BrigadeID: "00000000-0000-4000-8000-000000000001"}
	}

	return &proKeyAnswer{Code: 200, Status: proKeyStatusIssued, Kind: kind, KeyName: "VPN_0_" + strconv.FormatInt(time.Now().Unix(), 10),
		Stored: true, Active: 4, BrigadeID: "00000000-0000-4000-8000-000000000001"}
}
