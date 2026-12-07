package elegoocc2_test

import (
	"testing"

	elegoocc2 "github.com/suhteevah/prusa-driver-cc2"
)

// printingStatus is a CC2 mid-print, as method 1002 answered on 2026-11-30.
func printingStatus() map[string]any {
	return map[string]any{
		"machine_status": map[string]any{"status": 2.0, "sub_status": 2075.0, "progress": 98.0},
		"print_status": map[string]any{
			"filename": "multicolour-test-p1.gcode", "uuid": "7f3c-job",
			"print_duration": 69830.0, "remaining_time_sec": 60.0, "state": "printing",
		},
		"gcode_move": map[string]any{"extruder": 10.0},
	}
}

// The end of a 4-colour print, 2026-12-03 01:23:38Z, message for message.
var finishBurst = []string{
	`{"machine_status":{"progress":99}}`,
	`{"machine_status":{"sub_status":2077}}`,
	`{"machine_status":{"progress":0},"print_status":{"current_layer":0,"filename":"","print_duration":0,"remaining_time_sec":0,"total_duration":0,"total_layer":0,"uuid":""}}`,
	`{"machine_status":{"status":1,"sub_status":0}}`,
	`{"extruder":{"target":0,"temperature":210},"machine_status":{"progress":100},"print_status":{"current_layer":71,"print_duration":69839,"state":"complete","total_duration":70000}}`,
}

func want(t *testing.T, tree map[string]string, expected map[string]string) {
	t.Helper()

	for path, value := range expected {
		got, ok := tree[path]

		switch {
		case value == "" && ok:
			t.Errorf("%s = %s, want it absent", path, got)
		case value != "" && got != value:
			t.Errorf("%s = %q, want %q", path, got, value)
		}
	}
}

func TestAFinishedPrintKeepsItsIdentityAndOutcomeAfterTheCC2GoesIdle(t *testing.T) {
	trees := elegoocc2.ReplayTrees(printingStatus(), "", finishBurst...)

	want(t, trees[1], map[string]string{
		"/state": `"PRINTING"`, "/job/state": `"PRINTING"`, "/job/progress": "99", "/job/outcome": "",
	})

	// Every tree after 2077 is one a two-second flush may read: each must say
	// the print ended well and still name it.
	for i, tree := range trees[2:] {
		want(t, tree, map[string]string{
			"/job/id": `"7f3c-job"`, "/job/path": `"local/multicolour-test-p1.gcode"`,
			"/job/outcome": `"finished"`, "/job/state": `"FINISHED"`,
			"/job/progress": "100", "/job/time_remaining": "0", "/job/time_printing": "69830",
		})

		if i >= 2 && tree["/state"] != `"IDLE"` {
			t.Errorf("step %d: /state = %s, want IDLE", i+2, tree["/state"])
		}
	}
}

func TestACancelledPrintIsCancelledWhicheverOrderTheBurstArrivesIn(t *testing.T) {
	// 2026-12-01 08:15:40Z; message 2000 (idle) arrived before 1999.
	trees := elegoocc2.ReplayTrees(printingStatus(), "",
		`{"machine_status":{"progress":3}}`,
		`{"machine_status":{"sub_status":2503}}`,
		`{"fans":{"box_fan":{"speed":255.0}},"print_status":{"state":"cancelled"}}`,
		`{"machine_status":{"sub_status":2504}}`,
		`{"machine_status":{"status":1,"sub_status":0}}`,
		`{"machine_status":{"progress":0},"print_status":{"filename":"","uuid":"","print_duration":0,"remaining_time_sec":0}}`,
	)

	for i, tree := range trees[2:] {
		want(t, tree, map[string]string{
			"/job/id": `"7f3c-job"`, "/job/outcome": `"cancelled"`, "/job/state": `"STOPPED"`,
			"/job/progress": "3",
		})

		if i == 0 && tree["/state"] != `"STOPPED"` {
			t.Errorf("/state = %s, want STOPPED while parking", tree["/state"])
		}
	}
}

