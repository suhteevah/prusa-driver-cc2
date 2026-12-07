package elegoocc2

import (
	"bytes"
	"encoding/json"
	goflag "flag"
	"os"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

var update = goflag.Bool("update", false, "rewrite cc2-profiles.json from Baseline")

// The firmware the driver has run against on real hardware. The range is open
// at the top so a firmware bump still matches.
const verifiedFirmware = "2.1.1"

func expectedProfiles(t *testing.T) []byte {
	t.Helper()

	file := map[string]any{
		"schema": 1,
		"profiles": []any{map[string]any{
			"model":                   modelCC2,
			"device_type_id":          "elegoo-cc2",
			"firmware_device_type_id": "elegoo-cc2",
			"firmware":                map[string]any{"from": verifiedFirmware},
			"capabilities":            baseline(),
		}},
	}

	out, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return append(out, '\n')
}

func TestTheShippedProfileIsTheBaseline(t *testing.T) {
	want := expectedProfiles(t)

	if *update {
		if err := os.WriteFile("cc2-profiles.json", want, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(bytes.ReplaceAll(profilesJSON, []byte("\r\n"), []byte("\n")), want) {
		t.Fatal("cc2-profiles.json differs from Baseline; run go test -run TestTheShippedProfileIsTheBaseline -update")
	}
}

// The farm's file manager sends `path` with delete_file and send_file_info,
// and the server refuses any argument the profile does not list
// (core.validation/ARGUMENT_UNKNOWN), so each file verb needs its argument.
func TestFileVerbsDeclareTheirPathArgument(t *testing.T) {
	caps := baseline()
	for _, arg := range []connectorapi.Capability{ArgDeleteFilePath, ArgSendFileInfoPath, ArgStartPrintPath} {
		v, ok := caps[arg]
		if !ok || !v.Flag || v.Kind != connectorapi.KindString || !v.Required {
			t.Errorf("%s missing or not a required string: %+v", arg, v)
		}
	}
}
