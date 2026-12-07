package elegoocc2

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// The capabilities this driver can carry out. Every key is one the published
// vocabulary names, so a client that drives a Prusa drives a CC2 with the same
// words.
const (
	VerbSendStateInfo = connectorapi.Capability("core.command.send_state_info")
	VerbPausePrint    = connectorapi.Capability("core.command.pause_print")
	VerbResumePrint   = connectorapi.Capability("core.command.resume_print")
	VerbStopPrint     = connectorapi.Capability("core.command.stop_print")
	VerbStartPrint    = connectorapi.Capability("core.command.start_print")
	ArgStartPrintPath = connectorapi.Capability("core.command.start_print#path")
	// The file manager sends the file as `path` on both of these; without the
	// argument capability the server refuses the command before it reaches us.
	ArgDeleteFilePath   = connectorapi.Capability("core.command.delete_file#path")
	ArgSendFileInfoPath = connectorapi.Capability("core.command.send_file_info#path")
	VerbNozzleTarget    = connectorapi.Capability("core.command.set_nozzle_temperature")
	ArgNozzleTarget     = connectorapi.Capability("core.command.set_nozzle_temperature#nozzle_temperature")
	VerbBedTarget       = connectorapi.Capability("core.command.set_bed_temperature")
	ArgBedTarget        = connectorapi.Capability("core.command.set_bed_temperature#bed_temperature")
	VerbSetSpeed        = connectorapi.Capability("core.command.set_speed")
	ArgSpeed            = connectorapi.Capability("core.command.set_speed#speed")
	VerbHome            = connectorapi.Capability("core.command.home")
	VerbLight           = connectorapi.Capability("core.command.set_chamber_led_intensity")
	ArgLight            = connectorapi.Capability("core.command.set_chamber_led_intensity#chamber.led_intensity")
)

// The argument names as the vocabulary spells them.
const (
	argPath   = "path"
	argNozzle = "nozzle_temperature"
	argBed    = "bed_temperature"
	argSpeed  = "speed"
	argLight  = "chamber.led_intensity"
)

// The highest targets this driver passes on, in degrees celsius. Elegoo lists
// a 350 °C hotend for the Centauri Carbon line; the bed ceiling is the
// first CC's 110 °C. TODO(verify on hardware): confirm both against the CC2's
// own limits once the printer is here.
const (
	nozzleCeiling = 350
	bedCeiling    = 110
	speedCeiling  = 999
)

// resumeRefusalWindow is how long a resume waits for a refusal. The printer
// acknowledges a resume only once it has reheated and moved back, measured at
// 122 seconds, so waiting for the acknowledgement would always time out. A
// refusal such as "not printing" comes back at once.
const resumeRefusalWindow = 3 * time.Second

// speedModes is the printer's speed mode and the percent it stands for.
//
//nolint:gochecknoglobals // a lookup table, read-only after init.
var speedModes = []int{50, 100, 150, 200}

func baseline() connectorapi.Set {
	return connectorapi.Set{
		VerbSendStateInfo:             {Flag: true},
		VerbPausePrint:                {Flag: true},
		VerbResumePrint:               {Flag: true},
		VerbStopPrint:                 {Flag: true},
		VerbStartPrint:                {Flag: true},
		ArgStartPrintPath:             {Flag: true, Kind: connectorapi.KindString, Required: true},
		VerbNozzleTarget:              {Flag: true},
		ArgNozzleTarget:               integerArg(nozzleCeiling, connectorapi.UnitCelsius),
		VerbBedTarget:                 {Flag: true},
		ArgBedTarget:                  integerArg(bedCeiling, connectorapi.UnitCelsius),
		VerbSetSpeed:                  {Flag: true},
		ArgSpeed:                      integerArg(speedCeiling, connectorapi.UnitPercent),
		VerbHome:                      {Flag: true},
		connectorapi.VerbSendInfo:     {Flag: true},
		connectorapi.VerbSendFileInfo: {Flag: true},
		ArgSendFileInfoPath:           {Flag: true, Kind: connectorapi.KindString, Required: true},
		connectorapi.VerbDeleteFile:   {Flag: true},
		ArgDeleteFilePath:             {Flag: true, Kind: connectorapi.KindString, Required: true},
		VerbLight:                     {Flag: true},
		ArgLight:                      integerArg(100, connectorapi.UnitPercent),
		connectorapi.VerbFileUpload:   {Flag: true},
	}
}

func integerArg(ceiling float64, unit connectorapi.Unit) connectorapi.Value {
	return connectorapi.Value{
		Flag: true, Kind: connectorapi.KindInteger, Required: true,
		Min: 0, HasMin: true, Limit: ceiling, HasLimit: true, Unit: unit,
	}
}

