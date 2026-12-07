package elegoocc2_test

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the protocol's checksum
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/connectorapi/connectorapitest"
	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/fault"

	elegoocc2 "github.com/suhteevah/prusa-driver-cc2"
)

// Qualified is how an operator selects this driver when another module has
// registered the same bare name.
const Qualified = "com.github.aux.suhteevah.prusa-driver-cc2/elegoo-cc2"

// testLogger writes the driver's debug lines when CC2_TEST_LOG=1.
func testLogger() *slog.Logger {
	if os.Getenv("CC2_TEST_LOG") == "1" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}

	return nil
}

func endpointFor(p *fakePrinter) connectorapi.Endpoint {
	_, httpPort, _ := net.SplitHostPort(p.httpAddr)

	return connectorapi.Endpoint{
		Address: p.mqttAddr,
		Options: map[string]string{"serial": fakeSerial, "access_code": fakeAccessCode, "http_port": httpPort},
	}
}

func connect(t *testing.T, p *fakePrinter) connectorapi.Session {
	t.Helper()

	return connectWith(t, p, nil)
}

// connectWith connects with extra endpoint options.
func connectWith(t *testing.T, p *fakePrinter, options map[string]string) connectorapi.Session {
	t.Helper()

	d := elegoocc2.NewDriverForTest(2*time.Second, testLogger())

	ep := endpointFor(p)
	for k, v := range options {
		if ep.Options == nil {
			ep.Options = map[string]string{}
		}

		ep.Options[k] = v
	}

	s, err := d.Connect(t.Context(), ep, d.Baseline())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() { _ = s.Close() })

	return s
}

// TestContract runs the published conformance suite against the fake printer.
func TestContract(t *testing.T) {
	connectorapitest.RunDriverContract(t, func(t *testing.T) connectorapitest.Subject {
		p := startFakePrinter(t, false)

		return connectorapitest.Subject{
			Driver:      elegoocc2.NewDriverForTest(2*time.Second, testLogger()),
			Endpoint:    endpointFor(p),
			Connectable: true,
			SafeVerb:    elegoocc2.VerbSendStateInfo,
		}
	})
}

func TestTheDriverIsRegistered(t *testing.T) {
	for _, descriptor := range connectorapi.Descriptors() {
		if descriptor.Name() == elegoocc2.Type.String() {
			return
		}
	}

	t.Fatalf("%s registered nothing, so no host can build it", elegoocc2.Type)
}

func TestTheNameAnOperatorWrites(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("this binary carries no build info")
	}

	namespace, err := extension.NamespaceOf(info.Main.Path)
	if err != nil {
		t.Fatalf("no host can give %s a namespace: %v", info.Main.Path, err)
	}

	if qualified := namespace.String() + "/" + elegoocc2.Type.String(); qualified != Qualified {
		t.Fatalf("module %s registers as %q, and this driver documents %q", info.Main.Path, qualified, Qualified)
	}
}

func TestTheDeclaredDefaultIsTheOneTheCodeUses(t *testing.T) {
	for _, option := range elegoocc2.Doc().Options {
		if option.Key != "timeout" {
			continue
		}

		parsed, err := time.ParseDuration(option.Default)
		if err != nil || parsed != elegoocc2.DefaultTimeout {
			t.Fatalf("declared %q, code uses %s", option.Default, elegoocc2.DefaultTimeout)
		}

		return
	}

	t.Fatal("no timeout setting is declared")
}

func TestAConfigBlockThatCannotBeReadIsRefusedByCode(t *testing.T) {
	_, err := elegoocc2.New(connectorapi.Spec{Config: []byte(`{"timeout":"not a duration"}`)})
	if !fault.HasCode(err, elegoocc2.InvalidConfig.Code()) {
		t.Fatalf("the refusal is %v, want %s", err, elegoocc2.InvalidConfig.Code())
	}
}

func TestAConfigBlockTheDriverCanReadIsAccepted(t *testing.T) {
	if _, err := elegoocc2.New(connectorapi.Spec{Config: []byte(`{"timeout":"3s"}`)}); err != nil {
		t.Fatalf("a readable config block was refused: %v", err)
	}
}

func TestAPrinterThatDoesNotAnswerIsReportedByCode(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := listener.Addr().String()
	_ = listener.Close()

	_, err = elegoocc2.NewDriverForTest(time.Second, testLogger()).Connect(t.Context(),
		connectorapi.Endpoint{Address: addr, Options: map[string]string{"serial": fakeSerial}}, connectorapi.Set{})
	if !fault.HasCode(err, elegoocc2.DeviceUnreachable.Code()) {
		t.Fatalf("the failure is %v, want %s", err, elegoocc2.DeviceUnreachable.Code())
	}
}

