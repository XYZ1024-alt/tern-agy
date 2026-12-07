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
	cfDIBV5       = 17

	gmemMoveable = 0x0002

	biRGB       = 0
	biBitfields = 3

	maxClipboardBytes = 64 << 20
	maxClipboardText  = 32 << 20
	maxDIBDimension   = 16384
	maxDIBPixels      = 32 * 1024 * 1024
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

	if !openClipboardWithRetry() {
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
	runtime.KeepAlive(u16)
	procGlobalUnlock.Call(hMem)

	if r, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem); r == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("failed to set clipboard text")
	}
	// Ownership of hMem transfers to the OS clipboard upon SetClipboardData success.
	return nil
}

func openClipboardWithRetry() bool {
	for attempt := 0; attempt < 8; attempt++ {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func readWin32Clipboard(preferImage bool) (payload ClipboardPayload, needFallbackImage bool, err error) {
	var rawPNG []byte
	var rawDIBV5 []byte
	var rawDIB []byte

	// Win32 ties `OpenClipboard(0)` ownership to the calling OS thread; pinning
	// the goroutine guarantees `CloseClipboard()` runs on the exact same M and
	// never leaves the global OS clipboard locked.
	err = func() error {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		if !openClipboardWithRetry() {
			return errors.New("clipboard is busy")
		}
		defer procCloseClipboard.Call()

		files := readWin32HDropLocked()
		if preferImage {
			var imgFiles []string
			for _, f := range files {
				if isClipImageFilePath(f) {
					imgFiles = append(imgFiles, f)
				}
			}
			if len(imgFiles) > 0 {
				payload = ClipboardPayload{Files: imgFiles}
				return nil
			}
			rawPNG, rawDIBV5, rawDIB = copyWin32RawImageBytesLocked()
			return nil
		}

		// For standard `Ctrl+V` (`preferImage == false`), prefer `CF_UNICODETEXT`
		// first so rich-text copies paste text cleanly, then Explorer file drops
		// (`CF_HDROP`, both workspace code files and image files), then screenshots.
		if text := readWin32UnicodeTextLocked(); text != "" {
			payload = ClipboardPayload{Text: text}
			return nil
		}
		if len(files) > 0 {
			payload = ClipboardPayload{Files: files}
			return nil
		}
		rawPNG, rawDIBV5, rawDIB = copyWin32RawImageBytesLocked()
		return nil
	}()
	if err != nil {
		return ClipboardPayload{}, false, err
	}

	// Decode PNG / DIBv5 / DIB outside the clipboard lock so the OS clipboard is held <0.1ms.
	if len(rawPNG) > 0 {
		payload.ImagePNG = rawPNG
		return payload, false, nil
	}
	if len(rawDIBV5) >= 40 {
		if encoded, encErr := encodeDIBToPNG(rawDIBV5); encErr == nil {
			payload.ImagePNG = encoded
			return payload, false, nil
		}
	}
	if len(rawDIB) >= 40 {
		encoded, encErr := encodeDIBToPNG(rawDIB)
		if encErr != nil {
			return payload, true, nil
		}
		payload.ImagePNG = encoded
		return payload, false, nil
	}
	if len(rawDIBV5) >= 40 {
		return payload, true, nil
	}
	return payload, false, nil
}

func isClipImageFilePath(p string) bool {
	switch strings.ToLower(strings.TrimSpace(filepath.Ext(p))) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	default:
		return false
	}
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
	runtime.KeepAlive(ptr)
	return id
}

func copyGlobalMemLocked(handle uintptr) []byte {
	if handle == 0 {
		return nil
	}
	size, _, _ := procGlobalSize.Call(handle)
	if size == 0 || size > maxClipboardBytes {
		return nil
	}
	ptr, _, _ := procGlobalLock.Call(handle)
	if ptr == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(handle)

	n := int(size)
	out := make([]byte, n)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&out[0])), ptr, uintptr(n))
	runtime.KeepAlive(out)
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
	if size < 2 || size > maxClipboardText {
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
	runtime.KeepAlive(u16Slice)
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
	rawCnt, _, _ := procDragQueryFileW.Call(hDrop, queryCount, 0, 0)
	cnt := uint32(rawCnt)
	if cnt == 0 || cnt == queryCount || cnt > 256 {
		return nil
	}
	var out []string
	for i := uint32(0); i < cnt; i++ {
		rawChars, _, _ := procDragQueryFileW.Call(hDrop, uintptr(i), 0, 0)
		nChars := uint32(rawChars)
		if nChars == 0 || nChars > 32768 {
			continue
		}
		buf := make([]uint16, int(nChars)+1)
		rawWritten, _, _ := procDragQueryFileW.Call(
			hDrop,
			uintptr(i),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
		)
		runtime.KeepAlive(buf)
		written := uint32(rawWritten)
		if written > 0 && int(written) <= len(buf) {
			if p := syscall.UTF16ToString(buf[:written]); p != "" {
				out = append(out, filepath.Clean(p))
			}
		}
	}
	return out
}