// Do sends one command and reports what the printer made of it.
func (s *Session) Do(ctx context.Context, cmd connectorapi.Command) (connectorapi.Result, error) {
	started := time.Now()
	log := s.log.With("verb", cmd.Verb.String(), "key", cmd.Key)
	log.Debug("do: entry", "args", cmd.Args)

	if !s.caps.Has(cmd.Verb) {
		log.Debug("do: refused, not a capability of this session")

		return connectorapi.Result{}, connectorapi.CapabilityNotSupported.
			New("the printer does not have that capability").
			With(fault.StringParam("verb", cmd.Verb.String()))
	}

	if err := ctx.Err(); err != nil {
		return connectorapi.Result{}, fmt.Errorf("elegoo-cc2: %s abandoned before it was sent: %w", cmd.Verb, err)
	}

	result, err := s.dispatch(ctx, cmd)

	log.Debug("do: exit", "ok", result.OK, "fault", result.FaultCode, "reason", result.MachineReason,
		"error", err, "elapsed", time.Since(started))

	return result, err
}

func (s *Session) dispatch(ctx context.Context, cmd connectorapi.Command) (connectorapi.Result, error) {
	switch cmd.Verb {
	case VerbSendStateInfo:
		return s.doStateInfo(ctx)
	case VerbPausePrint:
		return s.call(ctx, methodPause, nil)
	case VerbStopPrint:
		return s.call(ctx, methodStop, nil)
	case VerbResumePrint:
		return s.doResume(ctx)
	case VerbStartPrint:
		return s.doStartPrint(ctx, cmd.Args[argPath])
	case VerbNozzleTarget:
		return s.doTemperature(ctx, "extruder", cmd.Args[argNozzle])
	case VerbBedTarget:
		return s.doTemperature(ctx, "heater_bed", cmd.Args[argBed])
	case VerbSetSpeed:
		return s.doSpeed(ctx, cmd.Args[argSpeed])
	case VerbHome:
		return s.call(ctx, methodHome, map[string]any{"homed_axes": "xyz"})
	case VerbLight:
		return s.doLight(ctx, cmd.Args[argLight])
	case connectorapi.VerbSendInfo, connectorapi.VerbSendFileInfo:
		// Asked through Storages and List; as a bare command there is
		// nothing to send.
		return connectorapi.Result{OK: true}, nil
	case connectorapi.VerbDeleteFile:
		if err := s.DeleteFile(ctx, cmd.Args[argPath]); err != nil {
			return connectorapi.Result{}, err
		}

		return connectorapi.Result{OK: true}, nil
	default:
		return connectorapi.Result{}, connectorapi.CapabilityNotSupported.
			New("this driver declares the capability and has no code for it").
			With(fault.StringParam("verb", cmd.Verb.String()))
	}
}

// call sends one method and maps the printer's error_code onto a Result.
func (s *Session) call(ctx context.Context, method int, params any) (connectorapi.Result, error) {
	raw, code, err := s.link.request(ctx, method, params)
	if err != nil {
		return connectorapi.Result{}, err
	}

	return resultOf(method, code, raw), nil
}

func resultOf(method, code int, raw json.RawMessage) connectorapi.Result {
	if code == 0 {
		return connectorapi.Result{OK: true, Raw: raw}
	}

	return connectorapi.Result{
		OK:            false,
		FaultCode:     PrinterRefused.Code().String(),
		MachineReason: fmt.Sprintf("method %d: %s", method, reason(code)),
		Raw:           raw,
	}
}

// doStateInfo reads a full status and republishes the whole tree.
func (s *Session) doStateInfo(ctx context.Context) (connectorapi.Result, error) {
	full, err := s.link.fullStatus(ctx)
	if err != nil {
		return connectorapi.Result{}, err
	}

	s.replaceStatus(full)

	return connectorapi.Result{OK: true}, nil
}

// doResume waits only for a refusal. Silence within the window is success.
func (s *Session) doResume(ctx context.Context) (connectorapi.Result, error) {
	windowCtx, cancel := context.WithTimeout(ctx, resumeRefusalWindow)
	defer cancel()

	raw, code, err := s.link.request(windowCtx, methodResume, nil)

	switch {
	case err == nil:
		return resultOf(methodResume, code, raw), nil
	case ctx.Err() != nil:
		return connectorapi.Result{}, fmt.Errorf("elegoo-cc2: resume: %w", ctx.Err())
	case windowCtx.Err() != nil:
		s.log.Debug("resume: no refusal within the window, taken as accepted", "window", resumeRefusalWindow)

		return connectorapi.Result{OK: true}, nil
	default:
		return connectorapi.Result{}, err
	}
}

