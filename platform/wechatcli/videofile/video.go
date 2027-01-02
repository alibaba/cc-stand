// Package videofile checks the ISO BMFF signature at both cache and HTTP boundaries.
package videofile

import (
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"os"
)

// ErrUnavailable is safe to transport across the CLI boundary.
var ErrUnavailable = errors.New("wechat video credentials unavailable")

const MaxSize = 64 << 20

func MIME(r io.ReaderAt, size int64) string {
	var h [16]byte
	if size < 16 || size > MaxSize {
		return ""
	}
	if _, err := r.ReadAt(h[:], 0); err != nil {
		return ""
	}
	n := int64(binary.BigEndian.Uint32(h[:4]))
	if n < 16 || n > size || n%4 != 0 || string(h[4:8]) != "ftyp" {
		return ""
	}
	switch string(h[8:12]) {
	case "qt  ":
		return "video/quicktime"
	case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "mp41", "mp42", "M4V ", "avc1", "hvc1", "dash":
		return "video/mp4"
	}
	return ""
}

// Serve reads the same validated, immutable file for full and partial requests.
func Serve(w http.ResponseWriter, r *http.Request, f *os.File, info os.FileInfo) {
	typ := MIME(f, info.Size())
	if typ == "" || r.Context().Err() != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", info.ModTime(), f)
}
