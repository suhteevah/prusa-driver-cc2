package elegoocc2

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// NewDriverForTest builds a driver with short liveness numbers, so a test does
// not wait 500 ms between requests or 5 s for a registration that never comes.
func NewDriverForTest(timeout time.Duration, log *slog.Logger) *Driver {
	d := newDriver(timeout, liveness{
		heartbeat:  200 * time.Millisecond,
		deadline:   2 * time.Second,
		register:   time.Second,
		requestGap: -1,
	})

	if log != nil {
		d.log = log
	}

	return d
}

// Exported for the table tests.
var (
	StateWord    = stateWord
	SpeedModeFor = speedModeFor
	DeepMerge    = deepMerge
	SplitStorage = splitStoragePath
)

// TelemetryOf runs the telemetry mapping with a CANVAS reading decoded from raw
// JSON, or with no CANVAS read yet when raw is empty.
func TelemetryOf(status map[string]any, canvasJSON string) map[string]string {
	var reading canvasReading

	if canvasJSON != "" {
		var info canvasInfo
		if err := jsonUnmarshal(canvasJSON, &info); err != nil {
			panic(err)
		}

		reading.info = &info
	}

	out := map[string]string{}
	for path, raw := range telemetry(status, reading) {
		out[path] = string(raw)
	}

	return out
}

func jsonUnmarshal(text string, into any) error { return json.Unmarshal([]byte(text), into) }

// ReplayTrees runs the pump's mapping over an initial status and a list of
// api_status result deltas (JSON objects), the way the pump does: each delta
// is merged, then the tree is built with the print latch and the slot
// odometer. It returns the tree after each step, the initial one first.
func ReplayTrees(initial map[string]any, canvasJSON string, deltas ...string) []map[string]string {
	var reading canvasReading

	if canvasJSON != "" {
		var info canvasInfo
		if err := jsonUnmarshal(canvasJSON, &info); err != nil {
			panic(err)
		}

		reading.info = &info
	}

	latch := newPrintLatch(nil)
	odometer := newSlotOdometer(1764700000, nil)
	odometer.feedingFromCanvas(reading)

	status := initial
	odometer.sample(status)

	tree := func() map[string]string {
		next := telemetry(status, reading)
		latch.apply(status, next)
		odometer.write(connectorapi.HeadID(0), next)

		out := map[string]string{}
		for path, raw := range next {
			out[path] = string(raw)
		}

		return out
	}

	trees := []map[string]string{tree()}

	for _, text := range deltas {
		var parsed map[string]any
		if err := jsonUnmarshal(text, &parsed); err != nil {
			panic(err)
		}

		odometer.feedingFromDelta(parsed)
		delete(parsed, "canvas_info")

		status = deepMerge(status, parsed)
		odometer.sample(status)
		trees = append(trees, tree())
	}

	return trees
}
