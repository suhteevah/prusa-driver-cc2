// The codes this driver fails with.
//
// A failure that reaches a person or a client is a registered code, never a
// bare English sentence. A command result carries the code out to whoever sent
// the command, the browser half picks a translation by it, and the English
// sentence travels beside it so a log line still reads.
//
// Registering a code takes its documentation with it: what went wrong, what the
// caller should do, whether sending the same request again can work, and the
// parameters the sentence names. The sdk refuses a registration without them.
package elegoocc2

import (
	"fmt"
	"net/http"

	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// faultDomain is the first half of every code below. It is this module's
// namespace, which a host derives from the Go module path github.com/suhteevah/prusa-driver-cc2, so no
// other author can register a code under it. The sdk refuses the core
// namespace, which is what keeps this driver's codes apart from the server's.
//
//nolint:gochecknoglobals // a domain built once at start-up; a const cannot hold one.
var faultDomain = mustDomain("com.github.aux.suhteevah.prusa-driver-cc2")

// The codes this driver raises. Add a code here, and nowhere else, so the list
// a caller branches on is one file.
//
//nolint:gochecknoglobals // definitions built once at start-up.
var (
	// InvalidConfig is a `config` block this driver cannot act on. The operator
	// has to change the configuration file, so no retry can help.
	InvalidConfig = fault.Register(faultDomain, "INVALID_CONFIG", http.StatusBadRequest, fault.Document(
		"The configuration for this printer cannot be read",
		"Correct the connector's config block and reload. The message names the key.",
		fault.RetryNever,
		fault.ShowDetail,
		"key",
	))

	// DeviceUnreachable is a printer that did not answer, or answered something
	// this dialect cannot read. A printer that is switched off or still booting
	// answers the next attempt, so a retry is allowed.
	DeviceUnreachable = fault.Register(faultDomain, "DEVICE_UNREACHABLE", http.StatusBadGateway, fault.Document(
		"The printer did not answer",
		"Check that the printer is switched on and that the address in the connector's config block reaches it.",
		fault.RetryAllowed,
		fault.ShowDetail,
		"address",
	))

	// CloudMode reports a printer that is not in LAN-only mode. Its broker
	// accepts a local client and then answers nothing, so the driver refuses
	// to build a session rather than wait for a registration that never comes.
	CloudMode = fault.Register(faultDomain, "CLOUD_MODE", http.StatusConflict, fault.Document(
		"The printer is in cloud mode and does not answer local clients",
		"On the printer, turn on Settings, Network, LAN Only Mode, then reconnect.",
		fault.RetryAllowed,
		fault.ShowDetail,
		"address",
	))

	// WrongPrinter refuses a file sliced for another printer. A CC1 file runs
	// on a CC2 without its purge and bed-mesh steps and can print nothing.
	WrongPrinter = fault.Register(faultDomain, "WRONG_PRINTER", http.StatusConflict, fault.Document(
		"This file was sliced for another printer",
		"Slice the model again with the Centauri Carbon 2 profile and send that file.",
		fault.RetryNever,
		fault.ShowDetail,
		"path",
		"sliced_for",
	))
	// ColourNotLoaded refuses a start when a filament the file asks for has no
	// loaded tray close enough in colour: printing would put the wrong colour
	// on the part. Loading the colour, or raising colour_max_de, lets it run.
	ColourNotLoaded = fault.Register(faultDomain, "COLOUR_NOT_LOADED", http.StatusConflict, fault.Document(
		"A colour this file needs is not loaded",
		"Load a tray with the named colour, or raise the endpoint option colour_max_de, and start again.",
		fault.RetryAllowed,
		fault.ShowDetail,
		"path",
		"missing",
	))
	// AccessCodeRefused reports a broker or upload endpoint that refused the
	// access code.
	AccessCodeRefused = fault.Register(faultDomain, "ACCESS_CODE_REFUSED", http.StatusUnauthorized, fault.Document(
		"The printer did not accept the access code",
		"Set the endpoint option access_code to the code shown on the printer's network settings screen.",
		fault.RetryNever,
		fault.ShowDetail,
		"address",
	))

	// PrinterRefused reports a request the printer answered with a non-zero
	// error_code. The printer's own code is the machine reason.
	PrinterRefused = fault.Register(faultDomain, "PRINTER_REFUSED", http.StatusConflict, fault.Document(
		"The printer refused the command",
		"Read the machine reason: it is the printer's own error code and what it means.",
		fault.RetryAllowed,
		fault.ShowDetail,
		"method",
	))
)

// mustDomain builds this driver's fault domain. A name the sdk refuses is a
// mistake in this file, so it stops the process at start-up rather than
// reporting a failure with an empty code.
func mustDomain(name string) fault.Domain {
	domain, err := fault.NewDomain(name)
	if err != nil {
		panic(fmt.Sprintf("elegoo-cc2: %s is not a fault domain: %v", name, err))
	}

	return domain
}
