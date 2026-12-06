//go:build windows

package ui

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math/bits"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	cfHDrop       = 15

	biRGB       = 0
	biBitfields = 3
)

var (
	user32DLL                      = syscall.NewLazyDLL("user32.dll")
	shell32DLL                     = syscall.NewLazyDLL("shell32.dll")
	procOpenClipboard              = user32DLL.NewProc("OpenClipboard")
	procCloseClipboard             = user32DLL.NewProc("CloseClipboard")
	procIsClipboardFormatAvailable = user32DLL.NewProc("IsClipboardFormatAvailable")
	procGetClipboardData           = user32DLL.NewProc("GetClipboardData")
	procRegisterClipboardFormatW   = user32DLL.NewProc("RegisterClipboardFormatW")
	procDragQueryFileW             = shell32DLL.NewProc("DragQueryFileW")
	kernel32ClipDLL                = syscall.NewLazyDLL("kernel32.dll")
	procGlobalLock                 = kernel32ClipDLL.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32ClipDLL.NewProc("GlobalUnlock")
	procGlobalSize                 = kernel32ClipDLL.NewProc("GlobalSize")
	procRtlMoveMemory              = kernel32ClipDLL.NewProc("RtlMoveMemory")
	pngMagicHeader                 = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
)

func readSystemClipboard(ctx context.Context, preferImage bool) (ClipboardPayload, error) {
	payload, needFallbackImage, err := readWin32Clipboard(preferImage)
	if err != nil {
		return ClipboardPayload{}, err
	}
	if needFallbackImage {
		pngBytes, fbErr := fallbackPowerShellClipboardPNG(ctx)
		if fbErr == nil && len(pngBytes) > 0 {
			payload.ImagePNG = pngBytes
		}
	}
	return payload, nil
}

func readWin32Clipboard(preferImage bool) (payload ClipboardPayload, needFallbackImage bool, err error) {
	opened := false
	for attempt := 0; attempt < 6; attempt++ {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			opened = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !opened {
		return ClipboardPayload{}, false, errors.New("clipboard is busy")
	}
	defer procCloseClipboard.Call()

	// 1. Check copied files in Explorer / chat apps (`CF_HDROP`).
	files := readWin32HDropLocked()
	if preferImage {
		var imgFiles []string
		for _, f := range files {
			if isSupportedImagePath(f) {
				imgFiles = append(imgFiles, f)
			}
		}
		if len(imgFiles) > 0 {
			return ClipboardPayload{Files: imgFiles}, false, nil
		}
		if pngData, fb := readWin32ImagePNGDataLocked(); len(pngData) > 0 || fb {
			return ClipboardPayload{ImagePNG: pngData}, fb, nil
		}
		return ClipboardPayload{}, false, nil
	}

	if len(files) > 0 {
		return ClipboardPayload{Files: files}, false, nil
	}

	// 2. Check Unicode text (`CF_UNICODETEXT`). Screenshots (`Win+Shift+S`, Snipaste,
	// browser "Copy image") do not populate `CF_UNICODETEXT`, whereas code/spreadsheets do.
	text := readWin32UnicodeTextLocked()
	if text != "" {
		return ClipboardPayload{Text: text}, false, nil
	}

	// 3. Extract clipboard screenshot / bitmap (`PNG` or `CF_DIB`).
	if pngData, fb := readWin32ImagePNGDataLocked(); len(pngData) > 0 || fb {
		return ClipboardPayload{ImagePNG: pngData}, fb, nil
	}
	return ClipboardPayload{}, false, nil
}

func isClipFormatAvailable(format uintptr) bool {
	r, _, _ := procIsClipboardFormatAvailable.Call(format)
	return r != 0
}

func registerClipFormat(name string) uintptr {
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	id, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(ptr)))
	return id
}

func copyGlobalMemLocked(handle uintptr) []byte {
	if handle == 0 {
		return nil
	}
	size, _, _ := procGlobalSize.Call(handle)
	if size == 0 || size > 64*1024*1024 {
		return nil
	}
	ptr, _, _ := procGlobalLock.Call(handle)
	if ptr == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(handle)

	out := make([]byte, int(size))
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&out[0])), ptr, size)
	return out
}

func readWin32UnicodeTextLocked() string {
	if !isClipFormatAvailable(cfUnicodeText) {
		return ""
	}
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return ""
	}
	size, _, _ := procGlobalSize.Call(h)
	if size < 2 || size > 32*1024*1024 {
		return ""
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)

	u16Len := int(size / 2)
	u16Slice := make([]uint16, u16Len)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&u16Slice[0])), ptr, uintptr(u16Len*2))
	end := 0
	for end < len(u16Slice) && u16Slice[end] != 0 {
		end++
	}
	if end == 0 {
		return ""
	}
	return string(utf16.Decode(u16Slice[:end]))
}

