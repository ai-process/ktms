package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// wav builds a RIFF/WAVE file; extra chunks go between fmt and data.
func wav(channels, bits uint16, rate uint32, dataSize uint32, data []byte, extra ...[]byte) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, channels)
	_ = binary.Write(&b, binary.LittleEndian, rate)
	_ = binary.Write(&b, binary.LittleEndian, rate*uint32(channels)*uint32(bits)/8)
	_ = binary.Write(&b, binary.LittleEndian, channels*bits/8)
	_ = binary.Write(&b, binary.LittleEndian, bits)
	for _, e := range extra {
		b.Write(e)
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, dataSize)
	b.Write(data)
	return b.Bytes()
}

func TestDecodeWAV(t *testing.T) {
	samples := []byte{1, 2, 3, 4, 5, 6}
	// An odd-sized LIST chunk is padded to an even size before data.
	list := append([]byte("LIST\x03\x00\x00\x00abc"), 0)

	cases := []struct {
		name string
		in   []byte
	}{
		{"plain", wav(1, 16, 24000, 6, samples)},
		{"extra chunk", wav(1, 16, 24000, 6, samples, list)},
		{"streaming size", wav(1, 16, 24000, 0xFFFFFFFF, samples)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !IsWAV(c.in) {
				t.Fatal("IsWAV = false")
			}
			pcm, rate, err := DecodeWAV(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if rate != 24000 || !bytes.Equal(pcm, samples) {
				t.Fatalf("got rate %d, pcm %v", rate, pcm)
			}
		})
	}
}

func TestDecodeWAVRejects(t *testing.T) {
	cases := map[string][]byte{
		"raw pcm": {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
		"stereo":  wav(2, 16, 24000, 4, []byte{1, 2, 3, 4}),
		"8-bit":   wav(1, 8, 8000, 2, []byte{1, 2}),
		"no data": wav(1, 16, 24000, 0, nil)[:36],
	}
	for name, in := range cases {
		if _, _, err := DecodeWAV(in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if IsWAV([]byte("OggS")) {
		t.Error("IsWAV(OggS) = true")
	}
}
