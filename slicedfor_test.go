package elegoocc2

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
)

type stringContent string

func (c stringContent) Size() int64 { return int64(len(c)) }

func (c stringContent) Open(_ context.Context, offset int64) (io.ReadCloser, error) {
	if offset > int64(len(c)) {
		offset = int64(len(c))
	}

	return io.NopCloser(strings.NewReader(string(c)[offset:])), nil
}

// Both markers as ElegooSlicer writes them, taken from a CC1 and a CC2 file.
func TestSlicedForReadsTheStartMarker(t *testing.T) {
	cc1 := stringContent(";TYPE:Custom\n;===== CC_START_GCODE ================\n;printer_model:Elegoo Centauri Carbon\nM729\n")

	if got, _ := slicedFor(t.Context(), cc1); got != "Elegoo Centauri Carbon" {
		t.Fatalf("got %q", got)
	}
}

func TestSlicedForReadsTheConfigBlockAtTheEnd(t *testing.T) {
	body := strings.Repeat("G1 X1 Y1 E0.1\n", 100000) +
		"; CONFIG_BLOCK_START\n; printer_model = Elegoo Centauri Carbon 2\n; printer_notes = \n; CONFIG_BLOCK_END\n"

	if got, _ := slicedFor(t.Context(), stringContent(body)); got != "Elegoo Centauri Carbon 2" {
		t.Fatalf("got %q", got)
	}
}

func TestAFileThatNamesNoPrinterIsUnknownNotRefused(t *testing.T) {
	got, err := slicedFor(t.Context(), stringContent("G28\nG1 X10\n"))
	if err != nil || got != "" {
		t.Fatalf("got %q %v", got, err)
	}

	if err := refuseOtherPrinter("part.gcode", got); err != nil {
		t.Fatalf("a file with no marker was refused: %v", err)
	}
}

func TestACC1FileIsRefusedAndACC2FileIsNot(t *testing.T) {
	if err := refuseOtherPrinter("x.gcode", "Elegoo Centauri Carbon"); err == nil {
		t.Fatal("a CC1 file was accepted")
	}

	if err := refuseOtherPrinter("x.gcode", "Elegoo Centauri Carbon 2"); err != nil {
		t.Fatalf("a CC2 file was refused: %v", err)
	}
}

// A file already on the printer cannot be read back, so start print goes by
// ElegooSlicer's name prefix: ECC_ is the CC1, ECC2_ the CC2.
func TestStartPrintRefusesACC1NamedFile(t *testing.T) {
	if err := refuseCC1Name("ECC_0.4_Flexible+Filament+Printing+Adapter_Elegoo PLA _0.2_2h40m.gcode"); err == nil {
		t.Fatal("a CC1 file name was accepted")
	}

	for _, ok := range []string{"ECC2_0.4_Voron_Design_Cube_v7.gcode", "part.gcode", "ECCENTRIC.gcode"} {
		if err := refuseCC1Name(ok); err != nil {
			t.Fatalf("%s was refused: %v", ok, err)
		}
	}
}

func TestStartPrintOfACC1FileIsARefusedResult(t *testing.T) {
	s := &Session{log: slog.New(slog.DiscardHandler)}

	result, err := s.doStartPrint(t.Context(), "local/ECC_0.4_part.gcode")
	if err != nil || result.OK || result.FaultCode != WrongPrinter.Code().String() {
		t.Fatalf("result %+v err %v", result, err)
	}
}
