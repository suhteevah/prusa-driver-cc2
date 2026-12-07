package elegoocc2

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// The printer's event log, sent where Prusa printers send theirs.
//
// The CC2 keeps its own log to itself: in LAN-only mode there is no way to
// read Klipper's log. What the driver sees is the next best thing: the state
// it moves through, the prints it starts and ends, the CANVAS tray that feeds
// the head, the printer's exceptions, and the link coming and going. Those
// are written as RFC 5424 syslog lines in the form Buddy firmware uses, to the
// Prusa printer logs module (buddy-debug-logs), which shows them on its page
// and on the printer's Logs tab:
//
//	<PRI>1 - <mac> elegoo-cc2 <component> - [metrics@64164 v="5" msg="<seq>" tm="<us>"] <text>
//
// The module names a printer by MAC and matches the MAC against the printer's
// /network/wifi_mac, which the session publishes. The CC2 reports no MAC of
// its own, so the endpoint option mac gives the real one, and without it a
// locally administered MAC is made from the serial, stable across restarts.
//
// Sending is best effort: UDP, one datagram per line, an error is logged at
// debug and dropped, and nothing waits on it.

const (
	// optionMAC is the endpoint option naming the printer's Wi-Fi MAC.
	optionMAC = "mac"
	// optionSyslog is the endpoint option naming where lines go, host:port,
	// or "off".
	optionSyslog = "syslog"
	// optionColourMaxDE is the start-print colour check's limit (slotmap.go).
	optionColourMaxDE = "colour_max_de"
	// defaultColourMaxDE refuses yellow on an orange tray but lets a red the
	// designer picked run on the farm's red.
	defaultColourMaxDE = 30
	// defaultSyslog is the module's syslog port inside the host's container.
	defaultSyslog = "127.0.0.1:13514"

	pathWifiMAC  = "/network/wifi_mac"
	pathWifiIPv4 = "/network/wifi_ipv4"

	// syslogFacility is "user-level messages".
	syslogFacility = 1
	// maxEventText keeps a line well inside the module's 1 KiB text bound.
	maxEventText = 480
)

// Severities written, RFC 5424.
const (
	sevError   = 3
	sevWarning = 4
	sevNotice  = 5
	sevInfo    = 6
)

// eventLog writes the session's events. A nil eventLog writes nothing.
type eventLog struct {
	mu    sync.Mutex
	conn  net.Conn
	mac   string
	seq   uint64
	start time.Time
	log   *slog.Logger
}

// newEventLog dials dest over UDP. dest "off" or "" turns the log off, and a
// dest that does not dial is logged and turns it off too.
func newEventLog(dest, mac string, log *slog.Logger) *eventLog {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	dest = strings.TrimSpace(dest)
	if dest == "" || strings.EqualFold(dest, "off") {
		log.Debug("eventlog: off")

		return nil
	}

	conn, err := net.Dial("udp", dest)
	if err != nil {
		log.Warn("eventlog: cannot dial, the printer's events are not sent", "dest", dest, "error", err)

		return nil
	}

	log.Debug("eventlog: on", "dest", dest, "mac", mac)

	return &eventLog{conn: conn, mac: mac, start: time.Now(), log: log}
}

// line formats one datagram.
func (e *eventLog) line(severity int, component, text string, seq uint64, tmUS int64) string {
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}

		return r
	}, text)

	if len(text) > maxEventText {
		text = text[:maxEventText] + "..."
	}

	return fmt.Sprintf("<%d>1 - %s elegoo-cc2 %s - [metrics@64164 v=\"5\" msg=\"%d\" tm=\"%d\"] %s",
		syslogFacility*8+severity, e.mac, component, seq, tmUS, text)
}

// send writes one line.
func (e *eventLog) send(severity int, component, text string) {
	if e == nil {
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.conn == nil {
		// Closed: the session ended while the pump still had a line.
		return
	}

	e.seq++
	msg := e.line(severity, component, text, e.seq, time.Since(e.start).Microseconds())

	if _, err := e.conn.Write([]byte(msg)); err != nil {
		e.log.Debug("eventlog: send failed", "error", err)

		return
	}

	e.log.Debug("eventlog: sent", "component", component, "severity", severity, "text", text)
}

// close releases the socket. It is idempotent.
func (e *eventLog) close() {
	if e == nil {
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.conn != nil {
		_ = e.conn.Close()
		e.conn = nil
	}
}

// diff writes the events between two published states.
func (e *eventLog) diff(prev, next map[string]json.RawMessage) {
	if e == nil {
		return
	}

	was, now := text(prev[pathState]), text(next[pathState])
	if now != "" && now != was {
		severity := sevInfo
		if now == string(stateError) || now == string(stateStopped) {
			severity = sevWarning
		}

		if was == "" {
			e.send(severity, "State", "state "+now)
		} else {
			e.send(severity, "State", "state "+was+" -> "+now)
		}
	}

	name := text(next[pathJobName])
	if name == "" {
		name = text(next[connectorapi.JobPathPath])
	}

	if id := string(next[connectorapi.JobIDPath]); id != "" && id != "null" && id != string(prev[connectorapi.JobIDPath]) &&
		text(next[connectorapi.JobOutcomePath]) == "" {
		e.send(sevNotice, "Job", "print started: "+name)
	}

	if outcome := text(next[connectorapi.JobOutcomePath]); outcome != "" && outcome != text(prev[connectorapi.JobOutcomePath]) {
		severity := sevNotice
		if outcome != string(connectorapi.JobFinished) {
			severity = sevWarning
		}

		e.send(severity, "Job", "print ended "+strings.ToUpper(outcome)+": "+name)
	}
}

// feeding writes a CANVAS tray change; -1, the moment between two trays, is
// left out.
func (e *eventLog) feeding(from, to int) {
	if e == nil || to < 0 {
		return
	}

	if from < 0 {
		e.send(sevInfo, "Canvas", fmt.Sprintf("feeding tray %d", to+1))

		return
	}

	e.send(sevInfo, "Canvas", fmt.Sprintf("feeding tray %d (was %d)", to+1, from+1))
}

// exception writes a change of the printer's exception_status.
func (e *eventLog) exception(prev, next any) {
	if e == nil {
		return
	}

	was, _ := json.Marshal(prev)
	now, _ := json.Marshal(next)

	if string(was) == string(now) {
		return
	}

	if empty(next) {
		if !empty(prev) {
			e.send(sevNotice, "Fault", "printer exception cleared")
		}

		return
	}

	e.send(sevError, "Fault", "printer exception: "+string(now))
}

// empty is true for a missing, null, empty or all-zero exception value.
func empty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case []any:
		return len(t) == 0
	case map[string]any:
		for _, item := range t {
			if !empty(item) {
				return false
			}
		}

		return true
	case float64:
		return t == 0
	case string:
		return t == ""
	case bool:
		return !t
	}

	return false
}

// text reads a JSON string value, "" for anything else.
func text(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}

	return s
}

// derivedMAC is a locally administered unicast MAC made from the serial.
func derivedMAC(serial string) string {
	sum := sha256.Sum256([]byte("elegoo-cc2:" + serial))
	sum[0] = (sum[0] | 0x02) &^ 0x01

	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", sum[0], sum[1], sum[2], sum[3], sum[4], sum[5])
}

// normalMAC reads a MAC with colons or hyphens, any case, and answers it in
// lower case with colons, or "" when it is not one.
func normalMAC(mac string) string {
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 {
		return ""
	}

	return hw.String()
}
