//go:build windows

package ui

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"image/png"
	"testing"
)

func TestEncodeDIBToPNG32BitAnd24Bit(t *testing.T) {
	// 1. 2x2 32-bit bottom-up BI_RGB DIB with all-zero alpha (classic Win32 GDI bitmap).
	dib32 := make([]byte, 40+2*2*4)
	binary.LittleEndian.PutUint32(dib32[0:4], 40)
	binary.LittleEndian.PutUint32(dib32[4:8], 2)
	binary.LittleEndian.PutUint32(dib32[8:12], 2) // positive = bottom-up
	binary.LittleEndian.PutUint16(dib32[12:14], 1)
	binary.LittleEndian.PutUint16(dib32[14:16], 32)
	binary.LittleEndian.PutUint32(dib32[16:20], biRGB)

	// Bottom row (y=1 in final image): blue, green; Top row (y=0 in final image): red, white.
	// Stored in DIB as BGRA:
	// src row 0 (bottom, y=1): (0,0) blue=(255,0,0,0), (1,0) green=(0,255,0,0)
	copy(dib32[40:48], []byte{255, 0, 0, 0, 0, 255, 0, 0})
	// src row 1 (top, y=0): (0,0) red=(0,0,255,0), (1,0) white=(255,255,255,0)
	copy(dib32[48:56], []byte{0, 0, 255, 0, 255, 255, 255, 0})

	pngBytes, err := encodeDIBToPNG(dib32)
	if err != nil {
		t.Fatalf("encodeDIBToPNG(32-bit): %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 255, G: 0, B: 0, A: 255}) {
		t.Fatalf("top-left pixel = %+v, want opaque red", got)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 1)).(color.NRGBA); got != (color.NRGBA{R: 0, G: 0, B: 255, A: 255}) {
		t.Fatalf("bottom-left pixel = %+v, want opaque blue", got)
	}

	// 2. 1x1 24-bit top-down BI_RGB DIB (4-byte padded stride).
	dib24 := make([]byte, 40+4)
	binary.LittleEndian.PutUint32(dib24[0:4], 40)
	binary.LittleEndian.PutUint32(dib24[4:8], 1)
	minusOne := int32(-1)
	binary.LittleEndian.PutUint32(dib24[8:12], uint32(minusOne))
	binary.LittleEndian.PutUint16(dib24[12:14], 1)
	binary.LittleEndian.PutUint16(dib24[14:16], 24)
	copy(dib24[40:43], []byte{0x30, 0x20, 0x10}) // B=0x30, G=0x20, R=0x10

	png24, err := encodeDIBToPNG(dib24)
	if err != nil {
		t.Fatalf("encodeDIBToPNG(24-bit): %v", err)
	}
	dec24, err := png.Decode(bytes.NewReader(png24))
	if err != nil {
		t.Fatalf("png.Decode(24-bit): %v", err)
	}
	if got := color.NRGBAModel.Convert(dec24.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xFF}) {
		t.Fatalf("24-bit pixel = %+v, want {R:16 G:32 B:48 A:255}", got)
	}
}
