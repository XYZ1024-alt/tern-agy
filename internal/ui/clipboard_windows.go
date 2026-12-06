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
	"runtime"
	"strings"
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

	gmemMoveable = 0x0002

	biRGB       = 0
	biBitfields = 3
)

var (
	user32DLL                      = syscall.NewLazyDLL("user32.dll")
	shell32DLL                     = syscall.NewLazyDLL("shell32.dll")
	procOpenClipboard              = user32DLL.NewProc("OpenClipboard")
	procCloseClipboard             = user32DLL.NewProc("CloseClipboard")
	procEmptyClipboard             = user32DLL.NewProc("EmptyClipboard")
	procSetClipboardData           = user32DLL.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = user32DLL.NewProc("IsClipboardFormatAvailable")
	procGetClipboardData           = user32DLL.NewProc("GetClipboardData")
	procRegisterClipboardFormatW   = user32DLL.NewProc("RegisterClipboardFormatW")
	procDragQueryFileW             = shell32DLL.NewProc("DragQueryFileW")
	kernel32ClipDLL                = syscall.NewLazyDLL("kernel32.dll")
	procGlobalAlloc                = kernel32ClipDLL.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32ClipDLL.NewProc("GlobalFree")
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

// writeSystemClipboard writes UTF-16 text directly into the Win32 clipboard on
// a pinned OS thread without spawning `clip.exe` (preventing GBK encoding
// mojibake and console handle interference).
func writeSystemClipboard(text string) error {
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	u16 := append(utf16.Encode([]rune(normalized)), 0)
	byteLen := uintptr(len(u16) * 2)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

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
		return errors.New("clipboard is busy")
	}
	defer procCloseClipboard.Call()

	if r, _, _ := procEmptyClipboard.Call(); r == 0 {
		return errors.New("failed to clear clipboard")
	}

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return errors.New("failed to allocate clipboard memory")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("failed to lock clipboard memory")
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), byteLen)
	procGlobalUnlock.Call(hMem)

	if r, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem); r == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("failed to set clipboard text")
	}
	return nil
}

func readWin32Clipboard(preferImage bool) (payload ClipboardPayload, needFallbackImage bool, err error) {
	var rawPNG []byte
	var rawDIB []byte

	// Win32 ties `OpenClipboard(0)` ownership to the calling OS thread; if the
	// goroutine migrates to another M before `CloseClipboard()`, `CloseClipboard`
	// silently fails with ERROR_CLIPBOARD_NOT_OPEN and leaves the global OS
	// clipboard permanently locked for all applications until `tagy` exits!
	err = func() error {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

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
			return errors.New("clipboard is busy")
		}
		defer procCloseClipboard.Call()

		files := readWin32HDropLocked()
		if preferImage {
			var imgFiles []string
			for _, f := range files {
				if isSupportedImagePath(f) {
					imgFiles = append(imgFiles, f)
				}
			}
			if len(imgFiles) > 0 {
				payload = ClipboardPayload{Files: imgFiles}
				return nil
			}
			rawPNG, rawDIB = copyWin32RawImageBytesLocked()
			return nil
		}

		// For standard `Ctrl+V` (`preferImage == false`), prefer `CF_UNICODETEXT`
		// first so rich-text copies that also attach `CF_HDROP` paste text cleanly.
		if text := readWin32UnicodeTextLocked(); text != "" {
			payload = ClipboardPayload{Text: text}
			return nil
		}
		if len(files) > 0 {
			payload = ClipboardPayload{Files: files}
			return nil
		}
		rawPNG, rawDIB = copyWin32RawImageBytesLocked()
		return nil
	}()
	if err != nil {
		return ClipboardPayload{}, false, err
	}

	// Decode PNG / DIB outside the clipboard lock so the OS clipboard is held for <0.1ms.
	if len(rawPNG) > 0 {
		payload.ImagePNG = rawPNG
		return payload, false, nil
	}
	if len(rawDIB) >= 40 {
		encoded, encErr := encodeDIBToPNG(rawDIB)
		if encErr != nil {
			return payload, true, nil
		}
		payload.ImagePNG = encoded
	}
	return payload, false, nil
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

func copyWin32RawImageBytesLocked() (pngBytes []byte, dibBytes []byte) {
	for _, name := range []string{"PNG", "image/png"} {
		if fmtID := registerClipFormat(name); fmtID != 0 && isClipFormatAvailable(fmtID) {
			h, _, _ := procGetClipboardData.Call(fmtID)
			if raw := copyGlobalMemLocked(h); bytes.HasPrefix(raw, pngMagicHeader) {
				return raw, nil
			}
		}
	}
	if !isClipFormatAvailable(cfDIB) {
		return nil, nil
	}
	hDIB, _, _ := procGetClipboardData.Call(cfDIB)
	dib := copyGlobalMemLocked(hDIB)
	if len(dib) < 40 {
		return nil, nil
	}
	return nil, dib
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
