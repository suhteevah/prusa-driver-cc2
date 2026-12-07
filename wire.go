package elegoocc2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// The printer's methods this driver sends, and the push it reads.
const (
	methodAttributes   = 1001
	methodStatus       = 1002
	methodStartPrint   = 1020
	methodPause        = 1021
	methodStop         = 1022
	methodResume       = 1023
	methodHome         = 1026
	methodTemperature  = 1028
	methodLight        = 1029
	methodSpeedMode    = 1031
	methodFileList     = 1044
	methodCanvas       = 2005
	eventStatus        = 6000
	eventAttributes    = 6008
	mqttUser           = "elegoo"
	registerAnswerOK   = "ok"
	pingBody           = `{"type":"PING"}`
	statusBacklog      = 128
	maxMessageLogBytes = 400
)

// errorMessages are the printer's error codes, from Elegoo's SDK table, as a
// person reads them.
//
//nolint:gochecknoglobals // a lookup table, read-only after init.
var errorMessages = map[int]string{
	109:  "filament has run out",
	1000: "the access code was not accepted",
	1001: "the printer does not know this request",
	1003: "a parameter was not accepted",
	1009: "the printer is busy",
	1010: "no print is in progress",
	1012: "the print task was not found",
	1017: "the storage is not present",
	1021: "the file was not found",
	1026: "the bed has not been levelled",
	9004: "the file checksum did not match",
}

// liveness holds the heartbeat numbers. The printer drops a client that has
// not sent a heartbeat for 65 seconds, and the same limit is applied the other
// way round. requestGap spaces requests out: back-to-back requests trip a
// cooldown in which the printer drops its answers.
type liveness struct {
	heartbeat  time.Duration
	deadline   time.Duration
	register   time.Duration
	requestGap time.Duration
}

func (l liveness) orShipping() liveness {
	if l.heartbeat <= 0 {
		l.heartbeat = 10 * time.Second
	}

	if l.deadline <= 0 {
		l.deadline = 65 * time.Second
	}

	if l.register <= 0 {
		l.register = 5 * time.Second
	}

	if l.requestGap < 0 {
		l.requestGap = 0
	} else if l.requestGap == 0 {
		l.requestGap = 500 * time.Millisecond
	}

	return l
}

// envelope is every message the printer sends on the client's topics.
type envelope struct {
	ID     *int64          `json:"id"`
	Method int             `json:"method"`
	Result json.RawMessage `json:"result"`
	Type   string          `json:"type"`
}

// answer is one matched reply to a request.
type answer struct {
	method int
	result json.RawMessage
}

// link is one registered MQTT session with one printer. It owns the paho
// client, matches answers to requests, keeps the heartbeat, and hands status
// deltas to the session through deltas.
type link struct {
	client   mqtt.Client
	serial   string
	clientID string
	address  string
	live     liveness
	timeout  time.Duration
	log      *slog.Logger

	nextID atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan answer

	sendMu   sync.Mutex
	lastSent time.Time

	lastHeard atomic.Int64 // unix nanos

	// deltas carries the result of every 6000 push, in arrival order. It is
	// closed by nothing: done says the link ended.
	deltas chan json.RawMessage
	// resync is set when a delta had to be dropped, so the session asks for a
	// full status instead of trusting a merge with a hole in it.
	resync atomic.Bool

	registered chan string

	done      chan struct{}
	closeOnce sync.Once
}

func (l *link) topic(leaf string) string { return "elegoo/" + l.serial + "/" + leaf }
func (l *link) requestTopic() string     { return l.topic(l.clientID + "/api_request") }
func (l *link) responseTopic() string    { return l.topic(l.clientID + "/api_response") }
func (l *link) statusTopic() string      { return l.topic("api_status") }
func (l *link) registerTopic() string    { return l.topic(l.clientID + "_req/register_response") }

// newClientID returns an id in the form Elegoo's SDK uses, "1_PC_" and four
// digits. It is an id, not a secret.
func newClientID() string {
	return fmt.Sprintf("1_PC_%04d", 1000+rand.IntN(9000)) //nolint:gosec // an id, not a secret
}

