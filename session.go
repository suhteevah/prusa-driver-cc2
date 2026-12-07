package elegoocc2

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

const (
	// patchBacklog bounds how many state patches may wait for the host.
	patchBacklog = 256
	// fullStatusInterval is how often a full status is read even while deltas
	// arrive, as Elegoo's SDK recommends, so a missed delta cannot leave a
	// reading wrong for long.
	fullStatusInterval = 5 * time.Minute
	// canvasInterval is how often the CANVAS is read while nothing says it
	// changed. A spool is swapped by hand and the printer does not always push
	// that.
	canvasInterval = time.Minute
)

// Session is one connected printer.
type Session struct {
	identity connectorapi.Identity
	caps     connectorapi.Set
	link     *link
	target   target
	timeout  time.Duration
	log      *slog.Logger
	events   *eventLog
	network  map[string]json.RawMessage

	patches chan connectorapi.StatePatch
	fulls   chan map[string]any
	canvas  chan canvasReading

	transferMu sync.Mutex

	ctx    context.Context //nolint:containedctx // the session's own lifetime, cancelled by Close.
	cancel context.CancelFunc
}

var _ connectorapi.Transfers = (*Session)(nil)

// canvasReading is one answer to method 2005.
type canvasReading struct {
	info   *canvasInfo
	absent bool
}

func newSession(
	l *link, t target, timeout time.Duration, identity connectorapi.Identity,
	caps connectorapi.Set, full map[string]any, log *slog.Logger,
) *Session {
	ctx, cancel := context.WithCancel(context.Background())

	mac := t.mac
	if mac == "" {
		mac = derivedMAC(identity.Serial)
	}

	network := map[string]json.RawMessage{}
	if raw, err := json.Marshal(mac); err == nil {
		network[pathWifiMAC] = raw
	}

	if ip := net.ParseIP(t.host); ip != nil && ip.To4() != nil {
		if raw, err := json.Marshal(ip.String()); err == nil {
			network[pathWifiIPv4] = raw
		}
	}

	sessionLog := log.With("serial", identity.Serial)

	s := &Session{
		identity: identity,
		caps:     caps,
		link:     l,
		target:   t,
		timeout:  timeout,
		log:      sessionLog,
		events:   newEventLog(t.syslog, mac, sessionLog),
		network:  network,
		patches:  make(chan connectorapi.StatePatch, patchBacklog),
		fulls:    make(chan map[string]any, 1),
		canvas:   make(chan canvasReading, 1),
		ctx:      ctx,
		cancel:   cancel,
	}

	go s.pump(full)

	return s
}

// Identity is what the printer said it is.
func (s *Session) Identity() connectorapi.Identity { return s.identity }

// Capabilities is the resolved set, copied out, and its epoch. The CC2 has no
// renegotiation, so the epoch is 1 for the life of the session.
func (s *Session) Capabilities() (connectorapi.Set, uint64) { return s.caps.Clone(), 1 }

// State is the state tree's update channel. It closes when the session does.
func (s *Session) State() <-chan connectorapi.StatePatch { return s.patches }

// Close releases the session. It is idempotent.
func (s *Session) Close() error {
	s.log.Debug("session: close")
	s.cancel()
	s.link.close()
	s.events.close()

	return nil
}

// replaceStatus hands a full status read elsewhere to the pump.
func (s *Session) replaceStatus(full map[string]any) {
	select {
	case s.fulls <- full:
	case <-s.ctx.Done():
	}
}

