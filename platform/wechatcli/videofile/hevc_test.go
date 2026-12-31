package videofile

import (
	"bytes"
	"encoding/binary"
	"net/http/httptest"
	"os"
	"testing"
)

func TestNormalizeHEVC(t *testing.T) {
	box := func(name string, b []byte) []byte {
		head := binary.BigEndian.AppendUint32(nil, uint32(len(b)+8))
		return append(append(head, name...), b...)
	}
	makeVideo := func(codec string, config bool) []byte {
		entry := make([]byte, 78)
		if config {
			c := make([]byte, 23)
			c[0], c[22] = 1, 3
			for _, typ := range []byte{32, 33, 34} {
				c = append(c, typ, 0, 1, 0, 2, typ<<1, 1)
			}
			entry = append(entry, box("hvcC", c)...)
		}
		track := box("stsd", append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, box(codec, entry)...))
		for _, name := range []string{"stbl", "minf", "mdia", "trak", "moov"} {
			track = box(name, track)
		}
		out := box("ftyp", []byte("isom0000"))
		out = append(out, box("mdat", []byte("hev1 sample hev1"))...)
		return append(out, track...)
	}
	for _, tc := range []struct {
		codec, want      string
		config, truncate bool
	}{
		{"hev1", "hvc1", true, false}, {"avc1", "avc1", true, false}, {"hvc1", "hvc1", true, false},
		{"hev1", "hev1", false, false}, {"hev1", "hev1", true, true},
	} {
		data, want := makeVideo(tc.codec, tc.config), makeVideo(tc.want, tc.config)
		if tc.truncate {
			data, want = data[:len(data)-1], want[:len(want)-1]
		}
		f, err := os.CreateTemp(t.TempDir(), "hevc")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if err := NormalizeHEVC(f, info.Size()); err != nil {
			t.Fatal(err)
		}
		for _, part := range []bool{false, true} {
			if _, err := f.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/media", nil)
			code, b := 200, want
			if part {
				req.Header.Set("Range", "bytes=60-130")
				code, b = 206, want[60:131]
			}
			res := httptest.NewRecorder()
			Serve(res, req, f, info)
			if res.Code != code || !bytes.Equal(res.Body.Bytes(), b) {
				t.Fatal("unsafe HEVC edit or inconsistent range", tc)
			}
		}
	}
}
