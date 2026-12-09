package inspect

import (
	"bytes"
	"encoding/binary"
	"io"
)

var (
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
	ktx2Magic = []byte("\xabKTX 20\xbb\r\n\x1a\n")
)

// imageSize reads an image's pixel size from its header: PNG, JPEG, WebP
// (lossy, lossless or extended) or KTX2, told apart by their bytes. ok is
// false for anything else, or a header too short or with a zero side.
func imageSize(r io.ReaderAt, n int64) (format string, w, h int, ok bool) {
	head := make([]byte, min(n, 32))
	if _, err := r.ReadAt(head, 0); err != nil && err != io.EOF {
		return "", 0, 0, false
	}
	le32 := func(b []byte) int { return int(binary.LittleEndian.Uint32(b)) }
	switch {
	case len(head) >= 24 && bytes.HasPrefix(head, pngMagic) && string(head[12:16]) == "IHDR":
		format, w, h = "png", int(binary.BigEndian.Uint32(head[16:])), int(binary.BigEndian.Uint32(head[20:]))
	case len(head) >= 28 && bytes.HasPrefix(head, ktx2Magic):
		format, w, h = "ktx2", le32(head[20:]), le32(head[24:])
	case len(head) >= 30 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		format = "webp"
		switch string(head[12:16]) {
		case "VP8 ":
			// The key frame's start code, then 14-bit sides.
			if !bytes.Equal(head[23:26], []byte{0x9d, 0x01, 0x2a}) {
				return "", 0, 0, false
			}
			w, h = int(binary.LittleEndian.Uint16(head[26:]))&0x3fff, int(binary.LittleEndian.Uint16(head[28:]))&0x3fff
		case "VP8L":
			if head[20] != 0x2f {
				return "", 0, 0, false
			}
			bits := le32(head[21:])
			w, h = bits&0x3fff+1, (bits>>14)&0x3fff+1
		case "VP8X":
			le24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
			w, h = le24(head[24:])+1, le24(head[27:])+1
		default:
			return "", 0, 0, false
		}
	case len(head) >= 2 && head[0] == 0xff && head[1] == 0xd8:
		format = "jpeg"
		if w, h, ok = jpegSize(r, n); !ok {
			return "", 0, 0, false
		}
	default:
		return "", 0, 0, false
	}
	if w <= 0 || h <= 0 {
		return "", 0, 0, false
	}
	return format, w, h, true
}

// jpegSize walks a JPEG's segments to its frame header (SOFn).
func jpegSize(r io.ReaderAt, n int64) (w, h int, ok bool) {
	pos := int64(2)
	var seg [9]byte
	for steps := 0; steps < 1<<16 && pos+4 <= n; steps++ {
		if _, err := r.ReadAt(seg[:2], pos); err != nil {
			return 0, 0, false
		}
		if seg[0] != 0xff {
			return 0, 0, false
		}
		marker := seg[1]
		switch {
		case marker == 0xff: // fill byte
			pos++
			continue
		case marker == 0x01 || marker >= 0xd0 && marker <= 0xd8: // no length
			pos += 2
			continue
		case marker == 0xd9 || marker == 0xda: // end of image, start of scan: no frame header first
			return 0, 0, false
		}
		if _, err := r.ReadAt(seg[2:4], pos+2); err != nil {
			return 0, 0, false
		}
		length := int64(binary.BigEndian.Uint16(seg[2:]))
		isSOF := marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc
		if isSOF {
			if _, err := r.ReadAt(seg[4:9], pos+4); err != nil {
				return 0, 0, false
			}
			return int(binary.BigEndian.Uint16(seg[7:])), int(binary.BigEndian.Uint16(seg[5:])), true
		}
		if length < 2 {
			return 0, 0, false
		}
		pos += 2 + length
	}
	return 0, 0, false
}