func copyWin32RawImageBytesLocked() (pngBytes []byte, dibV5Bytes []byte, dibBytes []byte) {
	for _, name := range []string{"PNG", "image/png"} {
		if fmtID := registerClipFormat(name); fmtID != 0 && isClipFormatAvailable(fmtID) {
			h, _, _ := procGetClipboardData.Call(fmtID)
			if raw := copyGlobalMemLocked(h); bytes.HasPrefix(raw, pngMagicHeader) {
				return raw, nil, nil
			}
		}
	}
	if isClipFormatAvailable(cfDIBV5) {
		hV5, _, _ := procGetClipboardData.Call(cfDIBV5)
		if v5 := copyGlobalMemLocked(hV5); len(v5) >= 40 {
			dibV5Bytes = v5
		}
	}
	if isClipFormatAvailable(cfDIB) {
		hDIB, _, _ := procGetClipboardData.Call(cfDIB)
		if dib := copyGlobalMemLocked(hDIB); len(dib) >= 40 {
			dibBytes = dib
		}
	}
	return nil, dibV5Bytes, dibBytes
}

func encodeDIBToPNG(dib []byte) ([]byte, error) {
	if len(dib) < 40 {
		return nil, errors.New("dib header too short")
	}
	biSize := binary.LittleEndian.Uint32(dib[0:4])
	if biSize < 40 || uint64(biSize) > uint64(len(dib)) {
		return nil, errors.New("invalid dib header size")
	}

	rawWidth := int32(binary.LittleEndian.Uint32(dib[4:8]))
	rawHeight := int32(binary.LittleEndian.Uint32(dib[8:12]))
	bitCount := int(binary.LittleEndian.Uint16(dib[14:16]))
	compression := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := binary.LittleEndian.Uint32(dib[32:36])

	if rawWidth <= 0 || rawHeight == 0 || rawHeight == -2147483648 {
		return nil, errors.New("invalid dib dimensions")
	}
	width := int(rawWidth)
	topDown := rawHeight < 0
	height := int(rawHeight)
	if height < 0 {
		height = -height
	}
	if width > maxDIBDimension || height > maxDIBDimension || uint64(width)*uint64(height) > maxDIBPixels {
		return nil, errors.New("dib dimensions exceed limits")
	}
	if (bitCount != 16 && bitCount != 24 && bitCount != 32) || (compression != biRGB && compression != biBitfields) {
		return nil, errors.New("unsupported dib pixel format")
	}

	rMask := uint32(0x00FF0000)
	gMask := uint32(0x0000FF00)
	bMask := uint32(0x000000FF)
	aMask := uint32(0xFF000000)
	hasExplicitAlphaMask := false
	if bitCount == 16 && compression == biRGB {
		rMask = 0x7C00
		gMask = 0x03E0
		bMask = 0x001F
		aMask = 0
	}

	pixelOffset := uint64(biSize)
	if compression == biBitfields {
		if biSize == 40 {
			if len(dib) < 52 {
				return nil, errors.New("dib bitfields truncated")
			}
			rMask = binary.LittleEndian.Uint32(dib[40:44])
			gMask = binary.LittleEndian.Uint32(dib[44:48])
			bMask = binary.LittleEndian.Uint32(dib[48:52])
			aMask = 0
			pixelOffset += 12
		} else if biSize >= 56 {
			// BITMAPV4HEADER (108) / BITMAPV5HEADER (124) embed RGBA masks at 40..56.
			rMask = binary.LittleEndian.Uint32(dib[40:44])
			gMask = binary.LittleEndian.Uint32(dib[44:48])
			bMask = binary.LittleEndian.Uint32(dib[48:52])
			aMask = binary.LittleEndian.Uint32(dib[52:56])
			hasExplicitAlphaMask = true
		} else if len(dib) >= 52 {
			rMask = binary.LittleEndian.Uint32(dib[40:44])
			gMask = binary.LittleEndian.Uint32(dib[44:48])
			bMask = binary.LittleEndian.Uint32(dib[48:52])
			aMask = 0
		} else {
			return nil, errors.New("dib bitfields truncated")
		}
	} else if biSize >= 56 {
		// BITMAPV4/V5 BI_RGB bitmaps may still declare an alpha mask at offset 52.
		v5Alpha := binary.LittleEndian.Uint32(dib[52:56])
		if v5Alpha != 0 {
			aMask = v5Alpha
			hasExplicitAlphaMask = true
		}
	}

	if clrUsed > 0 {
		paletteBytes := uint64(clrUsed) * 4
		if clrUsed > 65536 || pixelOffset+paletteBytes > uint64(len(dib)) {
			return nil, errors.New("dib color table out of bounds")
		}
		pixelOffset += paletteBytes
	}

	stride := uint64(((width*bitCount + 31) / 32) * 4)
	imageBytes := stride * uint64(height)

	// Windows GDI's synthesized CF_DIBV5 + BI_BITFIELDS blocks sometimes append
	// a duplicate 12-byte RGB mask triplet immediately after the 124-byte V5 header.
	if biSize >= 108 && compression == biBitfields && pixelOffset+12+imageBytes <= uint64(len(dib)) {
		rem := uint64(len(dib)) - (pixelOffset + imageBytes)
		dupMasks := binary.LittleEndian.Uint32(dib[pixelOffset:pixelOffset+4]) == rMask &&
			binary.LittleEndian.Uint32(dib[pixelOffset+4:pixelOffset+8]) == gMask &&
			binary.LittleEndian.Uint32(dib[pixelOffset+8:pixelOffset+12]) == bMask
		if rem == 12 || dupMasks {
			pixelOffset += 12
		}
	}

	needed := pixelOffset + imageBytes
	if needed > uint64(len(dib)) {
		return nil, errors.New("dib pixel buffer truncated")
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	pixels := dib[int(pixelOffset):int(needed)]
	strideInt := int(stride)

	switch bitCount {
	case 24:
		for y := 0; y < height; y++ {
			srcY := height - 1 - y
			if topDown {
				srcY = y
			}
			row := pixels[srcY*strideInt:]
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
	case 16:
		for y := 0; y < height; y++ {
			srcY := height - 1 - y
			if topDown {
				srcY = y
			}
			row := pixels[srcY*strideInt:]
			for x := 0; x < width; x++ {
				px := uint32(binary.LittleEndian.Uint16(row[x*2 : x*2+2]))
				r := extractChannel(px, rMask)
				g := extractChannel(px, gMask)
				b := extractChannel(px, bMask)
				a := uint8(0xFF)
				if aMask != 0 {
					a = extractChannel(px, aMask)
				}
				img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
			}
		}
	case 32:
		anyAlpha := false
		for y := 0; y < height; y++ {
			srcY := height - 1 - y
			if topDown {
				srcY = y
			}
			row := pixels[srcY*strideInt:]
			for x := 0; x < width; x++ {
				px := binary.LittleEndian.Uint32(row[x*4 : x*4+4])
				r := extractChannel(px, rMask)
				g := extractChannel(px, gMask)
				b := extractChannel(px, bMask)
				a := uint8(0xFF)
				if aMask != 0 {
					a = extractChannel(px, aMask)
					if a != 0 {
						anyAlpha = true
					}
				} else {
					anyAlpha = true
				}
				img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
			}
		}
		// Classic Win32 GDI 32-bpp BI_RGB producers often leave the 4th byte as 0x00.
		if !anyAlpha && !hasExplicitAlphaMask {
			for i := 3; i < len(img.Pix); i += 4 {
				img.Pix[i] = 0xFF
			}
		} else if !anyAlpha && hasExplicitAlphaMask {
			// Even with BITMAPV5HEADER, GDI screen captures sometimes declare
			// 0xFF000000 while writing 0x00 into every pixel's alpha byte.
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
	tmpFile, err := os.CreateTemp("", "tern-agy-clip-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	psScript := `Add-Type -AssemblyName System.Windows.Forms, System.Drawing; $img = [System.Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 2 }; $img.Save($args[0], [System.Drawing.Imaging.ImageFormat]::Png)`
	cmd := pathutil.BackgroundCommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Sta", "-Command", psScript, tmpPath)
	cmd.WaitDelay = 500 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_ = pathutil.BindKillOnClose(cmd.Process)
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return os.ReadFile(tmpPath)
}
