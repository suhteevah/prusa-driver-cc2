package elegoocc2

import (
	"strings"
	"testing"
)

// cc2Two is CC2 #2's CANVAS on 2026-12-05: purple, pink, yellow, dark blue PLA.
func cc2Two() *canvasInfo {
	return &canvasInfo{Units: []canvasUnit{{ID: 0, Connected: 1, Trays: []canvasTray{
		{ID: 0, FilamentType: "PLA", Color: "#A03BF7", Status: trayLoaded},
		{ID: 1, FilamentType: "PLA", Color: "#F95D77", Status: trayLoaded},
		{ID: 2, FilamentType: "PLA", Color: "#FFF242", Status: trayLoaded},
		{ID: 3, FilamentType: "PLA", Color: "#2850DF", Status: trayLoaded},
	}}}}
}

func trays(choices []slotChoice) []int {
	out := make([]int, len(choices))
	for i, c := range choices {
		out[i] = c.TrayID
	}

	return out
}

func TestPlanPutsASingleColourOnTheClosestTray(t *testing.T) {
	for color, want := range map[string]int{
		"#FFFF00": 2, // the yellow retriever plate -> yellow, not tray 1
		"#FEC600": 2,
		"#FF80C0": 1, // the pink carriage -> pink
		"#9B30FF": 0, // purple
		"#007FFF": 3, // blue
	} {
		choices, why := planSlotMap([]fileFilament{{T: 0, Color: color, Type: "PLA"}}, cc2Two())
		if why != "" || len(choices) != 1 || choices[0].TrayID != want || choices[0].CanvasID != 0 || choices[0].T != 0 {
			t.Errorf("%s: %+v %q, want tray %d", color, choices, why, want)
		}
	}
}

func TestPlanGivesEachFilamentItsOwnTrayFirst(t *testing.T) {
	// Two purples: the closer one takes the purple tray, the other the next
	// closest free tray, not the purple one again.
	choices, why := planSlotMap([]fileFilament{
		{T: 0, Color: "#FFFF00", Type: "PLA"},
		{T: 1, Color: "#6C47B2", Type: "PLA"},
		{T: 2, Color: "#7A40C0", Type: "PLA"},
	}, cc2Two())
	if why != "" {
		t.Fatal(why)
	}

	got := trays(choices)
	if got[0] != 2 || got[1] != 0 || got[2] == 0 || got[2] == 2 {
		t.Fatalf("trays %v", got)
	}
}

func TestPlanSharesTraysWhenFilamentsOutnumberThem(t *testing.T) {
	var filaments []fileFilament
	for i, c := range []string{"#FFFF00", "#A03BF7", "#F95D77", "#2850DF", "#FFF000"} {
		filaments = append(filaments, fileFilament{T: i, Color: c, Type: "PLA"})
	}

	choices, why := planSlotMap(filaments, cc2Two())
	if why != "" || len(choices) != 5 {
		t.Fatalf("%v %q", choices, why)
	}

	if got := trays(choices); got[4] != 2 {
		t.Fatalf("the fifth, yellow, shares the yellow tray: %v", got)
	}
}

func TestPlanRefusesAMaterialNoTrayHolds(t *testing.T) {
	_, why := planSlotMap([]fileFilament{
		{T: 0, Color: "#FFFFFF", Type: "PLA"},
		{T: 1, Color: "#000000", Type: "PETG"},
	}, cc2Two())
	if !strings.Contains(why, "PETG") || !strings.Contains(why, "filament 2") {
		t.Fatalf("why %q", why)
	}
}

