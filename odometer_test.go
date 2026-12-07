package elegoocc2_test

import (
	"testing"

	elegoocc2 "github.com/suhteevah/prusa-driver-cc2"
)

const fourTrays = `{"active_canvas_id":0,"active_tray_id":0,"auto_refill":false,"canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[
 {"tray_id":0,"filament_type":"PLA","filament_color":"#FFFFFF","status":2},
 {"tray_id":1,"filament_type":"PLA","filament_color":"#000000","status":1},
 {"tray_id":2,"filament_type":"PLA","filament_color":"#F88D36","status":1},
 {"tray_id":3,"filament_type":"PLA","filament_color":"#F72221","status":1}]}]}`

func idleAt(e float64) map[string]any {
	return map[string]any{
		"machine_status": map[string]any{"status": 2.0, "sub_status": 2075.0},
		"gcode_move":     map[string]any{"extruder": e},
	}
}

func TestTheOdometerCountsEachTraysFilamentOnceAcrossRetractsResetsAndChanges(t *testing.T) {
	trees := elegoocc2.ReplayTrees(idleAt(0), fourTrays,
		`{"gcode_move":{"extruder":100}}`,  // tray 0 feeds 100
		`{"gcode_move":{"extruder":99.2}}`, // retract
		`{"gcode_move":{"extruder":100}}`,  // unretract: nothing new
		`{"gcode_move":{"extruder":150}}`,  // +50
		`{"gcode_move":{"extruder":3}}`,    // G92 E0 then 3 mm: a reset, the 3 mm is lost to sampling
		`{"gcode_move":{"extruder":30}}`,   // +27
		// A CANVAS change, as on 2026-12-02: retract below zero, the new tray
		// named, then the load pushes back up through zero.
		`{"gcode_move":{"extruder":-4.5}}`,
		`{"gcode_move":{"extruder":-82.5}}`,
		`{"canvas_info":{"active_tray_id":2}}`,
		`{"gcode_move":{"extruder":-10}}`,
		`{"gcode_move":{"extruder":0}}`,
		`{"gcode_move":{"extruder":12.5}}`, // tray 2 feeds 12.5
	)

	last := trees[len(trees)-1]
	want(t, last, map[string]string{
		"/tools/0.0/odometer_e": "177", "/tools/0.2/odometer_e": "12.5",
		"/tools/0.1/odometer_e": "0", "/tools/0.3/odometer_e": "0",
		"/tools/0.0/odometer_id": "1764700000", "/tools/0.2/odometer_id": "1764700000",
		"/tools/0/odometer_e": "",
	})
}

func TestNoTrayFeedingCreditsNothing(t *testing.T) {
	trees := elegoocc2.ReplayTrees(idleAt(0), fourTrays,
		`{"canvas_info":{"active_tray_id":-1}}`,
		`{"gcode_move":{"extruder":40}}`,
	)

	want(t, trees[len(trees)-1], map[string]string{
		"/tools/0.0/odometer_e": "0", "/tools/0.1/odometer_e": "0",
	})
}

func TestNoCanvasNoOdometer(t *testing.T) {
	trees := elegoocc2.ReplayTrees(idleAt(0), "", `{"gcode_move":{"extruder":40}}`)

	for path := range trees[len(trees)-1] {
		if len(path) > 8 && path[len(path)-10:] == "odometer_e" {
			t.Errorf("%s written with no CANVAS read", path)
		}
	}
}