func TestAWrongAccessCodeIsReportedByCode(t *testing.T) {
	p := startFakePrinter(t, false)
	endpoint := endpointFor(p)
	endpoint.Options["access_code"] = "000000"

	_, err := elegoocc2.NewDriverForTest(time.Second, testLogger()).Connect(t.Context(), endpoint, connectorapi.Set{})
	if !fault.HasCode(err, elegoocc2.AccessCodeRefused.Code()) {
		t.Fatalf("the failure is %v, want %s", err, elegoocc2.AccessCodeRefused.Code())
	}
}

// TestAPrinterInCloudModeIsNamed: the broker accepts the client and the
// registration is never answered, which is what a CC2 in cloud mode does.
func TestAPrinterInCloudModeIsNamed(t *testing.T) {
	p := startFakePrinter(t, true)

	_, err := elegoocc2.NewDriverForTest(time.Second, testLogger()).Connect(t.Context(), endpointFor(p), connectorapi.Set{})
	if !fault.HasCode(err, elegoocc2.CloudMode.Code()) {
		t.Fatalf("the failure is %v, want %s", err, elegoocc2.CloudMode.Code())
	}
}

func TestIdentityComesFromTheAttributes(t *testing.T) {
	s := connect(t, startFakePrinter(t, false))
	id := s.Identity()

	if id.Vendor != "Elegoo" || id.Model != "Centauri_Carbon_2" || id.Serial != fakeSerial ||
		id.Firmware != connectorapi.NewFirmwareLabel(fakeFirmware) || id.UnitUID != "elegoo-cc2:"+fakeSerial {
		t.Fatalf("identity %+v", id)
	}
}

// TestTheStateTreeIsPublished reads patches until the head, the bed and the
// CANVAS slots have all arrived.
func TestTheStateTreeIsPublished(t *testing.T) {
	s := connect(t, startFakePrinter(t, false))

	want := map[string]string{
		"/state":                     `"IDLE"`,
		"/tools/0/nozzle_temp":       "33",
		"/temperature/bed":           "30",
		"/speed":                     "100",
		"/tools/0/feeder/slot_count": "4",
		"/tools/0.1/active":          "true",
		"/tools/0.1/material_package_instance/package/material/abbreviation":             "\"PETG\"",
		"/tools/0.0/material_package_instance/package/material/primary_color/color_rgba": "\"#ff0000\"",
		"/tools/0.2/material_package_instance/package/material/abbreviation":             `""`,
	}

	got := readUntil(t, s, want, 5*time.Second)

	for path, value := range want {
		if got[path] != value {
			t.Errorf("%s = %s, want %s", path, got[path], value)
		}
	}
}

func TestASetTemperatureIsSentAndItsDeltaPublished(t *testing.T) {
	p := startFakePrinter(t, false)
	s := connect(t, p)

	result, err := s.Do(t.Context(), connectorapi.Command{
		Verb: elegoocc2.VerbNozzleTarget,
		Args: map[string]string{"nozzle_temperature": "215"},
	})
	if err != nil || !result.OK {
		t.Fatalf("do: %+v %v", result, err)
	}

	if !sentMethod(p, 1028, "extruder", 215.0) {
		t.Fatalf("method 1028 with extruder 215 was not sent: %+v", p.sent())
	}

	readUntil(t, s, map[string]string{"/tools/0/nozzle_target_temp": "215"}, 3*time.Second)
}

func TestARefusalIsAResultNotAnError(t *testing.T) {
	s := connect(t, startFakePrinter(t, false))

	result, err := s.Do(t.Context(), connectorapi.Command{
		Verb: elegoocc2.VerbSetSpeed, Args: map[string]string{"speed": "150"},
	})
	if err != nil {
		t.Fatalf("a refusal came back as an error: %v", err)
	}

	if result.OK || result.FaultCode != elegoocc2.PrinterRefused.Code().String() ||
		!strings.Contains(result.MachineReason, "1010") {
		t.Fatalf("result %+v", result)
	}
}

