package videofile

import (
	"strings"
	"testing"
)

func TestMIME(t *testing.T) {
	for _, tc := range []struct {
		header string
		size   int64
		want   string
	}{
		{"\x00\x00\x00\x10ftypisom0000", 16, "video/mp4"},
		{"\x00\x00\x00\x10ftypqt  0000", 16, "video/quicktime"},
		{"\x00\x00\x00\x10ftypavif0000", 16, ""},
		{"\x00\x00\x00\x18ftypisom0000", 16, ""},
		{"\x00\x00\x00\x10ftypisom0000", MaxSize + 1, ""},
		{"<html>login required", 20, ""},
	} {
		if MIME(strings.NewReader(tc.header), tc.size) != tc.want {
			t.Fatal("incorrect signature check")
		}
	}
}
