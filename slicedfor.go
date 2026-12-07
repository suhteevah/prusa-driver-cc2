package elegoocc2

import (
	"bufio"
	"context"
	"io"
	"strings"

	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// modelSliced is the printer_model ElegooSlicer writes for this printer.
const modelSliced = "Elegoo Centauri Carbon 2"

// How much of a file is read for the printer it was sliced for. ElegooSlicer
// writes ";printer_model:" in the start G-code, within the first few hundred
// lines, and "; printer_model = " in the config block at the very end.
const (
	sliceHeadBytes = 512 << 10
	sliceTailBytes = 1 << 20
)

// slicedFor reports the printer a G-code file says it was sliced for, or ""
// when it names none (a PrusaSlicer user preset, a hand-written file).
func slicedFor(ctx context.Context, content interface {
	Size() int64
	Open(ctx context.Context, offset int64) (io.ReadCloser, error)
},
) (string, error) {
	if model, err := scanFor(ctx, content, 0, sliceHeadBytes, ";printer_model:"); err != nil || model != "" {
		return model, err
	}

	return scanFor(ctx, content, max(content.Size()-sliceTailBytes, 0), sliceTailBytes, "; printer_model = ")
}

func scanFor(ctx context.Context, content interface {
	Open(ctx context.Context, offset int64) (io.ReadCloser, error)
}, offset, limit int64, prefix string,
) (string, error) {
	reader, err := content.Open(ctx, offset)
	if err != nil {
		return "", err
	}

	defer func() { _ = reader.Close() }()

	scanner := bufio.NewScanner(io.LimitReader(reader, limit))
	scanner.Buffer(make([]byte, 64<<10), 4<<20) // config lines hold whole G-code scripts

	for scanner.Scan() {
		if rest, ok := strings.CutPrefix(scanner.Text(), prefix); ok {
			return strings.TrimSpace(rest), nil
		}
	}

	return "", nil
}

// refuseOtherPrinter refuses a file sliced for another Elegoo printer. A file
// that names no printer is let through.
func refuseOtherPrinter(path, model string) error {
	if model == "" || model == modelSliced {
		return nil
	}

	return WrongPrinter.New("this file was sliced for "+model+", not the "+modelSliced).
		With(fault.StringParam("path", path), fault.StringParam("sliced_for", model))
}

// refuseCC1Name refuses a file on the printer whose ElegooSlicer name says it
// was sliced for the first Centauri Carbon. The file itself cannot be read
// back from the printer, so the name is all there is.
func refuseCC1Name(path string) error {
	name := path[strings.LastIndex(path, "/")+1:]
	if !strings.HasPrefix(name, "ECC_") {
		return nil
	}

	return WrongPrinter.New("this file's name says it was sliced for the Elegoo Centauri Carbon (CC1); "+
		"re-slice it for the Centauri Carbon 2").
		With(fault.StringParam("path", path), fault.StringParam("sliced_for", "Elegoo Centauri Carbon"))
}
