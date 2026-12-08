package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httputil"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Outcomes of the ministry `protrial` verb (field "status" of its JSON
// answer). The two success statuses double as the PRO state that was set.
const (
	proStatusTrial            = "trial"              // 200: 14-day trial switched on
	proStatusPaid             = "paid"               // 200: VIP brigade, first PRO month free
	proStatusNotFound         = "not_found"          // 404: wrong name or words
	proStatusDeleted          = "deleted"            // 410: brigade deleted, restore first
	proStatusAlreadyActive    = "already_active"     // 409: brigade is PRO already (trial or paid)
	proStatusTrialUsed        = "trial_used"         // 422: this brigade had its free period already
	proStatusOtherTrialActive = "other_trial_active" // 429: this Telegram id runs a trial on another brigade
	proStatusClosed           = "closed"             // 423: trials switched off or no capacity
)

// proTrialAnswer is the JSON the ministry `protrial` verb prints (chunked):
//
//	protrial -ch -j -tgid <covered telegram id> -lang <ru|en> <base64 name> <base64 words>
//	{"code":200,"status":"trial","brigade_id":"<obfuscated uuid>","state":"trial",
//	 "until":"2026-12-22T09:41:00Z","days":14,"vip":false}
//
// Non-200 answers carry "status" from the list above and a free-text
// "message" for the log; "until" is also set for already_active and
// other_trial_active so the bot can show when the current period ends.
type proTrialAnswer struct {
	Code      int    `json:"code"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	BrigadeID string `json:"brigade_id,omitempty"`
	State     string `json:"state,omitempty"`
	Until     string `json:"until,omitempty"` // RFC 3339
	Days      int    `json:"days,omitempty"`
	VIP       bool   `json:"vip,omitempty"`
}

// UntilTime parses Until; the zero time when it is absent or malformed.
func (a *proTrialAnswer) UntilTime() time.Time {
	if a == nil || a.Until == "" {
		return time.Time{}
	}

	t, err := time.Parse(time.RFC3339, a.Until)
	if err != nil {
		return time.Time{}
	}

	return t
}

// DaysLeft is Days from the answer, or the whole days until Until when the
// ministry did not fill Days in.
func (a *proTrialAnswer) DaysLeft(now time.Time) int {
	if a == nil {
		return 0
	}

	if a.Days > 0 {
		return a.Days
	}

	until := a.UntilTime()
	if until.IsZero() || !until.After(now) {
		return 0
	}

	return int((until.Sub(now) + 24*time.Hour - time.Nanosecond) / (24 * time.Hour))
}

// RequestProTrial asks the ministry to switch PRO on for the brigade that
// name+words identify, on behalf of chatID. The ministry decides what the
// user gets (trial for a regular brigade, a free first paid month for a VIP
// one) and enforces the one-trial-per-brigade and one-active-trial-per-
// Telegram-id rules; the bot only renders the outcome. Transport and
// ministry failures come back as an error; every business outcome, success
// or not, comes back as an answer.
func RequestProTrial(dept MinistryOpts, chatID int64, lang, name, words string) (*proTrialAnswer, error) {
	if lang == "" {
		lang = langRU
	}

	if dept.fake || dept.proFake {
		return fakeProTrial(name), nil
	}

	telegramID := chatID ^ telegramIDCover

	base64name := base64.StdEncoding.EncodeToString([]byte(name))
	base64words := base64.StdEncoding.EncodeToString([]byte(words))

	cmd := fmt.Sprintf("protrial -ch -j -tgid %d -lang %s %s %s", telegramID, lang, base64name, base64words)
	// The log line keeps the verb and flags but not the brigade credentials.
	logCmd := fmt.Sprintf("protrial -ch -j -tgid %d -lang %s <name> <words>", telegramID, lang)

	payload, err := runMinistryVerb(dept, cmd, logCmd, "tgembass-protrial")
	if err != nil {
		return nil, err
	}

	answ := &proTrialAnswer{}
	if err := json.Unmarshal(payload, answ); err != nil {
		fmt.Fprintf(os.Stderr, "*** protrial payload raw: %q\n", payload)

		return nil, fmt.Errorf("protrial json unmarshal: %w", err)
	}

	if answ.Status == "" {
		return nil, fmt.Errorf("protrial: code %d without status: %s", answ.Code, answ.Message)
	}

	if answ.Code == 200 && answ.Status != proStatusTrial && answ.Status != proStatusPaid {
		return nil, fmt.Errorf("protrial: code 200 with status %q", answ.Status)
	}

	return answ, nil
}

// fakeProTrial is the SSHKEY_PATH=FAKE stand-in for the ministry: the
// outcome is picked by a keyword in the brigadier name so every branch of
// the bot flow can be walked without a ministry.
func fakeProTrial(name string) *proTrialAnswer {
	fmt.Fprintf(os.Stderr, "FAKE protrial: %s\n", name)

	now := time.Now().UTC()
	lower := strings.ToLower(name)

	switch {
	case strings.Contains(lower, "vip"):
		return &proTrialAnswer{Code: 200, Status: proStatusPaid, State: proStatusPaid, VIP: true,
			BrigadeID: "00000000-0000-4000-8000-000000000001", Until: now.AddDate(0, 1, 0).Format(time.RFC3339)}
	case strings.Contains(lower, "used"):
		return &proTrialAnswer{Code: 422, Status: proStatusTrialUsed, Message: "fake"}
	case strings.Contains(lower, "active"):
		return &proTrialAnswer{Code: 409, Status: proStatusAlreadyActive, State: proStatusTrial, Message: "fake",
			Until: now.AddDate(0, 0, 5).Format(time.RFC3339)}
	case strings.Contains(lower, "other"):
		return &proTrialAnswer{Code: 429, Status: proStatusOtherTrialActive, Message: "fake",
			Until: now.AddDate(0, 0, 9).Format(time.RFC3339)}
	case strings.Contains(lower, "deleted"):
		return &proTrialAnswer{Code: 410, Status: proStatusDeleted, Message: "fake"}
	case strings.Contains(lower, "closed"):
		return &proTrialAnswer{Code: 423, Status: proStatusClosed, Message: "fake"}
	case strings.Contains(lower, "nope"):
		return &proTrialAnswer{Code: 404, Status: proStatusNotFound, Message: "fake"}
	default:
		return &proTrialAnswer{Code: 200, Status: proStatusTrial, State: proStatusTrial, Days: 14,
			BrigadeID: "00000000-0000-4000-8000-000000000002", Until: now.AddDate(0, 0, 14).Format(time.RFC3339)}
	}
}

// runMinistryVerb runs one verb on the ministry over SSH and returns its
// chunked stdout. logCmd is what goes to the log instead of cmd (so that
// credentials passed as arguments stay out of it); stderr of the remote
// command is logged line by line under logTag, like the callers in
// ministry.go do.
func runMinistryVerb(dept MinistryOpts, cmd, logCmd, logTag string) ([]byte, error) {
	fmt.Fprintf(os.Stderr, "%s#%s:22 -> %s\n", sshkeyRemoteUsername, dept.controlIP, logCmd)

	client, err := ssh.Dial("tcp", fmt.Sprintf("%s:22", dept.controlIP), dept.sshConfig)
	if err != nil {
		return nil, fmt.Errorf("ssh dial: %w", err)
	}
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("ssh session: %w", err)
	}
	defer session.Close()

	var b, e bytes.Buffer

	session.Stdout = &b
	session.Stderr = &e

	defer func() {
		switch errstr := e.String(); errstr {
		case "":
			fmt.Fprintf(os.Stderr, "%s: SSH Session StdErr: empty\n", logTag)
		default:
			fmt.Fprintf(os.Stderr, "%s: SSH Session StdErr:\n", logTag)
			for _, line := range strings.Split(errstr, "\n") {
				fmt.Fprintf(os.Stderr, "%s: | %s\n", logTag, line)
			}
		}
	}()

	if err := session.Run(cmd); err != nil {
		return nil, fmt.Errorf("ssh run: %w", err)
	}

	payload, err := io.ReadAll(bufio.NewReader(httputil.NewChunkedReader(&b)))
	if err != nil {
		return nil, fmt.Errorf("chunk read: %w", err)
	}

	return payload, nil
}
