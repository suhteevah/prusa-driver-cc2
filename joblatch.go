package elegoocc2

import (
	"encoding/json"
	"log/slog"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// How a print's end reaches the host, and why it is latched here.
//
// The CC2 ends a print in one burst of api_status messages, a few
// milliseconds apart (journal, 2026-12-01 and 2026-12-02, every end alike):
//
//	{"machine_status":{"sub_status":2077}}                       finished
//	{"machine_status":{"progress":0},"print_status":{"filename":"","uuid":"",...}}
//	{"machine_status":{"status":1,"sub_status":0}}                idle
//	{"machine_status":{"progress":100},"print_status":{"state":"complete",...}}
//
// A cancel is 2503, print_status.state "cancelled", about 9 s of parking, 2504,
// then idle and the cleared filename, in either order (the broker reorders
// messages within a burst).
//
// The host reads the state tree on a two-second tick, not the patch stream,
// and closes a print only from a tree that holds the print's id, a state that
// is not running and the outcome together. Read straight off the merged
// status, FINISHED and the outcome live for about 7 ms and the job id is gone
// in the same burst, so no tick ever saw the end: every finished print stayed
// PRINTING at 99 % until something else closed it as "unknown".
//
// So the print is latched, the way the xBuddy driver latches its outcome: its
// identity and last readings are held from the moment the CC2 names it while
// printing, the first terminal word decides the outcome, and both stay in the
// tree after the CC2 clears the filename and goes idle, until a different
// print starts.

// printHints are print_status.state words that say how a print ended. They
// are read only when the word changes, because the merged status keeps the
// last one after the print.
//
//nolint:gochecknoglobals // a lookup table, read-only after init.
var printHints = map[string]connectorapi.JobOutcome{
	"complete":  connectorapi.JobFinished,
	"cancelled": connectorapi.JobCancelled,
}

// outcomeWords is the state word a print keeps at /job/state for an outcome.
//
//nolint:gochecknoglobals // a lookup table, read-only after init.
var outcomeWords = map[connectorapi.JobOutcome]connectorapi.StateName{
	connectorapi.JobFinished:  stateFinished,
	connectorapi.JobCancelled: stateStopped,
	connectorapi.JobFailed:    stateError,
}

// printLatch is the print the CC2 named last. The pump owns it.
type printLatch struct {
	id, path, name string
	readings       map[string]json.RawMessage // progress and times, as last written while it ran
	outcome        connectorapi.JobOutcome
	ended          bool
	lastHint       string

	log *slog.Logger
}

// jobReadings are the job paths copied from the live tree while the print
// runs and held after it ends.
//
//nolint:gochecknoglobals // a fixed list, read-only after init.
var jobReadings = []string{
	connectorapi.JobProgressPath, connectorapi.JobTimePrintingPath, connectorapi.JobTimeRemainingPath,
}

func newPrintLatch(log *slog.Logger) *printLatch {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &printLatch{log: log}
}

// apply reads one merged status, moves the latch, and writes the latched print
// into out, the tree telemetry built from the same status.
func (p *printLatch) apply(status map[string]any, out map[string]json.RawMessage) {
	machine := obj(status, "machine_status")
	job := obj(status, "print_status")

	word := connectorapi.StateName("")
	if code, ok := num(machine, "status"); ok {
		sub, _ := num(machine, "sub_status")
		word = stateWord(int(code), int(sub))
	}

	filename, _ := job["filename"].(string)
	uuid, _ := job["uuid"].(string)

	hint, _ := job["state"].(string)
	hintChanged := hint != p.lastHint
	p.lastHint = hint

	key := uuid
	if key == "" {
		key = filename
	}

	printing := word == statePrinting || word == statePaused

	// A print starts when the CC2 names a file while it prints: a different
	// one, or the same one again after the last one ended.
	if filename != "" && (word == statePrinting || word == statePaused || word == stateFinished ||
		word == stateStopped) && (key != p.id || (p.ended && printing)) {
		p.log.Debug("latch: print named", "id", key, "path", "local/"+filename, "replaces", p.id, "replaced_ended", p.ended)
		*p = printLatch{
			id: key, path: "local/" + filename, name: filename,
			readings: map[string]json.RawMessage{}, lastHint: hint, log: p.log,
		}
		hintChanged = false
	}

	if p.id == "" {
		return // no print named in this session
	}

	// The CC2 says it prints again but has not named the file yet (a few
	// milliseconds at a start). The old print is not written under a running
	// state: the host would read it as that print starting over.
	if p.ended && printing && filename == "" {
		return
	}

	if !p.ended && filename != "" && key == p.id {
		for _, path := range jobReadings {
			if raw, ok := out[path]; ok {
				p.readings[path] = raw
			}
		}
	}

	p.observeEnd(word, filename, hint, hintChanged)
	p.write(word, out)
}

// observeEnd records how the print ended. The first terminal word wins; a
// hint arriving after an end with no word still names it, since the CC2 sends
// "complete" last.
func (p *printLatch) observeEnd(word connectorapi.StateName, filename, hint string, hintChanged bool) {
	outcome := connectorapi.JobOutcome("")

	switch word {
	case stateFinished:
		outcome = connectorapi.JobFinished
	case stateStopped:
		outcome = connectorapi.JobCancelled
	case stateError:
		outcome = connectorapi.JobFailed
	}

	if outcome == "" && hintChanged {
		outcome = printHints[hint]
	}

	if outcome != "" && p.outcome == "" {
		p.outcome = outcome
		p.log.Info("latch: print outcome", "id", p.id, "outcome", outcome, "word", word, "hint", hint)
	}

	// The print is over once the CC2 is idle or has let go of the file. A
	// terminal word alone does not end it: STOPPED is held for the parking
	// moves, and the print's readings still count until the CC2 lets go.
	if !p.ended && (word == stateIdle || filename == "") {
		p.ended = true
		p.log.Info("latch: print ended", "id", p.id, "outcome", p.outcome, "word", word)
	}
}

// write puts the latched print in out.
func (p *printLatch) write(word connectorapi.StateName, out map[string]json.RawMessage) {
	put := func(path string, value any) {
		if raw, err := json.Marshal(value); err == nil {
			out[path] = raw
		}
	}

	put(connectorapi.JobIDPath, p.id)
	put(connectorapi.JobPathPath, p.path)
	put(pathJobName, p.name)

	for path, raw := range p.readings {
		out[path] = raw
	}

	if p.outcome == connectorapi.JobFinished {
		put(connectorapi.JobProgressPath, 100)
		put(connectorapi.JobTimeRemainingPath, 0)
	}

	if p.outcome != "" {
		put(connectorapi.JobOutcomePath, p.outcome)
	}

	switch {
	case p.outcome != "":
		put(connectorapi.JobStatePath, string(outcomeWords[p.outcome]))
	case !p.ended && (word == statePrinting || word == statePaused):
		put(connectorapi.JobStatePath, string(word))
	}
}