func TestAPrintThatEndsWithNoWordStillEndsAndSaysNothingOfHow(t *testing.T) {
	trees := elegoocc2.ReplayTrees(printingStatus(), "",
		`{"machine_status":{"status":1,"sub_status":0}}`,
		`{"print_status":{"filename":"","uuid":""}}`,
	)

	last := trees[len(trees)-1]
	want(t, last, map[string]string{
		"/state": `"IDLE"`, "/job/id": `"7f3c-job"`, "/job/progress": "98",
		"/job/outcome": "", "/job/state": "",
	})
}

func TestAHintAfterAnEndWithNoWordNamesTheOutcome(t *testing.T) {
	// Idle overtook 2077 in the burst; "complete" still arrives last.
	trees := elegoocc2.ReplayTrees(printingStatus(), "",
		`{"machine_status":{"status":1,"sub_status":0}}`,
		`{"print_status":{"filename":"","uuid":""}}`,
		`{"machine_status":{"sub_status":2077}}`,
		`{"print_status":{"state":"complete"}}`,
	)

	want(t, trees[len(trees)-1], map[string]string{"/job/outcome": `"finished"`, "/job/state": `"FINISHED"`})
}

func TestTheNextPrintReplacesTheLatchedOne(t *testing.T) {
	steps := append([]string{}, finishBurst...)
	steps = append(steps,
		// 2026-12-03 04:20:14Z: file transfer, idle, printing, then the name.
		`{"machine_status":{"status":11,"sub_status":3000}}`,
		`{"machine_status":{"status":1,"sub_status":0}}`,
		`{"machine_status":{"status":2}}`,
		`{"machine_status":{"progress":0},"print_status":{"filename":"ECC2_0.4_x_Elegoo PLA _0.2_3h17m.gcode","print_duration":0,"remaining_time_sec":11812,"uuid":"5f56589c"}}`,
		`{"machine_status":{"sub_status":1405}}`,
		`{"print_status":{"remaining_time_sec":11760,"state":"printing"}}`,
	)

	trees := elegoocc2.ReplayTrees(printingStatus(), "", steps...)
	n := len(finishBurst)

	// Between "printing" and the file name the old print is not written
	// under a running state: a flush there would reopen it.
	gap := trees[n+3]
	want(t, gap, map[string]string{"/state": `"PRINTING"`, "/job/id": "", "/job/outcome": ""})

	last := trees[len(trees)-1]
	want(t, last, map[string]string{
		"/job/id": `"5f56589c"`, "/job/path": `"local/ECC2_0.4_x_Elegoo PLA _0.2_3h17m.gcode"`,
		"/job/state": `"PRINTING"`, "/job/outcome": "", "/job/time_remaining": "11760",
	})
}

func TestAStaleCompleteHintDoesNotEndTheNextPrint(t *testing.T) {
	// The merged status keeps state "complete" until the new print says
	// "printing"; the new print must not inherit it.
	status := printingStatus()
	status["print_status"].(map[string]any)["state"] = "complete"
	status["machine_status"] = map[string]any{"status": 1.0, "sub_status": 0.0}
	status["print_status"].(map[string]any)["filename"] = ""

	trees := elegoocc2.ReplayTrees(status, "",
		`{"machine_status":{"status":2,"sub_status":0}}`,
		`{"print_status":{"filename":"next.gcode","uuid":"next-1"}}`,
	)

	want(t, trees[len(trees)-1], map[string]string{
		"/job/id": `"next-1"`, "/job/outcome": "", "/job/state": `"PRINTING"`,
	})
}

func TestAnIdleCC2HoldingAFileNameStartsNoPrint(t *testing.T) {
	trees := elegoocc2.ReplayTrees(map[string]any{
		"machine_status": map[string]any{"status": 1.0, "sub_status": 0.0},
		"print_status":   map[string]any{"filename": "old.gcode", "uuid": "old-1", "state": "complete"},
	}, "")

	want(t, trees[0], map[string]string{"/job/outcome": "", "/job/state": ""})
}
