// Package imagefile validates local and remote WeChat image bytes.
package imagefile

import (
	"bytes"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

const MaxSize = 10 << 20

// Read only explicit absolute regular files. Recheck the open handle to
// prevent a path substitution between validation and reading.
func Read(path string) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, os.ErrInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxSize {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil || int64(len(data)) != info.Size() || !Valid(data) {
		return nil, os.ErrInvalid
	}
	return data, nil
}

func Valid(b []byte) bool {
	if len(b) == 0 || len(b) > MaxSize {
		return false
	}
	switch http.DetectContentType(b) {
	case "image/jpeg", "image/png", "image/gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
		if err != nil || !validSize(cfg.Width, cfg.Height) {
			return false
		}
		_, _, err = image.Decode(bytes.NewReader(b))
		return err == nil
	case "image/webp":
		return validWebP(b)
	}
	return false
}

func validSize(width, height int) bool {
	return width > 0 && height > 0 && int64(width)*int64(height) <= 40_000_000
}

// The standard library does not decode WebP. Check the RIFF boundaries,
// frame signature and dimensions instead of relying on the MIME header.
func validWebP(b []byte) bool {
	if len(b) < 20 || uint64(binary.LittleEndian.Uint32(b[4:]))+8 != uint64(len(b)) {
		return false
	}
	for b = b[12:]; len(b) >= 8; {
		size := int(binary.LittleEndian.Uint32(b[4:]))
		if size < 0 || size > len(b)-8 {
			return false
		}
		kind := string(b[:4])
		switch kind {
		case "VP8 ", "VP8L", "ANMF":
			width, height := webPChunkSize(kind, b[8:8+size])
			return width > 0 && height > 0
		case "VP8X":
			// An extended canvas still needs a valid frame.
			if width, _ := webPChunkSize(kind, b[8:8+size]); width == 0 {
				return false
			}
		}
		n := 8 + size + size%2
		if n > len(b) {
			return false
		}
		b = b[n:]
	}
	return false
}

// WebPSize reads only the leading frame or extended canvas header. Animated
// images use the canvas dimensions, not those of an individual frame.
func WebPSize(r io.Reader, size int64) (int, int) {
	var header [20]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:4]) != "RIFF" || string(header[8:12]) != "WEBP" ||
		int64(binary.LittleEndian.Uint32(header[4:]))+8 != size {
		return 0, 0
	}
	n := int64(binary.LittleEndian.Uint32(header[16:]))
	if n > size-20 {
		return 0, 0
	}
	var data [25]byte
	payload := data[:min(n, int64(len(data)))]
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, 0
	}
	return webPChunkSize(string(header[12:16]), payload)
}

func webPChunkSize(kind string, payload []byte) (int, int) {
	u24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	var width, height int
	switch {
	case kind == "VP8 " && len(payload) > 10 && string(payload[3:6]) == "\x9d\x01\x2a":
		width = int(binary.LittleEndian.Uint16(payload[6:]) & 0x3fff)
		height = int(binary.LittleEndian.Uint16(payload[8:]) & 0x3fff)
	case kind == "VP8L" && len(payload) > 5 && payload[0] == 0x2f:
		dims := binary.LittleEndian.Uint32(payload[1:])
		width, height = int(dims&0x3fff)+1, int((dims>>14)&0x3fff)+1
	case kind == "VP8X" && len(payload) == 10:
		width, height = 1+u24(payload[4:]), 1+u24(payload[7:])
	case kind == "ANMF" && len(payload) > 24:
		width, height = 1+u24(payload[6:]), 1+u24(payload[9:])
	}
	if !validSize(width, height) {
		return 0, 0
	}
	return width, height
}