// dial connects to the printer's broker, subscribes, registers, and starts the
// heartbeat.
func dial(ctx context.Context, t target, timeout time.Duration, live liveness, log *slog.Logger) (*link, error) {
	l := &link{
		serial:     t.serial,
		clientID:   newClientID(),
		address:    t.mqttAddr,
		live:       live,
		timeout:    timeout,
		log:        log,
		pending:    make(map[int64]chan answer),
		deltas:     make(chan json.RawMessage, statusBacklog),
		registered: make(chan string, 1),
		done:       make(chan struct{}),
	}
	l.log = log.With("serial", t.serial, "client_id", l.clientID)
	l.log.Debug("dial: entry", "broker", t.mqttAddr)

	opts := mqtt.NewClientOptions().
		AddBroker("tcp://" + t.mqttAddr).
		SetClientID(l.clientID).
		SetUsername(mqttUser).
		SetPassword(t.accessCode).
		SetKeepAlive(60 * time.Second).
		SetConnectTimeout(timeout).
		SetAutoReconnect(false).
		SetConnectRetry(false).
		SetCleanSession(true).
		SetOrderMatters(false).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			l.log.Warn("mqtt: connection lost", "error", err)
			l.close()
		})

	l.client = mqtt.NewClient(opts)

	if err := wait(ctx, l.client.Connect(), timeout); err != nil {
		l.log.Debug("dial: connect failed", "error", err)

		if isAuthError(err) {
			return nil, AccessCodeRefused.New("the printer's broker refused the access code").
				With(fault.StringParam("address", t.mqttAddr)).Wrap(err)
		}

		return nil, unreachable(t.mqttAddr, "the printer's MQTT broker did not accept a connection").Wrap(err)
	}

	l.touch()

	subs := map[string]byte{l.responseTopic(): 0, l.statusTopic(): 0, l.registerTopic(): 0}
	if err := wait(ctx, l.client.SubscribeMultiple(subs, l.onMessage), timeout); err != nil {
		l.close()

		return nil, unreachable(t.mqttAddr, "the printer's broker refused the subscriptions").Wrap(err)
	}

	l.log.Debug("dial: subscribed", "topics", len(subs))

	if err := l.register(ctx); err != nil {
		l.close()

		return nil, err
	}

	go l.heartbeat()

	l.log.Debug("dial: exit, registered")

	return l, nil
}

// register sends the registration and waits for the printer to accept it.
func (l *link) register(ctx context.Context) error {
	body, _ := json.Marshal(map[string]string{"client_id": l.clientID, "request_id": l.clientID + "_req"})

	if err := wait(ctx, l.client.Publish(l.topic("api_register"), 0, false, body), l.timeout); err != nil {
		return unreachable(l.address, "the registration could not be sent").Wrap(err)
	}

	timer := time.NewTimer(l.live.register)
	defer timer.Stop()

	select {
	case got := <-l.registered:
		l.log.Debug("register: answered", "answer", got)

		switch {
		case got == registerAnswerOK:
			return nil
		case strings.Contains(got, "too many clients"):
			return unreachable(l.address, "the printer has no free client slot. Close the slicer, the phone "+
				"app or another integration, or wait about a minute for a dead client to time out")
		default:
			return unreachable(l.address, "the printer refused the registration: "+got)
		}
	case <-timer.C:
		return CloudMode.New("the printer accepted the connection and never answered the registration. " +
			"This is what a printer in cloud mode does: turn on Settings, Network, LAN Only Mode").
			With(fault.StringParam("address", l.address))
	case <-ctx.Done():
		return unreachable(l.address, "the registration was abandoned").Wrap(ctx.Err())
	}
}

