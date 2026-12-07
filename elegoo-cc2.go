// Package elegoocc2 is a Prusa Connect Local printer driver for the Elegoo
// Centauri Carbon 2, with or without its CANVAS four-spool feeder.
//
// It is an outbound dialect: the host dials the printer. The CC2 does not
// speak SDCP like the first Centauri Carbon. It runs its own MQTT broker on
// port 1883 and answers JSON-RPC style requests on topics built from its
// serial number:
//
//	elegoo/<sn>/api_register                     registration, answered on
//	elegoo/<sn>/<client_id>_req/register_response
//	elegoo/<sn>/<client_id>/api_request          requests and the PING heartbeat,
//	elegoo/<sn>/<client_id>/api_response         answered here
//	elegoo/<sn>/api_status                       status deltas, method 6000
//
// The broker user is "elegoo" and the password is the printer's access code.
// The printer only answers a local client in LAN-only mode (Settings, Network,
// LAN Only Mode). In cloud mode the broker accepts the connection and then
// never answers, which this driver reports by name.
//
// Files go over HTTP: PUT http://<host>:80/upload in 1 MiB ranged chunks on
// one kept-alive connection, with the access code as X-Token.
//
// The protocol surface was taken from three community sources that measured it
// on firmware 02.01.00.00 (see README.md). Nothing here was checked against a
// real printer yet: the conformance suite runs against the fake printer in
// fake_printer_test.go.
//
// The endpoint options:
//
//	access_code  the printer's access code. Empty uses "123456", the code a
//	             printer reports while none is set
//	serial       the serial number every topic is built from. Empty asks the
//	             printer over the UDP discovery probe on port 52700
//	http_port    where files are uploaded. Empty is 80
package elegoocc2

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// Type is the value of a connector's `type` in configuration that selects this
// driver.
const Type connectorapi.TypeName = "elegoo-cc2"

// The endpoint options this dialect reads.
const (
	optionAccessCode = "access_code"
	optionSerial     = "serial"
	optionHTTPPort   = "http_port"
)

// Defaults of the printer, from Elegoo's own SDK.
const (
	defaultMQTTPort   = "1883"
	defaultHTTPPort   = "80"
	defaultAccessCode = "123456"
	vendor            = "Elegoo"
	modelCC2          = "Centauri_Carbon_2"
)

// DefaultTimeout bounds one request to the printer when the operator sets no
// timeout. It is the default the `timeout` setting declares in Doc.
const DefaultTimeout = 10 * time.Second

//nolint:gochecknoinits // registration has to happen before main; the host reaches it through a blank import.
func init() {
	connectorapi.Register(Type, Doc(), New, dialect())
}

// dialect describes the machine to a page that adds one.
func dialect() connectorapi.Dialect {
	return connectorapi.Dialect{
		Brands: []string{vendor},
		Needs:  connectorapi.NeedsAddress,
		Models: []connectorapi.DeviceModel{{
			Model:       modelCC2,
			DisplayName: "Centauri Carbon 2",
			Vendor:      vendor,
		}},
		States: states(),
	}
}

// Doc is what the published extension reference says about this driver.
func Doc() extension.Doc {
	return extension.Doc{
		Summary: "An Elegoo Centauri Carbon 2, reached over the printer's own MQTT broker in LAN-only mode.",
		Description: "The host dials the printer's address, registers a client on its MQTT broker with the " +
			"access code, and reads status deltas from api_status. Commands are JSON requests on the " +
			"client's api_request topic. Files are uploaded over HTTP in 1 MiB ranged chunks. The CANVAS " +
			"feeder is reported as four slots on head 0. The endpoint options access_code, serial and " +
			"http_port say what the printer cannot be asked for.",
		Version:   "0.1.0",
		Contract:  connectorapi.Contract,
		Stability: extension.StabilityExperimental,
		Options: []extension.Option{
			{
				Key:     "timeout",
				Type:    extension.OptionDuration,
				Default: DefaultTimeout.String(),
				Summary: "How long one request to the printer may take before it is abandoned.",
			},
		},
	}
}

