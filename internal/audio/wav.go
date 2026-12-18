package audio

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// IsWAV reports whether b starts with a RIFF/WAVE header.
func IsWAV(b []byte) bool {
	return len(b) >= 12 && bytes.Equal(b[0:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WAVE"))
}

// DecodeWAV returns the samples and rate of a 16-bit mono PCM WAV file.
// A data size past the end of b (as streaming writers leave it) is clamped.
func DecodeWAV(b []byte) (pcm []byte, sampleRate int, err error) {
	if !IsWAV(b) {
		return nil, 0, fmt.Errorf("decode wav: no RIFF/WAVE header")
	}
	haveFmt := false
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int64(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		body := off + 8
		end := int64(body) + size
		if end > int64(len(b)) {
			end = int64(len(b))
		}
		switch id {
		case "fmt ":
			if end-int64(body) < 16 {
				return nil, 0, fmt.Errorf("decode wav: short fmt chunk")
			}
			f := b[body:end]
			format := binary.LittleEndian.Uint16(f[0:2])
			channels := binary.LittleEndian.Uint16(f[2:4])
			rate := binary.LittleEndian.Uint32(f[4:8])
			bits := binary.LittleEndian.Uint16(f[14:16])
			// 0xFFFE is WAVE_FORMAT_EXTENSIBLE, which still carries plain PCM here.
			if (format != 1 && format != 0xFFFE) || channels != 1 || bits != 16 || rate == 0 {
				return nil, 0, fmt.Errorf("decode wav: want 16-bit mono PCM, got format %d, %d channels, %d bits", format, channels, bits)
			}
			sampleRate = int(rate)
			haveFmt = true
		case "data":
			if !haveFmt {
				return nil, 0, fmt.Errorf("decode wav: data chunk before fmt")
			}
			return b[body:end], sampleRate, nil
		}
		off = int(end + size%2) // chunks are padded to an even size
	}
	return nil, 0, fmt.Errorf("decode wav: no data chunk")
}
