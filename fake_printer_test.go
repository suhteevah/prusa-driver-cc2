package elegoocc2_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

const (
	fakeSerial     = "F01FAKESERIAL00"
	fakeAccessCode = "424242"
	fakeFirmware   = "02.01.00.00"
)

// fakeStatus is the idle status method 1002 answered on a real CC2, firmware
// 02.01.00.00, as one of the community sources recorded it.
const fakeStatus = `{"external_device":{"camera":true,"type":"0303","u_disk":false},
 "extruder":{"filament_detect_enable":1,"filament_detected":0,"target":0,"temperature":33},
 "fans":{"aux_fan":{"speed":0.0},"box_fan":{"speed":0.0},"controller_fan":{"speed":0.0},"fan":{"speed":0.0},"heater_fan":{"speed":0.0}},
 "gcode_move":{"extruder":0.0,"speed":1500,"speed_mode":1,"x":5.0,"y":5.0,"z":0.1574},
 "heater_bed":{"target":0,"temperature":30},
 "led":{"status":1},
 "machine_status":{"exception_status":[],"progress":0,"status":1,"sub_status":0,"sub_status_reason_code":0},
 "print_status":{"bed_mesh_detect":false,"current_layer":0,"enable":false,"filament_detect":false,"filename":"","print_duration":0,"remaining_time_sec":0,"state":"","total_duration":0,"uuid":""},
 "tool_head":{"homed_axes":""},
 "ztemperature_sensor":{"measured_max_temperature":0,"measured_min_temperature":0,"temperature":27}}`

const fakeCanvas = `{"active_canvas_id":0,"active_tray_id":1,"auto_refill":false,
 "canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[
  {"tray_id":0,"brand":"Generic","filament_type":"PLA","filament_name":"PLA","filament_color":"#FF0000","min_nozzle_temp":190,"max_nozzle_temp":230,"status":1},
  {"tray_id":1,"brand":"ELEGOO","filament_type":"PETG","filament_name":"PETG PRO","filament_color":"#00ff00","min_nozzle_temp":230,"max_nozzle_temp":260,"status":2},
  {"tray_id":2,"brand":"Generic","filament_type":"PLA","filament_name":"PLA","filament_color":"#0000FF","min_nozzle_temp":190,"max_nozzle_temp":230,"status":0},
  {"tray_id":3,"brand":"Generic","filament_type":"TPU","filament_name":"TPU","filament_color":"#000000","min_nozzle_temp":210,"max_nozzle_temp":240,"status":0}]}]}`

// fakeSample and fakeFileList are captured from a CC2 on 02.01.01.13, trimmed
// to two files.
const fakeSample = `{"color_map":[{"color":"#FFFFFF","name":"PLA","t":0},{"color":"#000000","name":"PLA","t":1},` +
	`{"color":"#FF0000","name":"PETG","t":2}],"create_time":2145799770,"error_code":0,` +
	`"filename":"ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode","last_print_time":0,"layer":17,"print_time":1210,` +
	`"size":931959,"total_filament_used":7.98,"total_print_times":0}`

const fakeFileList = `{"error_code":0,"offset":0,"total":2,"file_list":[` +
	`{"color_map":[{"color":"#FFFFFF","name":"PLA","t":0}],"create_time":2145799770,` +
	`"filename":"ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode","layer":17,"print_time":1210,"size":931959,` +
	`"total_filament_used":7.98,"type":"file"},` +
	`{"color_map":[{"color":"#FFFFFF","name":"PLA","t":0}],"create_time":1796103799,` +
	`"filename":"Ultimate 3D Printing Torture Test-1.gcode","layer":298,"print_time":2686,"size":2326789,` +
	`"total_filament_used":13.07,"type":"file"}]}`

// fakeThumbnailB64 is "PNGBYTES", base64.
const fakeThumbnailB64 = "UE5HQllURVM="

// fakePrinter is an MQTT broker standing in for the CC2's own, with an inline
// client answering as the printer does, plus the HTTP upload endpoint.
type fakePrinter struct {
	broker    *mqtt.Server
	mqttAddr  string
	httpAddr  string
	cloudMode bool

	mu       sync.Mutex
	requests []fakeRequest
	uploads  []fakeUpload
}

type fakeRequest struct {
	Method int            `json:"method"`
	Params map[string]any `json:"params"`
}

type fakeUpload struct {
	headers http.Header
	body    []byte
}