// Config is what an operator writes under a connector's `config` block.
type Config struct {
	// Timeout bounds one request to the printer, as time.ParseDuration reads a
	// duration.
	Timeout string `json:"timeout,omitempty"`
}

// Driver is the connectorapi.Outbound this package registers. It holds no
// per-printer state: that lives on the Session built for each printer.
type Driver struct {
	timeout time.Duration
	live    liveness
	log     *slog.Logger
}

var _ connectorapi.Outbound = (*Driver)(nil)

// New builds a Driver from its spec. It is the connectorapi.Factory for Type.
func New(spec connectorapi.Spec) (connectorapi.Driver, error) {
	var cfg Config
	if err := spec.DecodeConfig(&cfg); err != nil {
		return nil, InvalidConfig.New("the config block is not readable").Wrap(err)
	}

	timeout := DefaultTimeout

	if cfg.Timeout != "" {
		parsed, err := time.ParseDuration(cfg.Timeout)
		if err != nil {
			return nil, InvalidConfig.New("timeout is not a duration").
				With(fault.StringParam("key", "timeout")).Wrap(err)
		}

		if parsed <= 0 {
			return nil, InvalidConfig.New("timeout must be positive, and it is " + parsed.String()).
				With(fault.StringParam("key", "timeout"))
		}

		timeout = parsed
	}

	driver := newDriver(timeout, liveness{})
	if spec.Logger != nil {
		driver.log = spec.Logger.With("driver", Type.String())
	}

	driver.log.Debug("driver built", "timeout", timeout)

	return driver, nil
}

// NewDriver returns a driver with its timeout given directly, for tests and a
// host that wires its own built-ins. A timeout of zero or less takes the
// default.
func NewDriver(timeout time.Duration) *Driver { return newDriver(timeout, liveness{}) }

// NewDriverWithLogger is NewDriver with a logger, for a test that wants to read
// what the driver says.
func NewDriverWithLogger(timeout time.Duration, log *slog.Logger) *Driver {
	d := newDriver(timeout, liveness{})
	if log != nil {
		d.log = log
	}

	return d
}

func newDriver(timeout time.Duration, live liveness) *Driver {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	return &Driver{timeout: timeout, live: live.orShipping(), log: slog.New(slog.DiscardHandler)}
}

// Baseline is what this driver's code can do, for any CC2. It returns a fresh
// set each time.
func (d *Driver) Baseline() connectorapi.Set { return baseline() }

// Connect finds the printer's serial, registers on its broker, reads its
// attributes and full status, and returns a session. profile is what the host
// offers; it is only ever narrowed.
func (d *Driver) Connect(
	ctx context.Context, endpoint connectorapi.Endpoint, profile connectorapi.Set,
) (connectorapi.Session, error) {
	started := time.Now()
	log := d.log.With("address", endpoint.Address)
	log.Debug("connect: entry")

	target, err := parseTarget(endpoint)
	if err != nil {
		log.Debug("connect: refused the endpoint", "error", err)

		return nil, err
	}

	if target.serial == "" {
		log.Debug("connect: no serial option, probing UDP discovery", "port", discoveryPort)

		found, discErr := discover(ctx, target.host, d.timeout)
		if discErr != nil {
			log.Warn("connect: discovery failed", "error", discErr)

			return nil, discErr
		}

		if !found.lanOnly {
			log.Warn("connect: the printer is in cloud mode", "serial", found.serial)

			return nil, CloudMode.New("the printer is in cloud mode and will not answer a local client. " +
				"Turn on Settings, Network, LAN Only Mode on the printer").
				With(fault.StringParam("address", target.host))
		}

		target.serial = found.serial
		log.Debug("connect: discovered", "serial", found.serial, "model", found.model)
	}

	link, err := dial(ctx, target, d.timeout, d.live, log)
	if err != nil {
		log.Warn("connect: dial failed", "error", err, "elapsed", time.Since(started))

		return nil, err
	}

	attrs, err := link.attributes(ctx)
	if err != nil {
		link.close()
		log.Warn("connect: attributes failed", "error", err)

		return nil, err
	}

	full, err := link.fullStatus(ctx)
	if err != nil {
		link.close()
		log.Warn("connect: full status failed", "error", err)

		return nil, err
	}

	identity := connectorapi.Identity{
		Vendor:   vendor,
		Model:    modelCC2,
		Firmware: connectorapi.NewFirmwareLabel(attrs.firmware()),
		Serial:   attrs.Serial,
		UnitUID:  "elegoo-cc2:" + attrs.Serial,
	}

	if identity.Serial == "" {
		identity.Serial = target.serial
		identity.UnitUID = "elegoo-cc2:" + target.serial
	}

	resolved := d.Baseline().Intersect(profile)
	session := newSession(link, target, d.timeout, identity, resolved, full, log)

	log.Info("connect: session open",
		"serial", identity.Serial, "firmware", attrs.firmware(), "model_reported", attrs.MachineModel,
		"capabilities", len(resolved), "elapsed", time.Since(started))

	return session, nil
}

