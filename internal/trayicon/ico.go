package trayicon

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"unsafe"

	"golang.org/x/sys/windows"
)

const iconSize = 32

var (
	modUser32                    = windows.NewLazySystemDLL("user32.dll")
	procCreateIconFromResourceEx = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = modUser32.NewProc("DestroyIcon")
)

// renderIcon draws the shared T3 Usage mark at the given square size.
// It is the single source of truth for the tray icon, window icon and exe icon.
func renderIcon(size int) *image.NRGBA {
	if size < 16 {
		size = 16
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	bg := color.NRGBA{R: 20, G: 24, B: 38, A: 255}
	border := color.NRGBA{R: 59, G: 130, B: 246, A: 255}
	bar1 := color.NRGBA{R: 96, G: 165, B: 250, A: 255}
	bar2 := color.NRGBA{R: 52, G: 211, B: 153, A: 255}
	bar3 := color.NRGBA{R: 167, G: 139, B: 250, A: 255}

	scale := func(v int) int { return v * size / iconSize }
	radius := scale(6)
	if radius < 2 {
		radius = 2
	}
	edge := scale(2)
	if edge < 1 {
		edge = 1
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			// Rounded square mask (radius 6)
			dx, dy := 0, 0
			if x < radius {
				dx = radius - x
			} else if x >= size-radius {
				dx = x - (size - radius - 1)
			}
			if y < radius {
				dy = radius - y
			} else if y >= size-radius {
				dy = y - (size - radius - 1)
			}
			if dx*dx+dy*dy > radius*radius {
				continue
			}
			if x < edge || x >= size-edge || y < edge || y >= size-edge || dx*dx+dy*dy > (radius-1)*(radius-1) {
				img.SetNRGBA(x, y, border)
			} else {
				img.SetNRGBA(x, y, bg)
			}
		}
	}

	fillRect := func(x0, y0, x1, y1 int, c color.NRGBA) {
		ax0, ay0, ax1, ay1 := scale(x0), scale(y0), scale(x1), scale(y1)
		if ax1 <= ax0 {
			ax1 = ax0 + 1
		}
		if ay1 <= ay0 {
			ay1 = ay0 + 1
		}
		if ax1 > size {
			ax1 = size
		}
		if ay1 > size {
			ay1 = size
		}
		for y := ay0; y < ay1; y++ {
			for x := ax0; x < ax1; x++ {
				img.SetNRGBA(x, y, c)
			}
		}
	}
	// Three ascending token usage bars
	fillRect(6, 17, 11, 25, bar1)
	fillRect(13, 12, 18, 25, bar2)
	fillRect(20, 7, 25, 25, bar3)
	return img
}

// EncodeICO packages the T3 Usage mark at the given sizes into a BMP-encoded
// multi-resolution ICO file (32-bit DIB entries, which Windows Explorer,
// the taskbar and the tray all accept; old shell code paths reject PNG frames).
func EncodeICO(sizes ...int) []byte {
	if len(sizes) == 0 {
		sizes = []int{32}
	}
	images := make([][]byte, 0, len(sizes))
	for _, sz := range sizes {
		images = append(images, encodeDIB(renderIcon(sz)))
	}
	var ico bytes.Buffer
	_ = binary.Write(&ico, binary.LittleEndian, uint16(0))
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
	_ = binary.Write(&ico, binary.LittleEndian, uint16(len(sizes)))
	offset := uint32(6 + 16*len(sizes))
	for i, sz := range sizes {
		b := byte(sz)
		if sz >= 256 {
			b = 0
		}
		ico.WriteByte(b)
		ico.WriteByte(b)
		ico.WriteByte(0)
		ico.WriteByte(0)
		_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
		_ = binary.Write(&ico, binary.LittleEndian, uint16(32))
		_ = binary.Write(&ico, binary.LittleEndian, uint32(len(images[i])))
		_ = binary.Write(&ico, binary.LittleEndian, offset)
		offset += uint32(len(images[i]))
	}
	for _, img := range images {
		ico.Write(img)
	}
	return ico.Bytes()
}

// encodeDIB serializes an NRGBA image as a 32bpp bottom-up BITMAPINFOHEADER
// DIB with an AND mask, which is the classic ICO frame layout.
func encodeDIB(img *image.NRGBA) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var buf bytes.Buffer
	// BITMAPINFOHEADER
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40)) // biSize
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))   // biWidth
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2)) // biHeight (XOR+AND)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))  // biPlanes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32)) // biBitCount
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // BI_RGB
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // biSizeImage
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	// XOR bitmap: bottom-up BGRA
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(b.Min.X+x, b.Min.Y+y)
			buf.WriteByte(c.B)
			buf.WriteByte(c.G)
			buf.WriteByte(c.R)
			buf.WriteByte(c.A)
		}
	}
	// AND mask: 1 = transparent, bottom-up, rows padded to 32 bits
	rowBytes := ((w + 31) / 32) * 4
	row := make([]byte, rowBytes)
	for y := h - 1; y >= 0; y-- {
		for i := range row {
			row[i] = 0
		}
		for x := 0; x < w; x++ {
			if img.NRGBAAt(b.Min.X+x, b.Min.Y+y).A < 128 {
				row[x/8] |= 1 << uint(7-(x%8))
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

// DefaultICO builds a crisp 32x32 ICO icon representing T3 Usage bars.
func DefaultICO() []byte {
	return EncodeICO(32)
}

func LoadIcon(data []byte) (windows.Handle, error) {
	if len(data) < 22 || binary.LittleEndian.Uint16(data[0:2]) != 0 ||
		binary.LittleEndian.Uint16(data[2:4]) != 1 {
		return 0, errors.New("invalid ICO header")
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	end := 6 + count*16
	if count == 0 || end > len(data) {
		return 0, errors.New("invalid ICO directory")
	}
	size := uint64(binary.LittleEndian.Uint32(data[14:18]))
	offset := uint64(binary.LittleEndian.Uint32(data[18:22]))
	if size == 0 || offset < uint64(end) || offset+size > uint64(len(data)) {
		return 0, errors.New("invalid ICO image range")
	}
	payload := data[offset : offset+size]
	const iconResourceVersion = 0x00030000
	handle, _, err := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&payload[0])),
		uintptr(len(payload)),
		1,
		iconResourceVersion,
		iconSize,
		iconSize,
		0,
	)
	if handle == 0 {
		return 0, fmt.Errorf("decode Windows icon resource: %w", err)
	}
	return windows.Handle(handle), nil
}

func DestroyIcon(handle windows.Handle) {
	if handle != 0 {
		procDestroyIcon.Call(uintptr(handle))
	}
}
