package elegoocc2

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Which CANVAS tray feeds each filament of a print.
//
// Start print (1020) takes config.slot_map, one item per filament of the file:
//
//	{"t": <filament index in the file>, "canvas_id": <unit>, "tray_id": <0..3>}
//
// as Elegoo's own client writes it (elegoo-link, adapters/elegoo_fdm_cc2,
// START_PRINT). With an empty map the printer picks the trays itself, and a
// map that leaves a filament out prints from tray 0. So the driver sends a map
// only when it can place every filament, and an empty one otherwise.
//
// The file's filaments come from file detail (1046, color_map: t, color and
// the material name) and the trays from the CANVAS (2005). Each filament goes
// to a loaded tray of the same material, the closest colour first, each tray
// used once while there are trays enough; a file with more filaments than
// matching trays shares the closest ones. A filament with no loaded tray of
// its material leaves the choice to the printer.

// slotItem is one entry of config.slot_map.
type slotItem struct {
	T        int `json:"t"`
	CanvasID int `json:"canvas_id"`
	TrayID   int `json:"tray_id"`
}

// fileFilament is one filament a file asks for.
type fileFilament struct {
	T     int
	Color string
	Type  string
}

// slotChoice is one placed filament, with what it was placed on, for the log.
type slotChoice struct {
	slotItem

	File      fileFilament
	TrayColor string
	TrayType  string
	Distance  float64
}

// trayCandidate is one loaded tray.
type trayCandidate struct {
	canvas int
	tray   canvasTray
}

// typeMismatch is added to the colour distance of a tray whose material only
// shares the file's first word (PLA against PLA Matte): placed, but after an
// exact one.
const typeMismatch = 15

// planSlotMap places every filament, or answers why it cannot.
func planSlotMap(filaments []fileFilament, info *canvasInfo) ([]slotChoice, string) {
	if len(filaments) == 0 {
		return nil, "the file names no filaments"
	}

	if info == nil {
		return nil, "no CANVAS reading"
	}

	var trays []trayCandidate

	for _, unit := range info.Units {
		for _, tray := range unit.Trays {
			if tray.Status != trayEmpty {
				trays = append(trays, trayCandidate{canvas: unit.ID, tray: tray})
			}
		}
	}

	if len(trays) == 0 {
		return nil, "no CANVAS tray is loaded"
	}

	type pair struct {
		f, t int
		cost float64
	}

	var pairs []pair

	reachable := make([]bool, len(filaments))

	for fi, f := range filaments {
		for ti, t := range trays {
			penalty, ok := typeFit(f.Type, t.tray.FilamentType)
			if !ok {
				continue
			}

			reachable[fi] = true
			pairs = append(pairs, pair{f: fi, t: ti, cost: colorDistance(f.Color, t.tray.Color) + penalty})
		}
	}

	for fi, ok := range reachable {
		if !ok {
			f := filaments[fi]

			return nil, fmt.Sprintf("no loaded tray holds %s for filament %d", orUnknown(f.Type), f.T+1)
		}
	}

	sort.SliceStable(pairs, func(a, b int) bool {
		if pairs[a].cost != pairs[b].cost {
			return pairs[a].cost < pairs[b].cost
		}

		return pairs[a].t < pairs[b].t
	})

	placed := make([]int, len(filaments))
	for i := range placed {
		placed[i] = -1
	}

	used := make([]bool, len(trays))

	// First each filament on a tray of its own, closest pairs first; then any
	// filament left over shares its closest tray.
	for _, distinct := range []bool{true, false} {
		for _, p := range pairs {
			if placed[p.f] >= 0 || (distinct && used[p.t]) {
				continue
			}

			placed[p.f], used[p.t] = p.t, true
		}
	}

	choices := make([]slotChoice, len(filaments))

	for fi, f := range filaments {
		t := trays[placed[fi]]
		penalty, _ := typeFit(f.Type, t.tray.FilamentType)
		choices[fi] = slotChoice{
			slotItem:  slotItem{T: f.T, CanvasID: t.canvas, TrayID: t.tray.ID},
			File:      f,
			TrayColor: normalColor(t.tray.Color),
			TrayType:  t.tray.FilamentType,
			Distance:  colorDistance(f.Color, t.tray.Color) + penalty,
		}
	}

	return choices, ""
}

// typeFit says whether a tray's material can feed a file's: the same name, or
// the same first word at a penalty. A file that names no material takes any.
func typeFit(file, tray string) (float64, bool) {
	file, tray = strings.ToUpper(strings.TrimSpace(file)), strings.ToUpper(strings.TrimSpace(tray))

	switch {
	case file == "" || file == tray:
		return 0, true
	case tray == "":
		return typeMismatch, true
	case firstWord(file) != "" && firstWord(file) == firstWord(tray):
		return typeMismatch, true
	}

	return 0, false
}