func TestStartPrintSendsPrinterCheckAndAnEmptySlotMap(t *testing.T) {
	p := startFakePrinter(t, false)
	s := connect(t, p)

	result, err := s.Do(t.Context(), connectorapi.Command{
		Verb: elegoocc2.VerbStartPrint, Args: map[string]string{"path": "local/benchy.gcode"},
	})
	if err != nil || !result.OK {
		t.Fatalf("do: %+v %v", result, err)
	}

	for _, req := range p.sent() {
		if req.Method != 1020 {
			continue
		}

		cfg, _ := req.Params["config"].(map[string]any)
		slots, _ := cfg["slot_map"].([]any)

		if req.Params["filename"] != "benchy.gcode" || req.Params["storage_media"] != "local" ||
			cfg["printer_check"] != true || slots == nil || len(slots) != 0 {
			t.Fatalf("start print params %+v", req.Params)
		}

		return
	}

	t.Fatal("method 1020 was not sent")
}

func TestStartPrintSendsATrayForEveryFilament(t *testing.T) {
	p := startFakePrinter(t, false)
	// Placement is what is tested here, so the colour check is off.
	s := connectWith(t, p, map[string]string{"colour_max_de": "off"})

	// The sample job asks for PLA white, PLA black and PETG red; the CANVAS holds PLA
	// red in tray 0 and PETG green in tray 1, trays 2 and 3 empty. Both PLAs can
	// only go to tray 0 and the PETG to tray 1.
	result, err := s.Do(t.Context(), connectorapi.Command{
		Verb: elegoocc2.VerbStartPrint, Args: map[string]string{"path": "local/ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode"},
	})
	if err != nil || !result.OK {
		t.Fatalf("do: %+v %v", result, err)
	}

	for _, req := range p.sent() {
		if req.Method != 1020 {
			continue
		}

		cfg, _ := req.Params["config"].(map[string]any)
		slots, _ := cfg["slot_map"].([]any)

		want := []map[string]float64{
			{"t": 0, "canvas_id": 0, "tray_id": 0},
			{"t": 1, "canvas_id": 0, "tray_id": 0},
			{"t": 2, "canvas_id": 0, "tray_id": 1},
		}

		if len(slots) != len(want) {
			t.Fatalf("slot_map %+v", slots)
		}

		for i, w := range want {
			item, _ := slots[i].(map[string]any)
			for k, v := range w {
				if item[k] != v {
					t.Fatalf("slot_map[%d] = %+v, want %+v", i, item, w)
				}
			}
		}

		return
	}

	t.Fatal("method 1020 was not sent")
}