func TestPlanSkipsEmptyTraysAndUnplaceableInputs(t *testing.T) {
	info := cc2Two()
	info.Units[0].Trays[2].Status = trayEmpty // yellow out

	choices, why := planSlotMap([]fileFilament{{T: 0, Color: "#FFFF00", Type: "PLA"}}, info)
	if why != "" || choices[0].TrayID == 2 {
		t.Fatalf("placed on the empty tray: %+v %q", choices, why)
	}

	if _, why = planSlotMap(nil, cc2Two()); why == "" {
		t.Error("no filaments placed")
	}

	if _, why = planSlotMap([]fileFilament{{T: 0, Color: "#FFFFFF", Type: "PLA"}}, nil); why == "" {
		t.Error("no CANVAS placed")
	}

	for i := range info.Units[0].Trays {
		info.Units[0].Trays[i].Status = trayEmpty
	}

	if _, why = planSlotMap([]fileFilament{{T: 0, Color: "#FFFFFF", Type: "PLA"}}, info); why == "" {
		t.Error("an empty CANVAS placed")
	}
}

func TestTypeFit(t *testing.T) {
	for _, c := range []struct {
		file, tray string
		ok         bool
		penalty    float64
	}{
		{"PLA", "PLA", true, 0},
		{"pla", "PLA", true, 0},
		{"", "PETG", true, 0},
		{"PLA Matte", "PLA", true, typeMismatch},
		{"PLA+", "PLA", true, typeMismatch},
		{"PETG", "PLA", false, 0},
		{"PLA", "", true, typeMismatch},
		{"+", "PLA", false, 0},
	} {
		penalty, ok := typeFit(c.file, c.tray)
		if ok != c.ok || (ok && penalty != c.penalty) {
			t.Errorf("typeFit(%q, %q) = %v %v", c.file, c.tray, penalty, ok)
		}
	}
}

func TestColorDistance(t *testing.T) {
	if d := colorDistance("#FFFFFF", "#ffffffff"); d > 0.01 {
		t.Errorf("same colour %v", d)
	}

	if colorDistance("#FFFF00", "#FFF242") >= colorDistance("#FFFF00", "#F95D77") {
		t.Error("yellow is not closer to yellow than to pink")
	}

	if d := colorDistance("nope", "#000000"); d != 100 {
		t.Errorf("unreadable %v", d)
	}
}

func TestDescribeSlotMap(t *testing.T) {
	choices, _ := planSlotMap([]fileFilament{{T: 0, Color: "#FFFF00", Type: "PLA"}}, cc2Two())
	if got := describeSlotMap(choices); !strings.HasPrefix(got, "filament 1 #ffff00 PLA -> tray 3 #fff242 PLA (dE ") {
		t.Errorf("describe %q", got)
	}
}

// The popcorn monster (white, red, black, yellow) on CC2 #1's trays (white,
// black, orange, red): yellow has no tray, so the start is refused; its red
// on the farm's red is close enough.
func TestTooFarRefusesAMissingColourOnly(t *testing.T) {
	trays := &canvasInfo{Units: []canvasUnit{{ID: 0, Connected: 1, Trays: []canvasTray{
		{ID: 0, Color: "#FFFFFF", FilamentType: "PLA", Status: 1},
		{ID: 1, Color: "#000000", FilamentType: "PLA", Status: 1},
		{ID: 2, Color: "#F88D36", FilamentType: "PLA", Status: 1},
		{ID: 3, Color: "#F72221", FilamentType: "PLA", Status: 1},
	}}}}
	files := []fileFilament{{T: 0, Color: "#FFFFFF", Type: "PLA"}, {T: 1, Color: "#C12E1F", Type: "PLA"},
		{T: 2, Color: "#000000", Type: "PLA"}, {T: 3, Color: "#F4EE2A", Type: "PLA"}}

	choices, why := planSlotMap(files, trays)
	if why != "" {
		t.Fatalf("plan: %s", why)
	}

	got := tooFar(choices, defaultColourMaxDE)
	if !strings.Contains(got, "filament 4 #F4EE2A") || strings.Contains(got, "filament 2") {
		t.Fatalf("tooFar = %q, want only filament 4 (yellow)", got)
	}

	if tooFar(choices, 0) != "" {
		t.Fatal("colour_max_de 0 must turn the check off")
	}
}
