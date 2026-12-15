package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func TestReadNormalizedStdin(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want string
	}{
		{"utf8", []byte("中文\n"), "中文\n"},
		{"utf16 non-BMP and explicit replacement", append([]byte{0xff, 0xfe}, utf16Bytes(binary.LittleEndian, "🌏�")...), "🌏�"},
		{"utf8 repeated bom", append([]byte{0xef, 0xbb, 0xbf, 0xef, 0xbb, 0xbf}, []byte("中文")...), "中文"},
		{"utf16le", append([]byte{0xff, 0xfe}, utf16Bytes(binary.LittleEndian, "中文")...), "中文"},
		{"utf16be", append([]byte{0xfe, 0xff}, utf16Bytes(binary.BigEndian, "中文")...), "中文"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readNormalizedStdin(bytes.NewReader(tt.in))
			if err != nil || string(got) != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestReadNormalizedStdinRejectsOddUTF16ByteCount(t *testing.T) {
	_, err := readNormalizedStdin(bytes.NewReader([]byte{0xff, 0xfe, 0x2d}))
	if err == nil {
		t.Fatal("expected odd UTF-16 byte count error")
	}
}

func TestReadNormalizedStdinRejectsInvalidUTF8(t *testing.T) {
	_, err := readNormalizedStdin(bytes.NewReader([]byte{0xd6, 0xd0, 0xce, 0xc4}))
	if err == nil {
		t.Fatal("expected invalid UTF-8 error")
	}
}

func utf16Bytes(order binary.ByteOrder, value string) []byte {
	units := utf16.Encode([]rune(value))
	data := make([]byte, len(units)*2)
	for i, unit := range units {
		order.PutUint16(data[i*2:], unit)
	}
	return data
}

func TestReadNormalizedStdinRejectsUnpairedUTF16(t *testing.T) {
	for _, units := range [][]uint16{{0xD800}, {0xDC00}, {0xD800, 0x0041}, {0xD800, 0xD800}} {
		for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
			data := make([]byte, 2+len(units)*2)
			order.PutUint16(data, 0xFEFF)
			for i, u := range units {
				order.PutUint16(data[2+i*2:], u)
			}
			if _, err := readNormalizedStdin(bytes.NewReader(data)); err == nil {
				t.Fatalf("accepted unpaired UTF-16 %x", units)
			}
		}
	}
}
