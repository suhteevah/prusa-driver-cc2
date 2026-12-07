package elegoocc2

import (
	"context"
	"crypto/md5" //nolint:gosec // the printer's protocol requires MD5 as a transfer checksum, not for security.
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// uploadChunk is the size of one ranged PUT. A fresh connection per chunk is
// answered with HTTP 429 on the fourth chunk, and a retried chunk corrupts the
// file, so every chunk goes over one kept-alive connection and none is retried.
const uploadChunk = 1 << 20

const uploadPath = "/upload"

// Send puts one file on the printer's internal storage.
//
// The printer wants the file's MD5 in every chunk's headers, so the content is
// read twice: once to hash it, once to send it. Content never holds the whole
// file in memory and neither does this.
//
// TODO(verify on hardware): the upload answer and a multi-chunk upload were
// never measured by the sources; the file list is not checked after the
// transfer, so the last progress report carries a warning instead.
func (s *Session) Send(ctx context.Context, up connectorapi.Upload) error {
	if !s.transferMu.TryLock() {
		return connectorapi.ErrTransferBusy
	}
	defer s.transferMu.Unlock()

	started := time.Now()
	total := up.Content.Size()
	name := path.Base(up.Path)
	log := s.log.With("path", up.Path, "bytes", total)
	log.Info("upload: entry")

	if err := connectorapi.RefusePathEscape(up.Path); err != nil {
		return err
	}

	if total <= 0 {
		return fmt.Errorf("%w: refusing to upload an empty file", connectorapi.ErrTransferRefused)
	}

	model, err := slicedFor(ctx, up.Content)
	if err != nil {
		return fmt.Errorf("%w: reading the file: %w", connectorapi.ErrTransferFailed, err)
	}

	log.Debug("upload: sliced for", "model", model)

	if refusal := refuseOtherPrinter(up.Path, model); refusal != nil {
		log.Warn("upload: refused, sliced for another printer", "model", model)

		return refusal
	}

	digest, err := md5Of(ctx, up.Content)
	if err != nil {
		return fmt.Errorf("%w: hashing the file: %w", connectorapi.ErrTransferFailed, err)
	}

	log.Debug("upload: hashed", "md5", digest)

	report := func(p connectorapi.Progress) {
		if up.Progress != nil {
			up.Progress(p)
		}
	}

	client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1, MaxIdleConnsPerHost: 1}}
	defer client.CloseIdleConnections()

	report(connectorapi.Progress{Total: total})

	for offset := int64(0); offset < total; offset += uploadChunk {
		end := min(offset+uploadChunk, total) - 1

		if err = s.putChunk(ctx, client, up.Content, name, digest, offset, end, total); err != nil {
			log.Warn("upload: failed", "offset", offset, "error", err, "elapsed", time.Since(started))

			return err
		}

		log.Debug("upload: chunk sent", "offset", offset, "end", end)
		report(connectorapi.Progress{Total: total, Sent: end + 1})
	}

	report(connectorapi.Progress{
		Total: total, Sent: total,
		Warning: "the printer's file list was not read back, so the name and length on its storage are unconfirmed",
	})

	log.Info("upload: exit", "elapsed", time.Since(started))

	return nil
}

func (s *Session) putChunk(
	ctx context.Context, client *http.Client, content connectorapi.Content,
	name, digest string, offset, end, total int64,
) error {
	reader, err := content.Open(ctx, offset)
	if err != nil {
		return fmt.Errorf("%w: reading the file at %d: %w", connectorapi.ErrTransferFailed, offset, err)
	}

	defer func() { _ = reader.Close() }()

	length := end - offset + 1

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.target.httpBase+uploadPath,
		io.LimitReader(reader, length))
	if err != nil {
		return fmt.Errorf("elegoo-cc2: build the upload request: %w", err)
	}

	req.ContentLength = length
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, end, total))
	req.Header.Set("X-File-Name", name)
	req.Header.Set("X-File-MD5", digest)
	req.Header.Set("X-Token", s.target.accessCode)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: at byte %d: %w", connectorapi.ErrTransferFailed, offset, err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return AccessCodeRefused.New("the printer refused the access code for the upload").
			With(fault.StringParam("address", s.target.httpBase))
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("%w: HTTP %d at byte %d: %s", connectorapi.ErrTransferRefused, resp.StatusCode, offset, head(body))
	}

	// The printer may answer 200 with a refusal in the body.
	if code := errorCode(json.RawMessage(body)); code != 0 {
		return fmt.Errorf("%w: at byte %d: %s", connectorapi.ErrTransferRefused, offset, reason(code))
	}

	return nil
}

func md5Of(ctx context.Context, content connectorapi.Content) (string, error) {
	reader, err := content.Open(ctx, 0)
	if err != nil {
		return "", err
	}

	defer func() { _ = reader.Close() }()

	hash := md5.New() //nolint:gosec // required by the printer's protocol.

	n, err := io.Copy(hash, reader)
	if err != nil {
		return "", err
	}

	if n != content.Size() {
		return "", errors.New("the content is " + strconv.FormatInt(n, 10) + " bytes, not the size it reported")
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}
