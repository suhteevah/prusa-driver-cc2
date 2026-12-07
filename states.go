package elegoocc2

import "github.com/prusa3d/prusa-connect/sdk/connectorapi"

// The state words this dialect writes at /state.
const (
	stateIdle     connectorapi.StateName = "IDLE"
	stateBusy     connectorapi.StateName = "BUSY"
	statePrinting connectorapi.StateName = "PRINTING"
	statePaused   connectorapi.StateName = "PAUSED"
	stateFinished connectorapi.StateName = "FINISHED"
	stateStopped  connectorapi.StateName = "STOPPED"
	stateError    connectorapi.StateName = "ERROR"
)

// machine_status.sub_status values, while status is 2 (printing), that change
// the word. A code missing here is still a print in progress.
//
//nolint:gochecknoglobals // a lookup table, read-only after init.
var printSubStates = map[int]connectorapi.StateName{
	2501: statePaused, 2502: statePaused, 2505: statePaused,
	2077: stateFinished,
	2503: stateStopped, 2504: stateStopped,
}

// stateWord turns machine_status into the word at /state.
//
// status: 0 initialising, 1 idle, 2 printing, 3-13 and 15 busy outside a print
// (filament, levelling, PID, resonance test, self check, firmware update,
// homing, file transfer, time-lapse, extruder maintenance, power-loss
// recovery), 14 emergency stop.
func stateWord(status, subStatus int) connectorapi.StateName {
	switch status {
	case 1:
		return stateIdle
	case 2:
		if word, ok := printSubStates[subStatus]; ok {
			return word
		}

		return statePrinting
	case 14:
		return stateError
	default:
		return stateBusy
	}
}

// states is the declared state set. A guard is a hint for which controls a
// client offers; the printer's own answer still decides.
func states() connectorapi.StateSet {
	always := []connectorapi.Capability{VerbSendStateInfo, VerbNozzleTarget, VerbBedTarget, VerbLight}
	ready := append([]connectorapi.Capability{VerbStartPrint, VerbHome}, always...)

	all := []connectorapi.StateName{
		stateIdle, stateBusy, statePrinting, statePaused, stateFinished, stateStopped, stateError,
	}

	var transitions []connectorapi.Transition

	// The printer moves between any two words on its own: a print started from
	// its screen, a finished print returning to idle, an emergency stop.
	for _, from := range all {
		for _, to := range all {
			if from != to {
				transitions = append(transitions, connectorapi.Transition{From: from, To: to})
			}
		}
	}

	transitions = append(transitions,
		connectorapi.Transition{From: stateIdle, To: statePrinting, Verb: VerbStartPrint},
		connectorapi.Transition{From: stateFinished, To: statePrinting, Verb: VerbStartPrint},
		connectorapi.Transition{From: stateStopped, To: statePrinting, Verb: VerbStartPrint},
		connectorapi.Transition{From: statePrinting, To: statePaused, Verb: VerbPausePrint},
		connectorapi.Transition{From: statePaused, To: statePrinting, Verb: VerbResumePrint},
		connectorapi.Transition{From: statePrinting, To: stateStopped, Verb: VerbStopPrint},
		connectorapi.Transition{From: statePaused, To: stateStopped, Verb: VerbStopPrint},
		connectorapi.Transition{From: stateIdle, To: stateBusy, Verb: VerbHome},
	)

	return connectorapi.StateSet{
		States: []connectorapi.DeviceState{
			{Name: stateIdle, DisplayName: "Idle", Accepts: ready},
			{Name: stateBusy, DisplayName: "Busy", Accepts: always},
			{Name: statePrinting, DisplayName: "Printing", Accepts: append(
				[]connectorapi.Capability{VerbPausePrint, VerbStopPrint, VerbSetSpeed}, always...)},
			{Name: statePaused, DisplayName: "Paused", Accepts: append(
				[]connectorapi.Capability{VerbResumePrint, VerbStopPrint}, always...)},
			{Name: stateFinished, DisplayName: "Finished", Accepts: ready},
			{Name: stateStopped, DisplayName: "Stopped", Accepts: ready},
			{Name: stateError, DisplayName: "Error", Accepts: always},
		},
		Transitions: transitions,
	}
}
