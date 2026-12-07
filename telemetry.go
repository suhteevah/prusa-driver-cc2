package elegoocc2

import (
	"encoding/json"
	"strings"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// The paths this dialect writes outside the tool tree. They are the ones the
// Moonraker example writes, so a client reads a Klipper machine and a CC2 at
// the same addresses.
const (
	pathState      = "/state"
	pathBed        = "/temperature/bed"
	pathBedTarget  = "/temperature/bed_target"
	pathChamber    = "/temperature/chamber"
	pathSpeed      = "/speed"
	pathJobName    = "/job/name"
	pathLight      = "/chamber/led_intensity"
	canvasModel    = "CANVAS"
	canvasType     = "MMU"
	canvasSlots    = 4
	buildVolumeMM  = 256 // Elegoo: 256 x 256 x 256 mm
	trayEmpty      = 0
	trayLoaded     = 1
	trayFeeding    = 2
	percentPerDuty = 100.0 / 255.0
)

// canvasInfo is method 2005's answer, in the shape the first Centauri Carbon's
// SDCP command 324 returns:
//
//	{"active_canvas_id": 0, "active_tray_id": -1, "auto_refill": false,
//	 "canvas_list": [{"canvas_id": 0, "connected": 1, "tray_list": [
//	    {"tray_id": 0, "brand": "Generic", "filament_type": "PETG",
//	     "filament_name": "PETG PRO", "filament_color": "#000000",
//	     "min_nozzle_temp": 230, "max_nozzle_temp": 260, "status": 0}]}]}
//
// status is 0 for an empty tray, 1 for a loaded one and 2 for the tray
// feeding the nozzle. Checked on a CC2 running 02.01.01.13 (2026-11-30): the
// shape holds, except auto_refill, which arrives as a bool.
type canvasInfo struct {
	ActiveCanvasID int          `json:"active_canvas_id"`
	ActiveTrayID   int          `json:"active_tray_id"`
	AutoRefill     any          `json:"auto_refill"` // firmware 02.01.01.13 sends a bool; read with flag()
	Units          []canvasUnit `json:"canvas_list"`
}

type canvasUnit struct {
	ID        int          `json:"canvas_id"`
	Connected int          `json:"connected"`
	Trays     []canvasTray `json:"tray_list"`
}

type canvasTray struct {
	ID           int    `json:"tray_id"`
	Brand        string `json:"brand"`
	FilamentType string `json:"filament_type"`
	FilamentName string `json:"filament_name"`
	Color        string `json:"filament_color"`
	MinTemp      int    `json:"min_nozzle_temp"`
	MaxTemp      int    `json:"max_nozzle_temp"`
	Status       int    `json:"status"`
}

// telemetry turns one merged status and one CANVAS reading into the whole
// state tree this dialect writes. A path left out is unknown, so nothing is
// written for a field the printer did not send.
func telemetry(status map[string]any, canvas canvasReading) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	put := func(path string, value any) {
		raw, err := json.Marshal(value)
		if err == nil {
			out[path] = raw
		}
	}

	machine := obj(status, "machine_status")
	job := obj(status, "print_status")
	extruder := obj(status, "extruder")
	bed := obj(status, "heater_bed")
	chamber := obj(status, "ztemperature_sensor")
	move := obj(status, "gcode_move")

	if move == nil {
		move = obj(status, "gcode_move_inf")
	}

	if code, ok := num(machine, "status"); ok {
		sub, _ := num(machine, "sub_status")
		word := stateWord(int(code), int(sub))
		put(pathState, string(word))
		// /job/outcome and /job/state are the print latch's (joblatch.go): read
		// off one status they would last a few milliseconds.
	}

	// The one head.
	head := connectorapi.HeadID(0)
	put(connectorapi.ToolCountPath, 1)
	put(connectorapi.ToolPath(head, connectorapi.ToolEnabled), true)
	put(connectorapi.ToolPath(head, connectorapi.ToolType), connectorapi.ToolTypeHead)
	put(connectorapi.ToolPath(head, connectorapi.ToolActive), true)

	if v, ok := num(extruder, "temperature"); ok {
		put(connectorapi.ToolPath(head, connectorapi.NozzleTemp), v)
	}

	if v, ok := num(extruder, "target"); ok {
		put(connectorapi.ToolPath(head, connectorapi.NozzleTargetTemp), v)
	}

	if v, ok := num(bed, "temperature"); ok {
		put(pathBed, v)
	}

	if v, ok := num(bed, "target"); ok {
		put(pathBedTarget, v)
	}

	if v, ok := num(chamber, "temperature"); ok {
		put(pathChamber, v)
	}

	if v, ok := num(move, "speed_mode"); ok && int(v) >= 0 && int(v) < len(speedModes) {
		put(pathSpeed, speedModes[int(v)])
	}

	for _, axis := range []string{"x", "y", "z"} {
		if v, ok := num(move, axis); ok {
			put("/axis/"+axis, v)
		}
	}

	if led := obj(status, "led"); led != nil {
		if v, ok := num(led, "status"); ok {
			intensity := 0
			if v > 0 {
				intensity = 100
			}

			put(pathLight, intensity)
		}
	}

	fans := obj(status, "fans")
	for _, name := range []string{"fan", "aux_fan", "box_fan", "heater_fan", "controller_fan"} {
		if v, ok := num(obj(fans, name), "speed"); ok {
			put("/fans/"+name, int(v*percentPerDuty+0.5))
		}
	}

	if filename, ok := job["filename"].(string); ok && filename != "" {
		put(connectorapi.JobPathPath, "local/"+filename)
		put(pathJobName, filename)

		if id, ok := job["uuid"].(string); ok && id != "" {
			put(connectorapi.JobIDPath, id)
		} else {
			put(connectorapi.JobIDPath, filename)
		}

		if v, ok := num(machine, "progress"); ok {
			put(connectorapi.JobProgressPath, v)
		}

		if v, ok := num(job, "print_duration"); ok {
			put(connectorapi.JobTimePrintingPath, v)
		}

		if v, ok := num(job, "remaining_time_sec"); ok {
			put(connectorapi.JobTimeRemainingPath, v)
		}
	}

	put(connectorapi.BuildVolumeXPath, buildVolumeMM)
	put(connectorapi.BuildVolumeYPath, buildVolumeMM)
	put(connectorapi.BuildVolumeZPath, buildVolumeMM)

	canvasTelemetry(put, head, canvas)

	return out
}

