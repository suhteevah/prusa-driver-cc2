package elegoocc2

import _ "embed"

// profilesJSON is the capability profile this driver ships, in the host's
// profile file format (schema 1). It covers the firmware the driver was run
// against: a CC2 on 02.01.01.13, 2026-11-30. TestTheShippedProfileIsTheBaseline
// holds it to Baseline, and `go test -run TestTheShippedProfileIsTheBaseline
// -update` rewrites it.
//
//go:embed cc2-profiles.json
var profilesJSON []byte

// ProfileJSON returns the capability profiles this driver ships, as the host's
// profile file. Upstream has no SDK hook for a driver outside the core to ship
// profiles; the cc2-driver branch of the core reads this method.
func (d *Driver) ProfileJSON() []byte { return profilesJSON }
