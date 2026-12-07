package elegoocc2

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"time"
)

// discoveryPort is where a CC2 answers Elegoo's slicer discovery probe. The
// reply carries the serial number every topic is built from, and whether the
// printer is in LAN-only mode. It answers even while another client holds a
// session.
const discoveryPort = 52700

const discoveryProbe = `{"id": 0, "method": 7000}`

// discovered is what the probe learned.
type discovered struct {
	serial  string
	model   string
	lanOnly bool
}

// discover sends the probe to one host and reads its answer.
func discover(ctx context.Context, host string, timeout time.Duration) (discovered, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(discoveryPort))

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "udp", addr)
	if err != nil {
		return discovered{}, unreachable(host, "the discovery probe could not be sent").Wrap(err)
	}

	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	_ = conn.SetDeadline(deadline)

	if _, err = conn.Write([]byte(discoveryProbe)); err != nil {
		return discovered{}, unreachable(host, "the discovery probe could not be sent").Wrap(err)
	}

	buf := make([]byte, 8192)

	n, err := conn.Read(buf)
	if err != nil {
		return discovered{}, unreachable(host, "the printer did not answer the discovery probe on UDP "+
			strconv.Itoa(discoveryPort)+". Set the endpoint option serial to skip it").Wrap(err)
	}

	var reply struct {
		Result struct {
			Serial       string `json:"sn"`
			MachineModel string `json:"machine_model"`
			LANStatus    any    `json:"lan_status"`
		} `json:"result"`
	}

	if err = json.Unmarshal(buf[:n], &reply); err != nil || reply.Result.Serial == "" {
		return discovered{}, unreachable(host, "the discovery answer names no serial number")
	}

	return discovered{
		serial:  reply.Result.Serial,
		model:   reply.Result.MachineModel,
		lanOnly: flag(reply.Result.LANStatus),
	}, nil
}

// flag reads a discovery flag the printer may send as a number or a boolean.
func flag(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case float64:
		return v == 1
	default:
		return false
	}
}