// canvasTelemetry writes the CANVAS as a feeder on head 0 with four slots.
// Only the first unit is reported: the CC2 takes one CANVAS.
func canvasTelemetry(put func(string, any), head connectorapi.ToolID, canvas canvasReading) {
	if canvas.absent {
		put(connectorapi.ToolPath(head, connectorapi.FeederSlotCount), 0)

		return
	}

	if canvas.info == nil {
		return // not read yet: unknown, so nothing is written
	}

	var unit *canvasUnit

	for i := range canvas.info.Units {
		if canvas.info.Units[i].Connected == 1 {
			unit = &canvas.info.Units[i]

			break
		}
	}

	if unit == nil {
		put(connectorapi.ToolPath(head, connectorapi.FeederSlotCount), 0)

		return
	}

	put(connectorapi.ToolPath(head, connectorapi.FeederSlotCount), canvasSlots)
	put(connectorapi.ToolPath(head, connectorapi.FeederModel), canvasModel)
	put(connectorapi.ToolPath(head, connectorapi.FeederBaseModel), canvasModel)
	put(connectorapi.ToolPath(head, connectorapi.FeederType), canvasType)

	for _, tray := range unit.Trays {
		if tray.ID < 0 || tray.ID >= canvasSlots {
			continue
		}

		slot := head.Slot(tray.ID)
		put(connectorapi.ToolPath(slot, connectorapi.ToolEnabled), true)
		put(connectorapi.ToolPath(slot, connectorapi.ToolType), connectorapi.ToolTypeFeederSlot)
		put(connectorapi.ToolPath(slot, connectorapi.ToolActive), tray.Status == trayFeeding)

		material := connectorapi.NoMaterial
		if tray.Status != trayEmpty {
			material = strings.ToUpper(strings.TrimSpace(tray.FilamentType))
		}

		put(connectorapi.ToolPath(slot, connectorapi.MaterialAbbreviation), material)

		if color := normalColor(tray.Color); tray.Status != trayEmpty && color != "" {
			put(connectorapi.ToolPath(slot, connectorapi.MaterialColor), color)
		}
	}
}

// normalColor returns a #rrggbb colour the host accepts, or "".
func normalColor(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "#") {
		text = "#" + text
	}

	if connectorapi.ValidColor(text) {
		return strings.ToLower(text)
	}

	return ""
}

func obj(parent map[string]any, key string) map[string]any {
	if parent == nil {
		return nil
	}

	child, _ := parent[key].(map[string]any)

	return child
}

func num(parent map[string]any, key string) (float64, bool) {
	if parent == nil {
		return 0, false
	}

	switch v := parent[key].(type) {
	case float64:
		return v, true
	case bool:
		return 0, false
	default:
		return 0, false
	}
}
