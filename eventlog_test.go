package elegoocc2

import (
	"encoding/json"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// lineRE is the Buddy firmware syslog form the Prusa printer logs module reads.
var lineRE = regexp.MustCompile(
	`^<(\d+)>1 - ([0-9a-f]{2}(?::[0-9a-f]{2}){5}) elegoo-cc2 (\S+) - \[metrics@64164 v="5" msg="(\d+)" tm="(\d+)"\] (.*)$`)

// listen answers a UDP address and a function reading the lines sent to it.
func listen(t *testing.T) (string, func(n int) []string) {
	t.Helper()

	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	read := func(n int) []string {
		var out []string

		buf := make([]byte, 4096)

		for range n {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))

			got, _, err := conn.ReadFrom(buf)
			if err != nil {
				t.Fatalf("read line %d of %d: %v (have %q)", len(out)+1, n, err, out)
			}

			out = append(out, string(buf[:got]))
		}

		return out
	}

	return conn.LocalAddr().String(), read
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)

	return b
}

func TestEventLogLineIsTheBuddySyslogForm(t *testing.T) {
	addr, read := listen(t)
	e := newEventLog(addr, "aa:bb:cc:00:11:22", nil)

	defer e.close()

	e.send(sevWarning, "State", "state PRINTING -> ERROR\nsecond line")
	e.send(sevInfo, "Canvas", "feeding tray 2")

	lines := read(2)

	m := lineRE.FindStringSubmatch(lines[0])
	if m == nil {
		t.Fatalf("line not in the module's form: %q", lines[0])
	}

	if m[1] != "12" || m[2] != "aa:bb:cc:00:11:22" || m[3] != "State" || m[4] != "1" {
		t.Errorf("header = pri %s mac %s component %s seq %s", m[1], m[2], m[3], m[4])
	}

	if m[6] != "state PRINTING -> ERROR second line" {
		t.Errorf("text = %q", m[6])
	}

	if m2 := lineRE.FindStringSubmatch(lines[1]); m2 == nil || m2[4] != "2" || m2[1] != "14" {
		t.Errorf("second line = %q", lines[1])
	}
}

func TestEventLogCutsLongText(t *testing.T) {
	addr, read := listen(t)
	e := newEventLog(addr, derivedMAC("X"), nil)

	defer e.close()

	e.send(sevError, "Fault", strings.Repeat("a", 3000))

	got := read(1)[0]
	if len(got) > 1024 {
		t.Errorf("datagram is %d bytes", len(got))
	}
}

func TestEventLogOffSendsNothingAndIsSafe(t *testing.T) {
	for _, dest := range []string{"", "off", "OFF"} {
		e := newEventLog(dest, "02:00:00:00:00:01", nil)
		if e != nil {
			t.Fatalf("dest %q gave a log", dest)
		}

		// A nil log takes every call.
		e.send(sevInfo, "State", "x")
		e.diff(nil, map[string]json.RawMessage{pathState: raw("IDLE")})
		e.feeding(-1, 1)
		e.exception(nil, []any{1})
		e.close()
	}
}

func TestEventLogDiffWritesStateAndJob(t *testing.T) {
	addr, read := listen(t)
	e := newEventLog(addr, "02:00:00:00:00:01", nil)

	defer e.close()

	idle := map[string]json.RawMessage{pathState: raw("IDLE")}
	printing := map[string]json.RawMessage{
		pathState:              raw("PRINTING"),
		connectorapi.JobIDPath: raw("job-1"),
		pathJobName:            raw("benchy.gcode"),
	}
	finished := map[string]json.RawMessage{
		pathState:                   raw("IDLE"),
		connectorapi.JobIDPath:      raw("job-1"),
		pathJobName:                 raw("benchy.gcode"),
		connectorapi.JobOutcomePath: raw(string(connectorapi.JobFinished)),
	}

	e.diff(nil, idle)
	e.diff(idle, idle) // nothing
	e.diff(idle, printing)
	e.diff(printing, printing) // nothing
	e.diff(printing, finished)

	var texts []string
	for _, l := range read(5) {
		texts = append(texts, lineRE.FindStringSubmatch(l)[6])
	}

	want := []string{
		"state IDLE",
		"state IDLE -> PRINTING",
		"print started: benchy.gcode",
		"state PRINTING -> IDLE",
		"print ended FINISHED: benchy.gcode",
	}

	for i := range want {
		if texts[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, texts[i], want[i])
		}
	}
}

func TestEventLogFeedingAndExceptions(t *testing.T) {
	addr, read := listen(t)
	e := newEventLog(addr, "02:00:00:00:00:01", nil)

	defer e.close()

	e.feeding(-1, 0)
	e.feeding(0, -1) // the moment between trays: nothing
	e.feeding(-1, 2)
	e.exception(nil, []any{})                             // nothing
	e.exception([]any{}, []any{float64(812)})             // raised
	e.exception([]any{float64(812)}, []any{float64(812)}) // same: nothing
	e.exception([]any{float64(812)}, []any{})             // cleared

	var got []string

	for _, l := range read(4) {
		m := lineRE.FindStringSubmatch(l)
		got = append(got, m[3]+": "+m[6])
	}

	want := []string{
		"Canvas: feeding tray 1",
		"Canvas: feeding tray 3",
		"Fault: printer exception: [812]",
		"Fault: printer exception cleared",
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestMACs(t *testing.T) {
	a, b := derivedMAC("F01FAKESERIAL01"), derivedMAC("F01FAKESERIAL01")
	if a != b || normalMAC(a) != a {
		t.Fatalf("derived %q %q not stable or not normal", a, b)
	}

	hw, _ := net.ParseMAC(a)
	if hw[0]&0x02 == 0 || hw[0]&0x01 != 0 {
		t.Errorf("derived %q is not locally administered unicast", a)
	}

	if derivedMAC("F01FAKESERIAL02") == a {
		t.Error("two serials, one MAC")
	}

	for in, want := range map[string]string{
		"AA:BB:CC:00:11:22": "aa:bb:cc:00:11:22",
		"de-ad-be-ef-00-01": "de:ad:be:ef:00:01",
		"192.0.2.20":        "",
		"":                  "",
	} {
		if got := normalMAC(in); got != want {
			t.Errorf("normalMAC(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseTargetEventLogOptions(t *testing.T) {
	tg, err := parseTarget(connectorapi.Endpoint{Address: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}

	if tg.syslog != defaultSyslog || tg.mac != "" {
		t.Errorf("defaults: syslog %q mac %q", tg.syslog, tg.mac)
	}

	tg, _ = parseTarget(connectorapi.Endpoint{Address: "192.0.2.10", Options: map[string]string{
		optionMAC: "AA:BB:CC:00:11:22", optionSyslog: "off",
	}})

	if tg.syslog != "off" || tg.mac != "aa:bb:cc:00:11:22" {
		t.Errorf("options: syslog %q mac %q", tg.syslog, tg.mac)
	}
}
