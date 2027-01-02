package videofile

import (
	"encoding/binary"
	"io"
	"os"
)

// A VisualSampleEntry has a 78-byte fixed header after its box header.
// Only retag entries with parameter sets in hvcC. Never search/replace in
// mdat, rewrite offsets, or guess at truncated/unsupported box layouts.
func NormalizeHEVC(f *os.File, size int64) error {
	var edits []int64
	path := [...]string{"moov", "trak", "mdia", "minf", "stbl", "stsd", "hev1", "hvcC"}
	budget := 4096
	var walk func(int64, int64, int, int64) bool
	walk = func(start, end int64, depth int, entry int64) bool {
		var entries uint32
		if path[depth] == "hev1" {
			var head [8]byte // FullBox version/flags, entry_count
			if end-start < 8 {
				return false
			}
			if _, err := f.ReadAt(head[:], start); err != nil || head[0] != 0 {
				return false
			}
			entries = binary.BigEndian.Uint32(head[4:])
			start += 8
		}
		for start < end {
			budget--
			if budget < 0 || end-start < 8 {
				return false
			}
			var header [8]byte
			if _, err := f.ReadAt(header[:], start); err != nil {
				return false
			}
			kind := string(header[4:])
			length := int64(binary.BigEndian.Uint32(header[:4]))
			content := start + 8
			switch length {
			case 0:
				length = end - start
			case 1:
				if end-content < 8 {
					return false
				}
				if _, err := f.ReadAt(header[:], content); err != nil {
					return false
				}
				length = int64(binary.BigEndian.Uint64(header[:]))
				content += 8
			}
			if length < content-start || length > end-start {
				return false
			}
			next := start + length
			if path[depth] == "hev1" {
				if entries == 0 {
					return false
				}
				entries--
			}
			if kind == path[depth] {
				switch kind {
				case "hev1":
					if next-content < 78 || !walk(content+78, next, depth+1, start+4) {
						return false
					}
				case "hvcC":
					if hasHEVCConfig(io.NewSectionReader(f, content, next-content)) {
						edits = append(edits, entry)
					}
				default:
					if !walk(content, next, depth+1, 0) {
						return false
					}
				}
			}
			start = next
		}
		return entries == 0
	}
	if !walk(0, size, 0, 0) {
		return nil
	}
	for _, offset := range edits {
		if _, err := f.WriteAt([]byte("hvc1"), offset); err != nil {
			return err
		}
	}
	return nil
}

func hasHEVCConfig(r *io.SectionReader) bool {
	if r.Size() > 1<<20 {
		return false
	}
	b, err := io.ReadAll(r)
	if err != nil || len(b) < 23 || b[0] != 1 {
		return false
	}
	arrays := int(b[22])
	b = b[23:]
	var sets uint8
	for range arrays {
		if len(b) < 3 {
			return false
		}
		kind, count := b[0]&63, int(binary.BigEndian.Uint16(b[1:3]))
		b = b[3:]
		for range count {
			if len(b) < 2 {
				return false
			}
			n := int(binary.BigEndian.Uint16(b[:2]))
			b = b[2:]
			if n < 2 || n > len(b) || b[0]>>1&63 != kind {
				return false
			}
			if kind >= 32 && kind <= 34 {
				sets |= 1 << (kind - 32)
			}
			b = b[n:]
		}
	}
	return len(b) == 0 && sets == 7 // VPS, SPS and PPS
}
