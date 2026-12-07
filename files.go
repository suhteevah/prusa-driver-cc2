package elegoocc2

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// The file methods, as measured on a CC2 running 02.01.01.13 (2026-11-30):
//
//	1044 {"storage_media":"local","path":"/"}
//	  -> {"error_code":0,"file_list":[{...}],"offset":0,"total":10}
//	  Without params it answers {"error_code":0} and no list.
//	1045 {"storage_media":"local","file_name":"<name>"}
//	  -> {"error_code":0,"thumbnail":"<base64 PNG, 144x144>"}
//	1046 {"storage_media":"local","filename":"<name>"}
//	  -> the same fields as one file_list entry
//	1047 {"storage_media":"local","file_path":["<name>"]}  (from the HA integration)
//	1048 {} -> {"error_code":0,"internal":{"total_bytes":N,"used_bytes":N}}
//
// The printer reports u_disk in method 1002's external_device; this one has
// none, and 1044 on "u_disk" goes unanswered, so only internal storage is
// listed.
const (
	methodFileThumbnail = 1045
	methodFileDetail    = 1046
	methodDeleteFile    = 1047
	methodDiskInfo      = 1048
)

// storageLocal is the printer's internal storage, by the name it is
// addressed by on the wire and the first segment of a path in Connect.
const storageLocal = "local"

// listTimeout bounds one listing. A thumbnail answer is about 15 kB.
const listTimeout = 15 * time.Second

// wireFile is one file_list entry, and the answer of method 1046.
type wireFile struct {
	Filename      string  `json:"filename"`
	Type          string  `json:"type"`
	Size          int64   `json:"size"`
	CreateTime    int64   `json:"create_time"`
	PrintTime     int64   `json:"print_time"`
	Layer         int     `json:"layer"`
	FilamentUsedG float64 `json:"total_filament_used"`
	ColorMap      []struct {
		Color string `json:"color"`
		Name  string `json:"name"`
		T     int    `json:"t"`
	} `json:"color_map"`
}

func (w wireFile) folder() bool {
	return w.Type == "folder" || w.Type == "dir" || w.Type == "directory"
}

// material is the material of each tool, joined by a semicolon, the form
// connectorapi.File.Material asks for.
func (w wireFile) material() string {
	names := make([]string, 0, len(w.ColorMap))
	for _, tool := range w.ColorMap {
		names = append(names, tool.Name)
	}

	return strings.Join(names, ";")
}

func (w wireFile) entry(dir string) connectorapi.File {
	return connectorapi.File{
		Path:     joinPath(dir, w.Filename),
		Name:     w.Filename,
		Folder:   w.folder(),
		Size:     w.Size,
		Modified: w.CreateTime,
	}
}

func joinPath(dir, name string) string {
	return strings.TrimSuffix(dir, "/") + "/" + name
}

// Storages reports the internal storage. Free space is read from method 1048
// on each call; a printer that does not answer it leaves the figure unknown.
func (s *Session) Storages(ctx context.Context) ([]connectorapi.Storage, error) {
	storage := connectorapi.Storage{Mountpoint: "/" + storageLocal, Name: storageLocal, Type: "internal"}

	raw, code, err := s.link.request(ctx, methodDiskInfo, map[string]any{})
	if err == nil && code == 0 {
		var info struct {
			Internal struct {
				Total int64 `json:"total_bytes"`
				Used  int64 `json:"used_bytes"`
			} `json:"internal"`
		}

		if json.Unmarshal(raw, &info) == nil && info.Internal.Total > 0 {
			storage.FreeSpace = info.Internal.Total - info.Internal.Used
			storage.FreeSpaceKnown = true
		}
	}

	s.log.Debug("storages: read", "free", storage.FreeSpace, "known", storage.FreeSpaceKnown, "error", err, "code", code)

	return []connectorapi.Storage{storage}, nil
}