// doStartPrint starts a file already on the printer's internal storage.
//
// printer_check persists between jobs on the printer, so it is always sent.
// slot_map places every filament of the file on a CANVAS tray (slotmap.go);
// when not every filament can be placed it is empty and the printer chooses,
// because a partial map prints from tray 0.
func (s *Session) doStartPrint(ctx context.Context, path string) (connectorapi.Result, error) {
	if err := connectorapi.RefusePathEscape(path); err != nil {
		return connectorapi.Result{}, err
	}

	if refusal := refuseCC1Name(path); refusal != nil {
		s.log.Warn("start print: refused, a CC1 file", "path", path)

		return connectorapi.Result{
			OK:            false,
			FaultCode:     WrongPrinter.Code().String(),
			MachineReason: refusal.Error(),
		}, nil
	}

	storage, name := splitStoragePath(path)

	slotMap := []slotItem{}

	items, choices, why := s.slotMapFor(ctx, storage, name)
	if why != "" {
		s.log.Warn("start print: no tray map, the printer picks the trays", "path", path, "reason", why)
		s.events.send(sevWarning, "Job", "no tray map for "+name+" ("+why+"); the printer picks the trays")
	} else {
		if missing := tooFar(choices, s.target.colourMaxDE); missing != "" {
			s.log.Warn("start print: refused, a colour is not loaded", "path", path, "missing", missing)
			s.events.send(sevWarning, "Job", "not starting "+name+": "+missing)

			return connectorapi.Result{
				OK:            false,
				FaultCode:     ColourNotLoaded.Code().String(),
				MachineReason: "not loaded: " + missing,
			}, nil
		}

		slotMap = items
		plan := describeSlotMap(choices)
		s.log.Info("start print: tray map", "path", path, "map", plan)
		s.events.send(sevNotice, "Job", "tray map for "+name+": "+plan)
	}

	params := map[string]any{
		"storage_media": storage,
		"filename":      name,
		"config":        map[string]any{"printer_check": true, "slot_map": slotMap},
	}

	return s.call(ctx, methodStartPrint, params)
}

// splitStoragePath turns "local/part.gcode" or "/local/part.gcode" into the
// printer's storage name and the file name on it. A path with no storage
// segment is on internal storage.
func splitStoragePath(path string) (string, string) {
	trimmed := strings.TrimPrefix(path, "/")

	for _, storage := range []string{"local", "u-disk"} {
		if rest, ok := strings.CutPrefix(trimmed, storage+"/"); ok {
			return storage, rest
		}
	}

	return "local", trimmed
}

func (s *Session) doTemperature(ctx context.Context, heater, value string) (connectorapi.Result, error) {
	target, err := strconv.Atoi(value)
	if err != nil {
		return connectorapi.Result{}, InvalidConfig.New("the temperature is not a whole number").
			With(fault.StringParam("key", heater)).Wrap(err)
	}

	return s.call(ctx, methodTemperature, map[string]any{heater: target})
}

// doSpeed maps a percent onto the closest of the printer's four modes, the
// slower one on a tie, and says so when it is not the percent asked for. The
// printer only changes the mode during a print and refuses it otherwise with
// error 1010.
func (s *Session) doSpeed(ctx context.Context, value string) (connectorapi.Result, error) {
	percent, err := strconv.Atoi(value)
	if err != nil {
		return connectorapi.Result{}, InvalidConfig.New("the speed is not a whole number").
			With(fault.StringParam("key", argSpeed)).Wrap(err)
	}

	mode := speedModeFor(percent)

	result, err := s.call(ctx, methodSpeedMode, map[string]any{"mode": mode})
	if err == nil && result.OK && speedModes[mode] != percent {
		result.Substituted = map[string]string{argSpeed: strconv.Itoa(speedModes[mode])}
	}

	return result, err
}

func speedModeFor(percent int) int {
	best := 0

	for mode, value := range speedModes {
		if abs(value-percent) < abs(speedModes[best]-percent) {
			best = mode
		}
	}

	return best
}

func abs(n int) int {
	if n < 0 {
		return -n
	}

	return n
}

// doLight switches the chamber light. The CC2 light is on or off, so any
// intensity above zero is on, reported as 100.
func (s *Session) doLight(ctx context.Context, value string) (connectorapi.Result, error) {
	intensity, err := strconv.Atoi(value)
	if err != nil {
		return connectorapi.Result{}, InvalidConfig.New("the intensity is not a whole number").
			With(fault.StringParam("key", argLight)).Wrap(err)
	}

	power, reported := 0, 0
	if intensity > 0 {
		power, reported = 1, 100
	}

	result, err := s.call(ctx, methodLight, map[string]any{"power": power})
	if err == nil && result.OK && reported != intensity {
		result.Substituted = map[string]string{argLight: strconv.Itoa(reported)}
	}

	return result, err
}