// startFakePrinter starts the broker and the upload server.
func startFakePrinter(t *testing.T, cloudMode bool) *fakePrinter {
	t.Helper()

	broker := mqtt.New(&mqtt.Options{InlineClient: true, Logger: slog.New(slog.DiscardHandler)})

	err := broker.AddHook(new(auth.Hook), &auth.Options{Ledger: &auth.Ledger{
		Auth: auth.AuthRules{{Username: "elegoo", Password: fakeAccessCode, Allow: true}},
		ACL:  auth.ACLRules{{Filters: auth.Filters{"#": auth.ReadWrite}}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := listener.Addr().String()
	_ = listener.Close()

	if err = broker.AddListener(listeners.NewTCP(listeners.Config{ID: "cc2", Address: addr})); err != nil {
		t.Fatal(err)
	}

	go func() { _ = broker.Serve() }()

	t.Cleanup(func() { _ = broker.Close() })

	p := &fakePrinter{broker: broker, mqttAddr: addr, cloudMode: cloudMode}

	if !cloudMode {
		_ = broker.Subscribe("elegoo/"+fakeSerial+"/api_register", 1, p.onRegister)
		_ = broker.Subscribe("elegoo/"+fakeSerial+"/+/api_request", 2, p.onRequest)
	}

	upload := httptest.NewServer(http.HandlerFunc(p.onUpload))
	t.Cleanup(upload.Close)

	p.httpAddr = upload.Listener.Addr().String()

	return p
}

func (p *fakePrinter) onRegister(_ *mqtt.Client, _ packets.Subscription, pk packets.Packet) {
	var reg struct {
		ClientID  string `json:"client_id"`
		RequestID string `json:"request_id"`
	}

	if json.Unmarshal(pk.Payload, &reg) != nil {
		return
	}

	body, _ := json.Marshal(map[string]string{"client_id": reg.ClientID, "error": "ok"})
	_ = p.broker.Publish("elegoo/"+fakeSerial+"/"+reg.RequestID+"/register_response", body, false, 0)
}

func (p *fakePrinter) onRequest(_ *mqtt.Client, _ packets.Subscription, pk packets.Packet) {
	parts := strings.Split(pk.TopicName, "/")
	if len(parts) != 4 {
		return
	}

	responseTopic := "elegoo/" + fakeSerial + "/" + parts[2] + "/api_response"

	var req struct {
		ID     int64          `json:"id"`
		Method int            `json:"method"`
		Params map[string]any `json:"params"`
		Type   string         `json:"type"`
	}

	if json.Unmarshal(pk.Payload, &req) != nil {
		return
	}

	if req.Type == "PING" {
		_ = p.broker.Publish(responseTopic, []byte(`{"type":"PONG"}`), false, 0)

		return
	}

	p.mu.Lock()
	p.requests = append(p.requests, fakeRequest{Method: req.Method, Params: req.Params})
	p.mu.Unlock()

	var result string

	switch req.Method {
	case 1001:
		result = `{"error_code":0,"hostname":"CC2","ip":"127.0.0.1","machine_model":"Centauri Carbon 2",` +
			`"protocol_version":"1.0.0","sn":"` + fakeSerial + `","software_version":{"ota_version":"` +
			fakeFirmware + `","mcu_version":"00.00.00.00"}}`
	case 1002:
		result = fakeStatus
	case 2005:
		result = `{"error_code":0,"canvas_info":` + fakeCanvas + `}`
	case 1031:
		result = `{"error_code":1010}` // idle: speed mode refused, as measured
	case 1044:
		if req.Params["storage_media"] == "local" {
			result = fakeFileList
		}
	case 1045:
		result = `{"error_code":0,"thumbnail":"` + fakeThumbnailB64 + `"}`
	case 1046:
		if req.Params["filename"] == "ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode" {
			result = fakeSample
		} else {
			result = `{"error_code":1021}` // as measured for a name it does not hold
		}
	case 1048:
		result = `{"error_code":0,"internal":{"total_bytes":511647744,"used_bytes":101842944}}`
	default:
		result = `{"error_code":0}`
	}

	if result == "" {
		return // unanswered, as 1044 on a storage the printer lacks
	}

	body := `{"id":` + jsonNumber(req.ID) + `,"method":` + jsonNumber(int64(req.Method)) + `,"result":` + result + `}`
	_ = p.broker.Publish(responseTopic, []byte(body), false, 0)

	// A temperature change is pushed back as a delta, the way the printer does.
	if req.Method == 1028 {
		if v, ok := req.Params["extruder"]; ok {
			delta, _ := json.Marshal(map[string]any{
				"id": 900, "method": 6000, "result": map[string]any{"extruder": map[string]any{"target": v}},
			})
			_ = p.broker.Publish("elegoo/"+fakeSerial+"/api_status", delta, false, 0)
		}
	}
}

func (p *fakePrinter) onUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut || r.URL.Path != "/upload" {
		http.NotFound(w, r)

		return
	}

	if r.Header.Get("X-Token") != fakeAccessCode {
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	body, _ := io.ReadAll(r.Body)

	p.mu.Lock()
	p.uploads = append(p.uploads, fakeUpload{headers: r.Header.Clone(), body: body})
	p.mu.Unlock()

	_, _ = w.Write([]byte(`{"error_code":0}`))
}

func (p *fakePrinter) sent() []fakeRequest {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]fakeRequest(nil), p.requests...)
}

func (p *fakePrinter) received() []fakeUpload {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]fakeUpload(nil), p.uploads...)
}

func jsonNumber(n int64) string {
	raw, _ := json.Marshal(n)

	return string(raw)
}
