package elegoocc2

import (
	"encoding/json"
	"log/slog"
	"strconv"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// How much filament went through each CANVAS slot.
//
// The CC2 counts no filament per slot. What it sends is Klipper's extruder
// position, gcode_move.extruder, about once a second, and which tray feeds the
// head, canvas_info.active_tray_id. The gcode it prints is relative-E (M83)
// with a G92 E0 at most layers, so the position climbs from about zero, dips a
// little on each retract, drops on each reset, and goes below zero when the
// CANVAS pulls a filament out (3.5, -22.5, -82.5) before loading the next.
//
// So the position is integrated against a high-water mark: only a position
// above the highest seen since the last reset counts, a retract and the
// unretract after it count nothing, and a drop of more than resetDropMM is a
// reset or an unload, after which the mark is the new position or zero,
// whichever is higher. Zero, because filament pulled below zero and pushed back
// is the same filament. Replayed against the journal of a 19 h, three-colour,
// 133-change print (2026-12-02), this gave 88 282 mm against the slicer's
// 88 032 mm, 0.3 % apart, and each tray within about 3 %. Counting every rise
// instead gave +14 %, the re-fed filament of every change.
//
// The counts are published as each slot's odometer_e with one odometer_id per
// session, so a host that sees the driver reconnect starts again from the new
// readings instead of reading the restart as filament.

// resetDropMM is the fall in extruder position read as a reset or an unload
// rather than a retract. Retracts on this printer are under 1 mm; the CANVAS
// unload is about 80 mm and a G92 E0 drops by a layer's worth of filament.
const resetDropMM = 20

// slotOdometer is the pump's per-slot count. The pump owns it.
type slotOdometer struct {
	id    int64
	tray  int
	mark  float64
	known bool
	fed   [canvasSlots]float64

	// onFeed, when set, hears each change of the feeding tray.
	onFeed func(from, to int)

	log *slog.Logger
}

func newSlotOdometer(id int64, log *slog.Logger) *slotOdometer {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &slotOdometer{id: id, tray: -1, log: log}
}

// feeding sets the tray that feeds the head; -1 is none or not known.
func (o *slotOdometer) feeding(tray int) {
	if tray == o.tray {
		return
	}

	o.log.Debug("odometer: feeding tray", "from", o.tray, "to", tray)

	if o.onFeed != nil {
		o.onFeed(o.tray, tray)
	}

	o.tray = tray
}

// feedingFromDelta reads active_tray_id out of an api_status delta's
// canvas_info, which names the new tray before a 2005 reading can.
func (o *slotOdometer) feedingFromDelta(delta map[string]any) {
	if v, ok := num(obj(delta, "canvas_info"), "active_tray_id"); ok {
		o.feeding(int(v))
	}
}

// feedingFromCanvas reads the tray a 2005 answer says is feeding.
func (o *slotOdometer) feedingFromCanvas(canvas canvasReading) {
	if canvas.info != nil {
		o.feeding(canvas.info.ActiveTrayID)
	}
}

// sample reads the extruder position out of one merged status and credits
// what it fed to the tray feeding now.
func (o *slotOdometer) sample(status map[string]any) {
	move := obj(status, "gcode_move")
	if move == nil {
		move = obj(status, "gcode_move_inf")
	}

	e, ok := num(move, "extruder")
	if !ok {
		return
	}

	switch {
	case !o.known:
		o.mark, o.known = e, true
	case e > o.mark:
		if o.tray >= 0 && o.tray < canvasSlots {
			o.fed[o.tray] += e - o.mark
		}

		o.mark = e
	case o.mark-e > resetDropMM:
		o.mark = max(e, 0)
	}
}

// write puts each slot's count in out, for the slots telemetry wrote: a slot
// the tree does not hold has no odometer either.
func (o *slotOdometer) write(head connectorapi.ToolID, out map[string]json.RawMessage) {
	for k := range canvasSlots {
		slot := head.Slot(k)
		if _, ok := out[connectorapi.ToolPath(slot, connectorapi.ToolType)]; !ok {
			continue
		}

		out[connectorapi.ToolPath(slot, connectorapi.OdometerID)] = json.RawMessage(strconv.FormatInt(o.id, 10))
		out[connectorapi.ToolPath(slot, connectorapi.OdometerE)] = json.RawMessage(
			strconv.FormatFloat(roundTo(o.fed[k], 1), 'f', -1, 64))
	}
}

// roundTo rounds to the given decimals, so a count that moves by a hundredth
// of a millimetre costs no patch.
func roundTo(v float64, decimals int) float64 {
	scale := 1.0
	for range decimals {
		scale *= 10
	}

	return float64(int64(v*scale+0.5)) / scale
}
