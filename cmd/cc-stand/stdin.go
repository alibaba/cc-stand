package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf16"
	"unicode/utf8"
)

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

var errLossyOutboundStdin = errors.New("stdin appears lossily encoded by Windows PowerShell; use UTF-8 no-BOM input or set CC_STAND_ALLOW_LOSSY_STDIN=1 for intentional question-mark content")

func readNormalizedStdin(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	for bytes.HasPrefix(data, utf8BOM) {
		data = data[len(utf8BOM):]
	}
	if len(data) < 2 {
		return validateNormalizedStdin(data)
	}

	var order binary.ByteOrder
	switch {
	case data[0] == 0xff && data[1] == 0xfe:
		order = binary.LittleEndian
	case data[0] == 0xfe && data[1] == 0xff:
		order = binary.BigEndian
	default:
		return validateNormalizedStdin(data)
	}
	data = data[2:]
	if len(data)%2 != 0 {
		return nil, fmt.Errorf("decode UTF-16 stdin: odd byte count %d", len(data))
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = order.Uint16(data[i*2:])
	}
	// Reject lossy transcoding before JSON field decoders see the input.
	// utf16.Decode otherwise silently turns a lone surrogate into U+FFFD.
	for i := 0; i < len(units); i++ {
		unit := units[i]
		if unit >= 0xD800 && unit <= 0xDBFF {
			if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
				return nil, fmt.Errorf("decode UTF-16 stdin: unpaired surrogate")
			}
			i++
		} else if unit >= 0xDC00 && unit <= 0xDFFF {
			return nil, fmt.Errorf("decode UTF-16 stdin: unpaired surrogate")
		}
	}
	return validateNormalizedStdin([]byte(string(utf16.Decode(units))))
}

func validateNormalizedStdin(data []byte) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("decode stdin: invalid UTF-8")
	}
	return data, nil
}