// target is everything one connection needs, read from the endpoint.
type target struct {
	host       string // without port
	mqttAddr   string // host:port
	httpBase   string // http://host:port
	accessCode string
	serial     string
	mac        string // the endpoint's mac option, normalised, or ""
	syslog     string // where the event log goes, or "off"
	// colourMaxDE is the furthest (CIE76) a filament may sit from its tray's
	// colour before a start is refused; 0 turns the check off.
	colourMaxDE float64
}

// parseTarget reads the address and the options. The address is a bare host,
// a host and MQTT port, or an mqtt:// or tcp:// URL.
func parseTarget(endpoint connectorapi.Endpoint) (target, error) {
	address := strings.TrimSpace(endpoint.Address)
	for _, scheme := range []string{"mqtt://", "tcp://", "http://"} {
		address = strings.TrimPrefix(address, scheme)
	}

	address = strings.TrimSuffix(address, "/")

	if address == "" {
		return target{}, InvalidConfig.New("the endpoint names no address").
			With(fault.StringParam("key", "address"))
	}

	host, port, err := net.SplitHostPort(address)
	if err != nil {
		host, port = address, defaultMQTTPort
	}

	httpPort := endpoint.Options[optionHTTPPort]
	if httpPort == "" {
		httpPort = defaultHTTPPort
	}

	code := endpoint.Options[optionAccessCode]
	if code == "" {
		code = defaultAccessCode
	}

	return target{
		host:        host,
		mqttAddr:    net.JoinHostPort(host, port),
		httpBase:    fmt.Sprintf("http://%s", net.JoinHostPort(host, httpPort)),
		accessCode:  code,
		serial:      strings.TrimSpace(endpoint.Options[optionSerial]),
		mac:         normalMAC(endpoint.Options[optionMAC]),
		syslog:      syslogDest(endpoint.Options),
		colourMaxDE: colourMaxDE(endpoint.Options),
	}, nil
}

// colourMaxDE reads the colour_max_de option: a number, "off" (0), else the default.
func colourMaxDE(options map[string]string) float64 {
	v := strings.TrimSpace(options[optionColourMaxDE])
	if v == "" {
		return defaultColourMaxDE
	}

	if strings.EqualFold(v, "off") {
		return 0
	}

	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 {
		return defaultColourMaxDE
	}

	return f
}

// syslogDest is the event log's destination: the option, else the default.
func syslogDest(options map[string]string) string {
	if dest, ok := options[optionSyslog]; ok && strings.TrimSpace(dest) != "" {
		return strings.TrimSpace(dest)
	}

	return defaultSyslog
}

// unreachable is one DEVICE_UNREACHABLE naming the address that did not
// answer, which is the value an operator needs in order to act on it.
func unreachable(address, message string) *fault.Fault {
	return DeviceUnreachable.New(message).With(fault.StringParam("address", address))
}
