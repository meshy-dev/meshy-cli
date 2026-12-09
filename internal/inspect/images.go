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

// ktx2Header is the size of a KTX2 file's identifier, header and index.
const ktx2Header = 80

// imageSize reads an image's pixel size from its header: PNG, JPEG, WebP
// (lossy, lossless or extended) or KTX2, told apart by their bytes. ok is
// false for anything else, for a header that is not all there (the whole
// PNG IHDR chunk, the KTX2 header and index, the WebP chunk's size fields,
// the JPEG frame header), and for a zero side.
func imageSize(r io.ReaderAt, n int64) (format string, w, h int, ok bool) {
	head := make([]byte, min(n, ktx2Header))
	if _, err := r.ReadAt(head, 0); err != nil && err != io.EOF {
		return "", 0, 0, false
	}
	le32 := func(b []byte) int { return int(binary.LittleEndian.Uint32(b)) }
	switch {
	case bytes.HasPrefix(head, pngMagic):
		// IHDR first: its length (13), type, data and CRC.
		if len(head) < 33 || binary.BigEndian.Uint32(head[8:]) != 13 || string(head[12:16]) != "IHDR" {
			return "", 0, 0, false
		}
		format, w, h = "png", int(binary.BigEndian.Uint32(head[16:])), int(binary.BigEndian.Uint32(head[20:]))
	case bytes.HasPrefix(head, ktx2Magic):
		if len(head) < ktx2Header {
			return "", 0, 0, false
		}
		format, w, h = "ktx2", le32(head[20:]), le32(head[24:])
	case len(head) >= 20 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		format = "webp"
		// The first chunk must hold the bytes its sides are read from,
		// inside what the RIFF header declares and what was read.
		riff := 8 + int64(binary.LittleEndian.Uint32(head[4:]))
		chunk := min(int64(binary.LittleEndian.Uint32(head[16:])), min(int64(len(head)), riff)-20)
		switch string(head[12:16]) {
		case "VP8 ":
			// A frame tag, the key frame's start code, then 14-bit sides.
			if chunk < 10 || !bytes.Equal(head[23:26], []byte{0x9d, 0x01, 0x2a}) {
				return "", 0, 0, false
			}
			w, h = int(binary.LittleEndian.Uint16(head[26:]))&0x3fff, int(binary.LittleEndian.Uint16(head[28:]))&0x3fff
		case "VP8L":
			if chunk < 5 || head[20] != 0x2f {
				return "", 0, 0, false
			}
			bits := le32(head[21:])
			w, h = bits&0x3fff+1, (bits>>14)&0x3fff+1
		case "VP8X":
			if chunk < 10 {
				return "", 0, 0, false
			}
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
	var seg [10]byte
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
			// Precision, height, width, the component count and three
			// bytes per component: that length, all of it in the file.
			if length < 8 || pos+2+length > n {
				return 0, 0, false
			}
			if _, err := r.ReadAt(seg[4:10], pos+4); err != nil {
				return 0, 0, false
			}
			if components := int64(seg[9]); components == 0 || length != 8+3*components {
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