// onMessage routes one message by its topic and its method. It runs on a paho
// goroutine and must never block.
func (l *link) onMessage(_ mqtt.Client, msg mqtt.Message) {
	l.touch()
	payload := msg.Payload()

	if l.log.Enabled(context.Background(), slog.LevelDebug) {
		l.log.Debug("mqtt: message", "topic", msg.Topic(), "bytes", len(payload), "head", head(payload))
	}

	if msg.Topic() == l.registerTopic() {
		var reg struct {
			ClientID string `json:"client_id"`
			Error    string `json:"error"`
		}

		if json.Unmarshal(payload, &reg) == nil && reg.ClientID == l.clientID {
			if reg.Error == "" {
				reg.Error = "fail"
			}

			select {
			case l.registered <- reg.Error:
			default:
			}
		}

		return
	}

	var env envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		l.log.Debug("mqtt: ignoring an undecodable message", "error", err)

		return
	}

	if env.Type == "PONG" {
		return
	}

	if env.Method == eventStatus {
		select {
		case l.deltas <- env.Result:
		default:
			l.resync.Store(true)
			l.log.Warn("mqtt: status backlog full, a delta was dropped; a full status will be read")
		}

		return
	}

	// An answer is matched on its id and its method together. Status pushes
	// number themselves from the same range as requests, so an id alone would
	// let a push complete an unrelated request.
	if env.ID == nil {
		return
	}

	l.mu.Lock()
	ch, ok := l.pending[*env.ID]
	l.mu.Unlock()

	if ok {
		select {
		case ch <- answer{method: env.Method, result: env.Result}:
		default:
		}
	}
}

// request sends one method and returns its result, or a fault. A non-zero
// error_code is returned as a refusal, not an error: the caller decides.
func (l *link) request(ctx context.Context, method int, params any) (json.RawMessage, int, error) {
	started := time.Now()
	id := l.nextID.Add(1)
	ch := make(chan answer, 1)

	l.mu.Lock()
	l.pending[id] = ch
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		delete(l.pending, id)
		l.mu.Unlock()
	}()

	if params == nil {
		params = map[string]any{}
	}

	body, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, 0, fmt.Errorf("elegoo-cc2: encode method %d: %w", method, err)
	}

	l.log.Debug("request: entry", "id", id, "method", method, "body", string(body))

	if err = l.send(ctx, body); err != nil {
		return nil, 0, err
	}

	callCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	for {
		select {
		case got := <-ch:
			if got.method != method {
				l.log.Debug("request: id matched a different method, still waiting", "id", id, "got", got.method)

				continue
			}

			code := errorCode(got.result)
			l.log.Debug("request: exit", "id", id, "method", method, "error_code", code,
				"elapsed", time.Since(started))

			return got.result, code, nil
		case <-l.done:
			return nil, 0, unreachable(l.address, fmt.Sprintf("the session closed while method %d waited", method))
		case <-callCtx.Done():
			if ctx.Err() != nil {
				return nil, 0, fmt.Errorf("elegoo-cc2: method %d: %w", method, ctx.Err())
			}

			l.log.Warn("request: no answer", "id", id, "method", method, "timeout", l.timeout)

			return nil, 0, unreachable(l.address,
				fmt.Sprintf("the printer did not answer method %d within %s", method, l.timeout))
		}
	}
}

// send publishes one request, keeping the gap the printer needs.
func (l *link) send(ctx context.Context, body []byte) error {
	l.sendMu.Lock()
	defer l.sendMu.Unlock()

	if gap := l.live.requestGap - time.Since(l.lastSent); gap > 0 {
		select {
		case <-time.After(gap):
		case <-ctx.Done():
			return fmt.Errorf("elegoo-cc2: send abandoned: %w", ctx.Err())
		case <-l.done:
			return unreachable(l.address, "the session closed")
		}
	}

	if ctx.Err() != nil {
		return fmt.Errorf("elegoo-cc2: send abandoned: %w", ctx.Err())
	}

	if err := wait(ctx, l.client.Publish(l.requestTopic(), 0, false, body), l.timeout); err != nil {
		return unreachable(l.address, "a request could not be published").Wrap(err)
	}

	l.lastSent = time.Now()

	return nil
}

// heartbeat sends PING and closes the link when the printer goes quiet.
func (l *link) heartbeat() {
	ticker := time.NewTicker(l.live.heartbeat)
	defer ticker.Stop()

	for {
		select {
		case <-l.done:
			l.log.Debug("heartbeat: exit, link closed")

			return
		case <-ticker.C:
			quiet := time.Since(time.Unix(0, l.lastHeard.Load()))
			if quiet > l.live.deadline {
				l.log.Warn("heartbeat: the printer stopped answering", "quiet", quiet)
				l.close()

				return
			}

			token := l.client.Publish(l.requestTopic(), 0, false, []byte(pingBody))
			if !token.WaitTimeout(l.timeout) || token.Error() != nil {
				l.log.Warn("heartbeat: ping not sent", "error", token.Error())
			}
		}
	}
}

