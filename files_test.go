package elegoocc2_test

import (
	"errors"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

func TestTheRootListsTheInternalStorage(t *testing.T) {
	s := files(t, connect(t, startFakePrinter(t, false)))

	listing, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatalf("list root: %v", err)
	}

	if !listing.Directory.Folder || len(listing.Entries) != 1 || listing.Entries[0].Path != "local" ||
		!listing.Entries[0].Folder {
		t.Fatalf("root listing %+v", listing)
	}
}

func TestTheStorageListsItsFilesWithStoragePrefixedPaths(t *testing.T) {
	p := startFakePrinter(t, false)
	s := files(t, connect(t, p))

	listing, err := s.List(t.Context(), "local")
	if err != nil {
		t.Fatalf("list local: %v", err)
	}

	if len(listing.Entries) != 2 {
		t.Fatalf("entries %+v", listing.Entries)
	}

	first := listing.Entries[0]
	if first.Path != "local/ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode" || first.Folder ||
		first.Size != 931959 || first.Modified != 2145799770 || len(first.Preview) != 0 {
		t.Fatalf("first entry %+v", first)
	}

	for _, req := range p.sent() {
		if req.Method == 1044 && (req.Params["storage_media"] != "local" || req.Params["path"] != "/") {
			t.Fatalf("1044 params %+v: without storage_media and path the printer sends no list", req.Params)
		}
	}
}

func TestAFileListingCarriesItsThumbnailAndSlicerFacts(t *testing.T) {
	s := files(t, connect(t, startFakePrinter(t, false)))

	listing, err := s.List(t.Context(), "local/ECC2_0.4_Sample_Elegoo PLA _0.2_20m10s.gcode")
	if err != nil {
		t.Fatalf("list file: %v", err)
	}

	f := listing.Directory
	if f.Folder || string(f.Preview) != "PNGBYTES" || f.EstimatedSeconds != 1210 || f.Material != "PLA;PLA;PETG" ||
		len(listing.Entries) != 0 {
		t.Fatalf("file listing %+v", listing)
	}
}

func TestAnUnknownStorageIsARefusedListing(t *testing.T) {
	s := files(t, connect(t, startFakePrinter(t, false)))

	_, err := s.List(t.Context(), "usb")
	if !errors.Is(err, connectorapi.ErrListingRefused) {
		t.Fatalf("err %v, want a refused listing", err)
	}
}

func TestStoragesReportFreeSpaceFromDiskInfo(t *testing.T) {
	s := files(t, connect(t, startFakePrinter(t, false)))

	storages, err := s.Storages(t.Context())
	if err != nil || len(storages) != 1 {
		t.Fatalf("storages %+v %v", storages, err)
	}

	if st := storages[0]; st.Name != "local" || st.Mountpoint != "/local" || !st.FreeSpaceKnown ||
		st.FreeSpace != 511647744-101842944 {
		t.Fatalf("storage %+v", st)
	}
}

func TestDeleteSendsTheFileNameAsAList(t *testing.T) {
	p := startFakePrinter(t, false)
	s := files(t, connect(t, p))

	if err := s.DeleteFile(t.Context(), "local/part.gcode"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	for _, req := range p.sent() {
		if req.Method != 1047 {
			continue
		}

		names, _ := req.Params["file_path"].([]any)
		if req.Params["storage_media"] != "local" || len(names) != 1 || names[0] != "part.gcode" {
			t.Fatalf("1047 params %+v", req.Params)
		}

		return
	}

	t.Fatal("method 1047 was not sent")
}

func TestAClimbingPathNeverReachesThePrinter(t *testing.T) {
	p := startFakePrinter(t, false)
	s := files(t, connect(t, p))

	if _, err := s.List(t.Context(), "local/../etc"); err == nil {
		t.Fatal("a climbing listing path was accepted")
	}

	if err := s.DeleteFile(t.Context(), "local/../x"); err == nil {
		t.Fatal("a climbing delete path was accepted")
	}

	for _, req := range p.sent() {
		if req.Method == 1044 || req.Method == 1046 || req.Method == 1047 {
			t.Fatalf("method %d reached the printer", req.Method)
		}
	}
}

// fileSession is the Filesystem and FileManager halves the host reaches by
// type assertion.
type fileSession interface {
	connectorapi.Filesystem
	connectorapi.FileManager
}

func files(t *testing.T, s connectorapi.Session) fileSession {
	t.Helper()

	fs, ok := s.(fileSession)
	if !ok {
		t.Fatal("the session implements neither Filesystem nor FileManager")
	}

	return fs
}

// The farm asks for a file's listing before an upload, and any listing it gets
// back means the name is taken. The printer answers 1046 with 1021 for a name
// it does not hold, and answers 1044 with its root list whatever path it is
// given, so the driver must not retry the name as a folder.
func TestAFileThePrinterDoesNotHoldIsARefusedListing(t *testing.T) {
	s := files(t, connect(t, startFakePrinter(t, false)))

	listing, err := s.List(t.Context(), "local/NFC+FILAMENTOS_0.16mm_PLA_ECC1_33m.gcode")
	if !errors.Is(err, connectorapi.ErrListingRefused) {
		t.Fatalf("listing %+v, err %v: a missing file must be a refused listing", listing, err)
	}
}