// List returns the root (the one storage), the storage's files, or one file
// with its thumbnail and slicer facts.
func (s *Session) List(ctx context.Context, path string) (connectorapi.Listing, error) {
	if err := connectorapi.RefusePathEscape(path); err != nil {
		return connectorapi.Listing{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	trimmed := strings.Trim(path, "/")
	s.log.Debug("list: entry", "path", trimmed)

	if trimmed == "" {
		return connectorapi.Listing{
			Directory: connectorapi.File{Path: "", Folder: true},
			Entries:   []connectorapi.File{{Path: storageLocal, Name: storageLocal, Folder: true}},
		}, nil
	}

	storage, rest := splitStoragePath(trimmed)
	if storage != storageLocal || !strings.HasPrefix(trimmed, storageLocal) {
		return connectorapi.Listing{}, listingRefused(path, "no storage of that name")
	}

	if rest == storageLocal || rest == "" {
		return s.listDir(ctx, storageLocal, "/")
	}

	// A path inside local is a file. No source has seen a folder on this
	// printer, and 1044 answers its root list whatever path it is given, so
	// a name it does not hold is not retried as a folder: the farm reads any
	// listing as "that name is taken" and would refuse every upload.
	return s.fileListing(ctx, storageLocal, rest)
}

func (s *Session) listDir(ctx context.Context, dir, wirePath string) (connectorapi.Listing, error) {
	raw, code, err := s.link.request(ctx, methodFileList, map[string]any{"storage_media": storageLocal, "path": wirePath})
	if err != nil {
		return connectorapi.Listing{}, err
	}

	if code != 0 {
		return connectorapi.Listing{}, listingRefused(dir, reason(code))
	}

	var body struct {
		Files *[]wireFile `json:"file_list"`
		Total int         `json:"total"`
	}

	if err = json.Unmarshal(raw, &body); err != nil || body.Files == nil {
		return connectorapi.Listing{}, listingRefused(dir, "the printer answered with no file list")
	}

	entries := make([]connectorapi.File, 0, len(*body.Files))
	for _, f := range *body.Files {
		if f.Filename == "" {
			continue
		}

		entries = append(entries, f.entry(dir))
	}

	if body.Total > len(*body.Files) {
		// Never seen: the printer answered all of its files at once. The
		// paging parameters are unknown, so the shortfall is logged.
		s.log.Warn("list: the printer reported more files than it sent", "total", body.Total, "sent", len(*body.Files))
	}

	s.log.Debug("list: exit", "dir", dir, "entries", len(entries))

	return connectorapi.Listing{
		Directory: connectorapi.File{Path: dir, Name: dir[strings.LastIndex(dir, "/")+1:], Folder: true},
		Entries:   entries,
	}, nil
}

// fileListing is the listing of one file: method 1046 for its facts and 1045
// for its picture. A missing thumbnail is not an error.
func (s *Session) fileListing(ctx context.Context, storage, name string) (connectorapi.Listing, error) {
	raw, code, err := s.link.request(ctx, methodFileDetail, map[string]any{"storage_media": storage, "filename": name})
	if err != nil {
		return connectorapi.Listing{}, err
	}

	var detail wireFile
	if code != 0 || json.Unmarshal(raw, &detail) != nil || detail.Filename == "" {
		return connectorapi.Listing{}, listingRefused(joinPath(storage, name), fmt.Sprintf("no file of that name (code %d)", code))
	}

	file := detail.entry(storage)
	file.EstimatedSeconds = detail.PrintTime
	file.Material = detail.material()
	file.PrinterModel = "Centauri Carbon 2"

	thumb, tcode, terr := s.link.request(ctx, methodFileThumbnail, map[string]any{"storage_media": storage, "file_name": name})
	if terr == nil && tcode == 0 {
		var t struct {
			Thumbnail string `json:"thumbnail"`
		}

		if json.Unmarshal(thumb, &t) == nil && t.Thumbnail != "" {
			if png, decodeErr := base64.StdEncoding.DecodeString(t.Thumbnail); decodeErr == nil {
				file.Preview = png
			}
		}
	}

	s.log.Debug("list: file", "path", file.Path, "preview_bytes", len(file.Preview), "thumb_error", terr, "thumb_code", tcode)

	return connectorapi.Listing{Directory: file}, nil
}

// DeleteFile removes one file from internal storage with method 1047.
func (s *Session) DeleteFile(ctx context.Context, path string) error {
	if err := connectorapi.RefusePathEscape(path); err != nil {
		return err
	}

	storage, name := splitStoragePath(path)
	log := s.log.With("path", path)
	log.Info("delete: entry", "storage", storage, "name", name)

	_, code, err := s.link.request(ctx, methodDeleteFile, map[string]any{"storage_media": storage, "file_path": []string{name}})
	if err != nil {
		log.Warn("delete: no answer", "error", err)

		return err
	}

	if code != 0 {
		log.Warn("delete: refused", "code", code)

		return fileChangeRefused(path, reason(code))
	}

	log.Info("delete: exit, removed")

	return nil
}

// CreateFolder is not offered: the printer's protocol has no folder method
// that any source has captured.
func (s *Session) CreateFolder(_ context.Context, path string) error {
	return fileChangeRefused(path, "this printer has no folder method")
}

// DeleteFolder is not offered, as CreateFolder.
func (s *Session) DeleteFolder(_ context.Context, path string) error {
	return fileChangeRefused(path, "this printer has no folder method")
}

func listingRefused(path, why string) error {
	return connectorapi.ListingRefused.New(why).
		With(fault.StringParam("path", path), fault.StringParam("machine_reason", why), fault.StringParam("reason", why)).
		Wrap(connectorapi.ErrListingRefused)
}

func fileChangeRefused(path, why string) error {
	return connectorapi.FileChangeRefused.New(why).
		With(fault.StringParam("path", path), fault.StringParam("machine_reason", why), fault.StringParam("reason", why)).
		Wrap(connectorapi.ErrFileChangeRefused)
}