func (l *link) touch() { l.lastHeard.Store(time.Now().UnixNano()) }

// close ends the link. It is idempotent.
func (l *link) close() {
	l.closeOnce.Do(func() {
		l.log.Debug("link: closing")
		close(l.done)

		if l.client != nil && l.client.IsConnected() {
			l.client.Disconnect(250)
		}
	})
}

// attributes reads method 1001.
func (l *link) attributes(ctx context.Context) (wireAttributes, error) {
	raw, code, err := l.request(ctx, methodAttributes, nil)
	if err != nil {
		return wireAttributes{}, err
	}

	if code != 0 {
		return wireAttributes{}, refusal(methodAttributes, code)
	}

	var attrs wireAttributes
	if err = json.Unmarshal(raw, &attrs); err != nil {
		return wireAttributes{}, unreachable(l.address, "the attributes are not readable").Wrap(err)
	}

	return attrs, nil
}

// fullStatus reads method 1002 and returns it without error_code.
func (l *link) fullStatus(ctx context.Context) (map[string]any, error) {
	raw, code, err := l.request(ctx, methodStatus, nil)
	if err != nil {
		return nil, err
	}

	if code != 0 {
		return nil, refusal(methodStatus, code)
	}

	var status map[string]any
	if err = json.Unmarshal(raw, &status); err != nil {
		return nil, unreachable(l.address, "the status is not readable").Wrap(err)
	}

	delete(status, "error_code")

	return status, nil
}

// wireAttributes is what method 1001 answers.
type wireAttributes struct {
	Hostname        string          `json:"hostname"`
	IP              string          `json:"ip"`
	MachineModel    string          `json:"machine_model"`
	ProtocolVersion string          `json:"protocol_version"`
	Serial          string          `json:"sn"`
	SoftwareVersion json.RawMessage `json:"software_version"`
}

// firmware reads software_version, which is an object with ota_version on the
// firmware measured, and is accepted as a plain string too.
func (a wireAttributes) firmware() string {
	var nested struct {
		OTA string `json:"ota_version"`
	}

	if json.Unmarshal(a.SoftwareVersion, &nested) == nil && nested.OTA != "" {
		return nested.OTA
	}

	var plain string
	if json.Unmarshal(a.SoftwareVersion, &plain) == nil {
		return plain
	}

	return ""
}

// refusal is a PRINTER_REFUSED fault for one error code.
func refusal(method, code int) *fault.Fault {
	return PrinterRefused.New(fmt.Sprintf("the printer refused method %d: %s", method, reason(code))).
		With(fault.StringParam("method", fmt.Sprint(method)))
}

// reason is the person-readable meaning of an error code.
func reason(code int) string {
	if text, ok := errorMessages[code]; ok {
		return fmt.Sprintf("%s (error %d)", text, code)
	}

	return fmt.Sprintf("error %d", code)
}

// errorCode reads result.error_code, 0 when absent.
func errorCode(result json.RawMessage) int {
	var probe struct {
		Code int `json:"error_code"`
	}

	_ = json.Unmarshal(result, &probe)

	return probe.Code
}

// wait waits for a paho token, bounded by ctx and timeout.
func wait(ctx context.Context, token mqtt.Token, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-token.Done():
		return token.Error()
	case <-timer.C:
		return errors.New("timed out after " + timeout.String())
	case <-ctx.Done():
		return ctx.Err()
	}
}

// isAuthError recognises paho's two refusals of a password.
func isAuthError(err error) bool {
	text := strings.ToLower(err.Error())

	return strings.Contains(text, "not authorized") || strings.Contains(text, "bad user name or password")
}

// head is the start of a payload, for a debug line.
func head(payload []byte) string {
	if len(payload) > maxMessageLogBytes {
		return string(payload[:maxMessageLogBytes]) + "..."
	}

	return string(payload)
}