// pump is the only writer to the patch channel and therefore its only closer.
// It owns the merged status and the last CANVAS reading.
func (s *Session) pump(initial map[string]any) {
	defer close(s.patches)
	defer s.log.Debug("pump: exit")

	s.log.Debug("pump: entry")

	status := initial
	var canvas canvasReading

	latch := newPrintLatch(s.log)
	odometer := newSlotOdometer(time.Now().Unix(), s.log)
	odometer.onFeed = s.events.feeding
	odometer.sample(status)

	s.events.send(sevNotice, "Link", "connected to "+s.identity.Serial+", firmware "+s.identity.Firmware.String()+
		", at "+s.target.host)
	s.events.exception(nil, status["exception_status"])

	published := map[string]json.RawMessage{}

	publish := func(reason string) bool {
		next := telemetry(status, canvas)
		latch.apply(status, next)
		odometer.write(connectorapi.HeadID(0), next)

		for path, raw := range s.network {
			next[path] = raw
		}

		s.events.diff(published, next)

		var changed []connectorapi.StatePatch

		for path, value := range next {
			if old, ok := published[path]; !ok || !reflect.DeepEqual(old, value) {
				changed = append(changed, connectorapi.StatePatch{Path: path, Value: value})
			}
		}

		for path := range published {
			if _, ok := next[path]; !ok {
				changed = append(changed, connectorapi.StatePatch{Path: path, Value: json.RawMessage("null")})
			}
		}

		slices.SortFunc(changed, func(a, b connectorapi.StatePatch) int {
			if a.Path < b.Path {
				return -1
			}

			return 1
		})

		if len(changed) > 0 {
			s.log.Debug("pump: publishing", "reason", reason, "patches", len(changed))
		}

		for _, patch := range changed {
			select {
			case s.patches <- patch:
			case <-s.ctx.Done():
				return false
			}
		}

		published = next

		return true
	}

	if !publish("initial") {
		return
	}

	go s.readCanvas()

	fullTicker := time.NewTicker(fullStatusInterval)
	defer fullTicker.Stop()

	canvasTicker := time.NewTicker(canvasInterval)
	defer canvasTicker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.link.done:
			s.log.Warn("pump: the link to the printer ended, closing the session")
			s.events.send(sevWarning, "Link", "the link to the printer ended")

			return
		case delta := <-s.link.deltas:
			var parsed map[string]any
			if json.Unmarshal(delta, &parsed) != nil {
				continue
			}

			delete(parsed, "error_code")
			odometer.feedingFromDelta(parsed)

			if _, ok := parsed["canvas_info"]; ok {
				// A delta of the tray list would replace the whole list, so
				// the CANVAS is read again instead of merged.
				delete(parsed, "canvas_info")

				go s.readCanvas()
			}

			before := status["exception_status"]
			status = deepMerge(status, parsed)
			s.events.exception(before, status["exception_status"])
			odometer.sample(status)

			if s.link.resync.CompareAndSwap(true, false) {
				go s.readFull()
			}

			if !publish("delta") {
				return
			}
		case full := <-s.fulls:
			s.events.exception(status["exception_status"], full["exception_status"])
			status = full
			odometer.sample(status)

			if !publish("full status") {
				return
			}
		case reading := <-s.canvas:
			canvas = reading
			odometer.feedingFromCanvas(reading)

			if !publish("canvas") {
				return
			}
		case <-fullTicker.C:
			go s.readFull()
		case <-canvasTicker.C:
			go s.readCanvas()
		}
	}
}

func (s *Session) readFull() {
	full, err := s.link.fullStatus(s.ctx)
	if err != nil {
		s.log.Debug("readFull: failed", "error", err)

		return
	}

	s.replaceStatus(full)
}

// readCanvas asks for method 2005. A printer without a CANVAS, or a firmware
// that does not know the method, is reported as no feeder.
func (s *Session) readCanvas() {
	raw, code, err := s.link.request(s.ctx, methodCanvas, nil)
	if err != nil {
		s.log.Debug("readCanvas: failed", "error", err)

		return
	}

	reading := canvasReading{absent: true}

	if code == 0 {
		var body struct {
			Info *canvasInfo `json:"canvas_info"`
		}

		if json.Unmarshal(raw, &body) == nil && body.Info != nil {
			reading = canvasReading{info: body.Info}
		}
	}

	s.log.Debug("readCanvas: read", "error_code", code, "absent", reading.absent)

	select {
	case s.canvas <- reading:
	case <-s.ctx.Done():
	}
}

// deepMerge merges a status delta into a status, returning a new map. Objects
// merge key by key; everything else is replaced. exception_status is replaced
// whole, so a cleared error does not linger.
func deepMerge(base, delta map[string]any) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}

	for key, value := range delta {
		next, nextOK := value.(map[string]any)
		current, currentOK := out[key].(map[string]any)

		if nextOK && currentOK && key != "exception_status" {
			out[key] = deepMerge(current, next)
		} else {
			out[key] = value
		}
	}

	return out
}
