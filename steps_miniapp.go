package main

import (
	"fmt"

	"github.com/vpngen/embassy-tgbot/logs"
)

// Session stage persisted in DB while the user is looking at the Mini App
// launcher. 106 is the next free slot after stageVIPKeydesk (105)
// in steps_vip.go.
const (
	stageMiniappLaunch = 106
)

func init() {
	RegisterStep(&Step{
		ID:         "miniapp_launch",
		FlowStage:  "miniapp_launch",
		OnEnter:    stepMiniappLaunchOnEnter,
		OnCallback: stepMiniappLaunchOnCallback,
	})

	LegacyStageToStepID[stageMiniappLaunch] = "miniapp_launch"
	StepIDToLegacyStage["miniapp_launch"] = stageMiniappLaunch
}

// stepMiniappLaunchOnEnter renders miniapp_launch from the VIP flow
// JSON: a message plus a web_app-type button that opens the Mini App
// (initial-steps scope: read-only key list, no checkout - see project plan).
// Not yet wired into the main welcome flow; reached only via Transition.
func stepMiniappLaunchOnEnter(ctx *StepContext) error {
	text := ctx.FlowVipMessage("miniapp_launch", "")
	kb := ctx.FlowVipKeyboard("miniapp_launch", nil, map[string]string{"miniapp_url": ctx.Opts.miniAppUrl})

	newMsg, err := ctx.Send(text, &kb)
	if err != nil {
		return fmt.Errorf("send miniapp_launch: %w", err)
	}

	return ctx.SaveSession(newMsg, stageMiniappLaunch, SessionStatePayloadSomething, nil)
}

func stepMiniappLaunchOnCallback(ctx *StepContext, data string) error {
	switch data {
	case "reset":
		return stepResetCallback(ctx)
	default:
		logs.Debugf("[!:%s] unknown callback %q in miniapp_launch\n", ctx.Ecode, data)
		return nil
	}
}
