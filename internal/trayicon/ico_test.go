package trayicon

import (
	"encoding/binary"
	"testing"
)

func TestLoadIconAcceptsEncodedDIB(t *testing.T) {
	handle, err := LoadIcon(DefaultICO())
	if err != nil {
		t.Fatalf("LoadIcon(DefaultICO) failed: %v", err)
	}
	if handle == 0 {
		t.Fatalf("LoadIcon(DefaultICO) returned a null handle")
	}
	DestroyIcon(handle)
}

func TestEncodeICOHasAllFramesAndValidDIB(t *testing.T) {
	sizes := []int{16, 32, 48}
	ico := EncodeICO(sizes...)
	if got := binary.LittleEndian.Uint16(ico[2:4]); got != 1 {
		t.Fatalf("ICO type = %d, want 1", got)
	}
	if got := int(binary.LittleEndian.Uint16(ico[4:6])); got != len(sizes) {
		t.Fatalf("ICO count = %d, want %d", got, len(sizes))
	}
	for i, sz := range sizes {
		entry := 6 + i*16
		if int(ico[entry]) != sz || int(ico[entry+1]) != sz {
			t.Fatalf("frame %d dimension = %dx%d, want %dx%d", i, ico[entry], ico[entry+1], sz, sz)
		}
		size := int(binary.LittleEndian.Uint32(ico[entry+8 : entry+12]))
		offset := int(binary.LittleEndian.Uint32(ico[entry+12 : entry+16]))
		if offset+size > len(ico) {
			t.Fatalf("frame %d out of bounds", i)
		}
		// BITMAPINFOHEADER check: biSize=40, width=sz, height=2*sz, bitcount=32
		hdr := ico[offset : offset+40]
		if binary.LittleEndian.Uint32(hdr[0:4]) != 40 {
			t.Fatalf("frame %d biSize != 40", i)
		}
		if int(int32(binary.LittleEndian.Uint32(hdr[4:8]))) != sz {
			t.Fatalf("frame %d width mismatch", i)
		}
		if int(int32(binary.LittleEndian.Uint32(hdr[8:12]))) != sz*2 {
			t.Fatalf("frame %d height mismatch", i)
		}
		if binary.LittleEndian.Uint16(hdr[14:16]) != 32 {
			t.Fatalf("frame %d bitcount != 32", i)
		}
	}
}

func TestRenderIconDeterministicAndNonEmpty(t *testing.T) {
	a := EncodeICO(32)
	b := EncodeICO(32)
	if len(a) != len(b) {
		t.Fatalf("non-deterministic icon encoding")
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("non-deterministic icon at byte %d", i)
		}
	}
	// The icon must not be a blank/transparent square.
	img := renderIcon(32)
	opaque := 0
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a > 0 {
				opaque++
			}
		}
	}
	if opaque < 300 {
		t.Fatalf("icon looks blank: only %d opaque pixels", opaque)
	}
}