func TestUploadSendsRangedChunksWithTheChecksum(t *testing.T) {
	p := startFakePrinter(t, false)
	s := connect(t, p)

	transfers, ok := connectorapi.Uploads(s)
	if !ok {
		t.Fatal("the session has no Transfers")
	}

	payload := bytes.Repeat([]byte("G1 X10 Y10\n"), 200_000) // ~2.2 MB: three chunks
	sum := md5.Sum(payload)                                  //nolint:gosec

	var last connectorapi.Progress

	err := transfers.Send(t.Context(), connectorapi.Upload{
		Path:     "local/big.gcode",
		Content:  memContent(payload),
		Progress: func(pr connectorapi.Progress) { last = pr },
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	got := p.received()
	if len(got) != 3 {
		t.Fatalf("%d chunks, want 3", len(got))
	}

	var joined []byte
	for _, chunk := range got {
		if chunk.headers.Get("X-File-MD5") != hex.EncodeToString(sum[:]) || chunk.headers.Get("X-File-Name") != "big.gcode" {
			t.Fatalf("chunk headers %v", chunk.headers)
		}

		joined = append(joined, chunk.body...)
	}

	if !bytes.Equal(joined, payload) {
		t.Fatal("the chunks do not reassemble to the file")
	}

	if got[1].headers.Get("Content-Range") != "bytes 1048576-2097151/2200000" {
		t.Fatalf("second Content-Range %q", got[1].headers.Get("Content-Range"))
	}

	if last.Sent != int64(len(payload)) || last.Warning == "" {
		t.Fatalf("last progress %+v", last)
	}
}

func TestStateWords(t *testing.T) {
	cases := []struct {
		status, sub int
		want        connectorapi.StateName
	}{
		{1, 0, "IDLE"}, {2, 0, "PRINTING"}, {2, 1045, "PRINTING"}, {2, 2501, "PAUSED"},
		{2, 2077, "FINISHED"}, {2, 2503, "STOPPED"}, {14, 0, "ERROR"}, {10, 2801, "BUSY"}, {0, 0, "BUSY"},
	}

	for _, c := range cases {
		if got := elegoocc2.StateWord(c.status, c.sub); got != c.want {
			t.Errorf("status %d/%d = %s, want %s", c.status, c.sub, got, c.want)
		}
	}
}

func TestSpeedModes(t *testing.T) {
	for percent, want := range map[int]int{10: 0, 50: 0, 75: 0, 76: 1, 100: 1, 150: 2, 175: 2, 200: 3, 999: 3} {
		if got := elegoocc2.SpeedModeFor(percent); got != want {
			t.Errorf("%d%% = mode %d, want %d", percent, got, want)
		}
	}
}

func TestDeepMergeReplacesExceptionStatusWhole(t *testing.T) {
	base := map[string]any{"machine_status": map[string]any{"status": 2.0, "progress": 10.0}, "exception_status": []any{1.0}}
	out := elegoocc2.DeepMerge(base, map[string]any{"machine_status": map[string]any{"progress": 11.0}, "exception_status": []any{}})

	ms := out["machine_status"].(map[string]any)
	if ms["status"] != 2.0 || ms["progress"] != 11.0 || len(out["exception_status"].([]any)) != 0 {
		t.Fatalf("merged %+v", out)
	}

	if base["machine_status"].(map[string]any)["progress"] != 10.0 {
		t.Fatal("the merge changed its input")
	}
}

func TestStoragePaths(t *testing.T) {
	for in, want := range map[string][2]string{
		"local/a.gcode": {"local", "a.gcode"}, "/local/a.gcode": {"local", "a.gcode"},
		"u-disk/x/b.gcode": {"u-disk", "x/b.gcode"}, "c.gcode": {"local", "c.gcode"},
	} {
		storage, name := elegoocc2.SplitStorage(in)
		if storage != want[0] || name != want[1] {
			t.Errorf("%s = %s, %s", in, storage, name)
		}
	}
}

func TestAPrintingStatusWritesTheJob(t *testing.T) {
	got := elegoocc2.TelemetryOf(map[string]any{
		"machine_status": map[string]any{"status": 2.0, "sub_status": 0.0, "progress": 42.0},
		"print_status": map[string]any{"filename": "benchy.gcode", "uuid": "abc-123",
			"print_duration": 600.0, "remaining_time_sec": 900.0},
	}, "")

	want := map[string]string{
		"/state": `"PRINTING"`, "/job/id": `"abc-123"`, "/job/path": `"local/benchy.gcode"`,
		"/job/progress": "42", "/job/time_printing": "600", "/job/time_remaining": "900",
	}

	for path, value := range want {
		if got[path] != value {
			t.Errorf("%s = %s, want %s", path, got[path], value)
		}
	}

	if _, ok := got["/tools/0/feeder/slot_count"]; ok {
		t.Error("a CANVAS not read yet was reported")
	}
}

// readUntil reads patches until every wanted path holds its value.
func readUntil(t *testing.T, s connectorapi.Session, want map[string]string, within time.Duration) map[string]string {
	t.Helper()

	got := map[string]string{}
	deadline := time.After(within)

	for {
		done := true

		for path, value := range want {
			if got[path] != value {
				done = false
			}
		}

		if done {
			return got
		}

		select {
		case patch, ok := <-s.State():
			if !ok {
				t.Fatalf("the state channel closed; have %v", got)
			}

			got[patch.Path] = string(patch.Value)
		case <-deadline:
			t.Fatalf("timed out; have %v", got)
		}
	}
}

func sentMethod(p *fakePrinter, method int, key string, value any) bool {
	for _, req := range p.sent() {
		if req.Method == method && req.Params[key] == value {
			return true
		}
	}

	return false
}

type memContent []byte

func (m memContent) Size() int64 { return int64(len(m)) }

func (m memContent) Open(_ context.Context, offset int64) (io.ReadCloser, error) {
	if offset >= int64(len(m)) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}

	return io.NopCloser(bytes.NewReader(m[offset:])), nil
}

// With the colour check on (the default), the sample job's white and black on a red
// tray are refused and nothing is sent to start.
func TestStartPrintRefusesColoursThatAreNotLoaded(t *testing.T) {
	p := startFakePrinter(t, false)
	s := connect(t, p)

	result, err := s.Do(t.Context(), connectorapi.Command{
		Verb: elegoocc2.VerbStartPrint, Args: map[string]string{"path": "local/ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode"},
	})
	if err != nil || result.OK || result.FaultCode != elegoocc2.ColourNotLoaded.Code().String() {
		t.Fatalf("do: %+v %v", result, err)
	}

	if !strings.Contains(result.MachineReason, "filament 1 #FFFFFF") {
		t.Fatalf("reason %q does not name the white filament", result.MachineReason)
	}

	for _, req := range p.sent() {
		if req.Method == 1020 {
			t.Fatal("a start was sent despite the refusal")
		}
	}
}