func firstWord(s string) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '-' || r == '+' || r == '_' })
	if len(words) == 0 {
		return ""
	}

	return words[0]
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "an unnamed material"
	}

	return s
}

// colorDistance is the CIE76 distance between two #RRGGBB colours; an
// unreadable colour is far from everything but still placeable.
func colorDistance(a, b string) float64 {
	la, okA := lab(a)
	lb, okB := lab(b)

	if !okA || !okB {
		return 100
	}

	return math.Sqrt((la[0]-lb[0])*(la[0]-lb[0]) + (la[1]-lb[1])*(la[1]-lb[1]) + (la[2]-lb[2])*(la[2]-lb[2]))
}

// lab converts #RRGGBB (or #RRGGBBAA) to CIELAB under D65.
func lab(hex string) ([3]float64, bool) {
	h := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(h) != 6 && len(h) != 8 {
		return [3]float64{}, false
	}

	var rgb [3]float64

	for i := range 3 {
		v, err := strconv.ParseUint(h[i*2:i*2+2], 16, 8)
		if err != nil {
			return [3]float64{}, false
		}

		c := float64(v) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}

		rgb[i] = c
	}

	x := (rgb[0]*0.4124 + rgb[1]*0.3576 + rgb[2]*0.1805) / 0.95047
	y := rgb[0]*0.2126 + rgb[1]*0.7152 + rgb[2]*0.0722
	z := (rgb[0]*0.0193 + rgb[1]*0.1192 + rgb[2]*0.9505) / 1.08883

	f := func(t float64) float64 {
		if t > 0.008856 {
			return math.Cbrt(t)
		}

		return 7.787*t + 16.0/116
	}

	return [3]float64{116*f(y) - 16, 500 * (f(x) - f(y)), 200 * (f(y) - f(z))}, true
}

// tooFar names every filament placed further than maxDE from its tray's colour,
// or answers "" when all are close enough (or the check is off, maxDE 0).
func tooFar(choices []slotChoice, maxDE float64) string {
	if maxDE <= 0 {
		return ""
	}

	var far []string

	for _, c := range choices {
		if c.Distance > maxDE {
			far = append(far, fmt.Sprintf("filament %d %s (closest tray %d %s, dE %.0f > %.0f)",
				c.File.T+1, c.File.Color, c.TrayID+1, c.TrayColor, c.Distance, maxDE))
		}
	}

	return strings.Join(far, "; ")
}

// describeSlotMap is the one-line account of a plan for the logs.
func describeSlotMap(choices []slotChoice) string {
	parts := make([]string, 0, len(choices))

	for _, c := range choices {
		parts = append(parts, fmt.Sprintf("filament %d %s %s -> tray %d %s %s (dE %.0f)",
			c.File.T+1, normalColor(c.File.Color), orUnknown(c.File.Type),
			c.TrayID+1, c.TrayColor, orUnknown(c.TrayType), c.Distance))
	}

	return strings.Join(parts, "; ")
}

// slotMapFor reads the file's filaments and the CANVAS and plans the map. An
// empty map, with the reason, leaves the trays to the printer.
func (s *Session) slotMapFor(ctx context.Context, storage, name string) ([]slotItem, []slotChoice, string) {
	raw, code, err := s.link.request(ctx, methodFileDetail, map[string]any{"storage_media": storage, "filename": name})
	if err != nil {
		return nil, nil, "file detail failed: " + err.Error()
	}

	if code != 0 {
		return nil, nil, "file detail refused: " + reason(code)
	}

	var file wireFile
	if err = json.Unmarshal(raw, &file); err != nil {
		return nil, nil, "file detail unreadable: " + err.Error()
	}

	filaments := make([]fileFilament, 0, len(file.ColorMap))
	for _, c := range file.ColorMap {
		filaments = append(filaments, fileFilament{T: c.T, Color: c.Color, Type: c.Name})
	}

	raw, code, err = s.link.request(ctx, methodCanvas, nil)
	if err != nil {
		return nil, nil, "CANVAS read failed: " + err.Error()
	}

	var body struct {
		Info *canvasInfo `json:"canvas_info"`
	}

	if code != 0 || json.Unmarshal(raw, &body) != nil {
		return nil, nil, "no CANVAS on this printer"
	}

	choices, why := planSlotMap(filaments, body.Info)
	if why != "" {
		return nil, nil, why
	}

	items := make([]slotItem, len(choices))
	for i, c := range choices {
		items[i] = c.slotItem
	}

	return items, choices, ""
}