func readWin32HDropLocked() []string {
	if !isClipFormatAvailable(cfHDrop) {
		return nil
	}
	hDrop, _, _ := procGetClipboardData.Call(cfHDrop)
	if hDrop == 0 {
		return nil
	}
	const queryCount = 0xFFFFFFFF
	cnt, _, _ := procDragQueryFileW.Call(hDrop, queryCount, 0, 0)
	if cnt == 0 || cnt > 256 {
		return nil
	}
	var out []string
	for i := uintptr(0); i < cnt; i++ {
		nChars, _, _ := procDragQueryFileW.Call(hDrop, i, 0, 0)
		if nChars == 0 || nChars > 32768 {
			continue
		}
		buf := make([]uint16, nChars+1)
		written, _, _ := procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), nChars+1)
		if written > 0 {
			if p := syscall.UTF16ToString(buf[:written]); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func readWin32ImagePNGDataLocked() (pngBytes []byte, needFallback bool) {
	// Fast path 1: direct `"PNG"` or `"image/png"` clipboard stream (Snipping Tool, browsers, etc.).
	for _, name := range []string{"PNG", "image/png"} {
		if fmtID := registerClipFormat(name); fmtID != 0 && isClipFormatAvailable(fmtID) {
			h, _, _ := procGetClipboardData.Call(fmtID)
			if raw := copyGlobalMemLocked(h); bytes.HasPrefix(raw, pngMagicHeader) {
				return raw, false
			}
		}
	}

	// Fast path 2: standard `CF_DIB` (synthesized by Windows for any `CF_BITMAP` / `CF_DIBV5`).
	if !isClipFormatAvailable(cfDIB) {
		return nil, false
	}
	hDIB, _, _ := procGetClipboardData.Call(cfDIB)
	dib := copyGlobalMemLocked(hDIB)
	if len(dib) < 40 {
		return nil, false
	}
	encoded, err := encodeDIBToPNG(dib)
	if err != nil {
		// Unusual compressed/indexed DIB format: fall back to GDI+ via PowerShell.
		return nil, true
	}
	return encoded, false
}

func encodeDIBToPNG(dib []byte) ([]byte, error) {
	if len(dib) < 40 {
		return nil, errors.New("dib header too short")
	}
	biSize := binary.LittleEndian.Uint32(dib[0:4])
	width := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	rawHeight := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bitCount := int(binary.LittleEndian.Uint16(dib[14:16]))
	compression := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := binary.LittleEndian.Uint32(dib[32:36])

	topDown := rawHeight < 0
	height := rawHeight
	if height < 0 {
		height = -height
	}
	if biSize < 40 || width <= 0 || height <= 0 || width > 16384 || height > 16384 {
		return nil, errors.New("invalid dib dimensions")
	}
	if (bitCount != 24 && bitCount != 32) || (compression != biRGB && compression != biBitfields) {
		return nil, errors.New("unsupported dib pixel format")
	}

	rMask := uint32(0x00FF0000)
	gMask := uint32(0x0000FF00)
	bMask := uint32(0x000000FF)
	aMask := uint32(0xFF000000)

	pixelOffset := int(biSize)
	if compression == biBitfields {
		if len(dib) < 52 {
			return nil, errors.New("dib bitfields truncated")
		}
		rMask = binary.LittleEndian.Uint32(dib[40:44])
		gMask = binary.LittleEndian.Uint32(dib[44:48])
		bMask = binary.LittleEndian.Uint32(dib[48:52])
		if biSize >= 56 && len(dib) >= 56 {
			aMask = binary.LittleEndian.Uint32(dib[52:56])
		} else {
			aMask = ^(rMask | gMask | bMask)
		}
		if biSize == 40 {
			pixelOffset += 12
		}
	}
	if clrUsed > 0 {
		pixelOffset += int(clrUsed) * 4
	}

	stride := ((width*bitCount + 31) / 32) * 4
	needed := pixelOffset + stride*height
	if needed > len(dib) || pixelOffset < 0 {
		return nil, errors.New("dib pixel buffer truncated")
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	pixels := dib[pixelOffset:needed]

	if bitCount == 24 {
		for y := 0; y < height; y++ {
			srcY := height - 1 - y
			if topDown {
				srcY = y
			}
			row := pixels[srcY*stride:]
			dstRow := img.Pix[y*img.Stride:]
			for x := 0; x < width; x++ {
				b := row[x*3]
				g := row[x*3+1]
				r := row[x*3+2]
				di := x * 4
				dstRow[di] = r
				dstRow[di+1] = g
				dstRow[di+2] = b
				dstRow[di+3] = 0xFF
			}
		}
	} else {
		anyAlpha := false
		for y := 0; y < height; y++ {
			srcY := height - 1 - y
			if topDown {
				srcY = y
			}
			row := pixels[srcY*stride:]
			for x := 0; x < width; x++ {
				px := binary.LittleEndian.Uint32(row[x*4 : x*4+4])
				r := extractChannel(px, rMask)
				g := extractChannel(px, gMask)
				b := extractChannel(px, bMask)
				a := extractChannel(px, aMask)
				if a != 0 {
					anyAlpha = true
				}
				img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
			}
		}
		// Many Win32 GDI producers leave the 4th byte of 32-bpp BI_RGB bitmaps as 0x00.
		if !anyAlpha {
			for i := 3; i < len(img.Pix); i += 4 {
				img.Pix[i] = 0xFF
			}
		}
	}

	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func extractChannel(px, mask uint32) uint8 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	val := (px & mask) >> shift
	maxVal := mask >> shift
	if maxVal == 0xFF {
		return uint8(val)
	}
	if maxVal == 0 {
		return 0
	}
	return uint8((uint64(val)*255 + uint64(maxVal)/2) / uint64(maxVal))
}

func fallbackPowerShellClipboardPNG(ctx context.Context) ([]byte, error) {
	tmpPath := filepath.Join(os.TempDir(), "tern-agy-fallback-clip.png")
	defer os.Remove(tmpPath)
	psScript := `Add-Type -AssemblyName System.Windows.Forms, System.Drawing; $img = [System.Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 2 }; $img.Save($args[0], [System.Drawing.Imaging.ImageFormat]::Png)`
	cmd := pathutil.BackgroundCommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Sta", "-Command", psScript, tmpPath)
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return os.ReadFile(tmpPath)
}
