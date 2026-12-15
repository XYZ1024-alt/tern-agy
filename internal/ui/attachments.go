package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

const (
	defaultClipMaxAge      = 24 * time.Hour
	defaultClipMaxFiles    = 200
	clipCleanupMinInterval = time.Hour
	minCompressedImageDim  = 64
)

var (
	clipFileSeq         atomic.Uint64
	lastClipCleanupNano atomic.Int64
)

// ClipboardPayload represents the structured contents extracted from the OS clipboard.
type ClipboardPayload struct {
	ImagePNG []byte
	Files    []string
	Text     string
}

// ImageAttachment holds metadata and the Tern blob handle for an attached image
// displayed in the composer tray (`omp.composer.chips`) or user turn (`omp.user.images`).
type ImageAttachment struct {
	ID       string
	Path     string
	Name     string
	MimeType string
	Width    int
	Height   int
	Size     int64
	BlobID   string
}

func isSupportedImagePath(p string) bool {
	return imageMimeTypeForExt(filepath.Ext(p)) != ""
}

func imageMimeTypeForExt(ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

func extForImageMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	default:
		return ".png"
	}
}

func newImageAttachment(id, filePath, displayName, mime string, data []byte) ImageAttachment {
	if mime == "" {
		mime = imageMimeTypeForExt(filepath.Ext(filePath))
		if mime == "" {
			mime = "image/png"
		}
	}
	if displayName == "" {
		displayName = filepath.Base(filePath)
	}
	w, h := sniffImageDimensions(data)
	return ImageAttachment{
		ID:       id,
		Path:     filePath,
		Name:     displayName,
		MimeType: mime,
		Width:    w,
		Height:   h,
		Size:     int64(len(data)),
	}
}

func sniffImageDimensions(data []byte) (int, int) {
	if len(data) == 0 {
		return 0, 0
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
		return cfg.Width, cfg.Height
	}
	return 0, 0
}

func sniffImageFileDimensions(path string) (int, int) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	if cfg, _, err := image.DecodeConfig(f); err == nil && cfg.Width > 0 && cfg.Height > 0 {
		return cfg.Width, cfg.Height
	}
	return 0, 0
}

func normalizeImageDedupePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

// ensureImageBlobAsync uploads raw image bytes to Tern's content-addressed blob
// store (`Session.Blob`) and updates any matching pending/queued/turn attachments.
func (a *App) ensureImageBlobAsync(filePath, mime string, data []byte) {
	if filePath == "" {
		return
	}
	a.mu.Lock()
	if a.blobCache != nil {
		if cached := a.blobCache[filePath]; cached != "" {
			a.applyBlobIDLocked(filePath, cached)
			a.mu.Unlock()
			return
		}
	}
	sess := a.session
	a.mu.Unlock()

	if sess == nil {
		return
	}

	go func() {
		raw := data
		if len(raw) == 0 {
			var err error
			raw, err = os.ReadFile(filePath)
			if err != nil || len(raw) == 0 {
				return
			}
		}
		m := mime
		if m == "" {
			m = firstNonEmptyStr(imageMimeTypeForExt(filepath.Ext(filePath)), "image/png")
		}
		blobID, err := sess.Blob(raw, m)
		if err != nil || blobID == "" {
			return
		}
		a.mu.Lock()
		if a.blobCache == nil {
			a.blobCache = make(map[string]string)
		}
		a.blobCache[filePath] = blobID
		a.applyBlobIDLocked(filePath, blobID)
		a.mu.Unlock()
		a.requestRedraw()
	}()
}

func (a *App) applyBlobIDLocked(filePath, blobID string) {
	for i := range a.pendingImages {
		if a.pendingImages[i].Path == filePath {
			a.pendingImages[i].BlobID = blobID
		}
	}
	if a.urgentPrompt != nil {
		for ii := range a.urgentPrompt.Images {
			if a.urgentPrompt.Images[ii].Path == filePath {
				a.urgentPrompt.Images[ii].BlobID = blobID
			}
		}
	}
	for qi := range a.queue {
		for ii := range a.queue[qi].Images {
			if a.queue[qi].Images[ii].Path == filePath {
				a.queue[qi].Images[ii].BlobID = blobID
			}
		}
	}
	viewDirty := false
	for _, t := range a.turns {
		if t.User != nil {
			for ii := range t.User.Images {
				if t.User.Images[ii].Path == filePath {
					t.User.Images[ii].BlobID = blobID
					viewDirty = true
				}
			}
		}
		for _, it := range t.Items {
			for ii := range it.Images {
				if it.Images[ii].Path == filePath {
					it.Images[ii].BlobID = blobID
					viewDirty = true
				}
			}
			if it.Tool != nil {
				for ii := range it.Tool.Images {
					if it.Tool.Images[ii].Path == filePath {
						it.Tool.Images[ii].BlobID = blobID
						viewDirty = true
					}
				}
			}
		}
	}
	if viewDirty {
		a.bumpViewCacheLocked()
	}
}

// syncAllImageBlobs uploads any attachments added before the TSP session connected.
func (a *App) syncAllImageBlobs() {
	a.mu.Lock()
	var pending []ImageAttachment
	collectMissing := func(imgs []ImageAttachment) {
		for _, img := range imgs {
			if img.BlobID == "" && img.Path != "" {
				pending = append(pending, img)
			}
		}
	}
	collectMissing(a.pendingImages)
	if a.urgentPrompt != nil {
		collectMissing(a.urgentPrompt.Images)
	}
	for _, q := range a.queue {
		collectMissing(q.Images)
	}
	for _, t := range a.turns {
		if t.User != nil {
			collectMissing(t.User.Images)
		}
		for _, it := range t.Items {
			collectMissing(it.Images)
			if it.Tool != nil {
				collectMissing(it.Tool.Images)
			}
		}
	}
	a.mu.Unlock()

	for _, img := range pending {
		a.ensureImageBlobAsync(img.Path, img.MimeType, nil)
	}
}

func (a *App) clipboardReader() func(ctx context.Context, preferImage bool) (ClipboardPayload, error) {
	if a.readClipboard != nil {
		return a.readClipboard
	}
	return readSystemClipboard
}

// ReadClipboardText reads plain Unicode text from the clipboard for single-line
// inputs (Picker filter and Elicitation prompts) when `Ctrl+V` is pressed.
func (a *App) ReadClipboardText() string {
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer cancel()
	payload, err := a.clipboardReader()(ctx, false)
	if err != nil {
		return ""
	}
	if payload.Text != "" {
		return payload.Text
	}
	if len(payload.Files) > 0 {
		return strings.Join(payload.Files, " ")
	}
	return ""
}

// HandleClipboardPaste handles `Ctrl+V` (`preferImage == false`) and `Alt+V`
// (`preferImage == true`), attaching screenshots or copied image files as
// visual thumbnails while preserving instant text and `@file` pasting.
func (a *App) HandleClipboardPaste(preferImage bool) {
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()

	payload, err := a.clipboardReader()(ctx, preferImage)
	if err != nil {
		a.pushToast("error", "Cannot read clipboard: "+err.Error())
		return
	}

	// 1. Plain text (`Ctrl+V` when clipboard holds text).
	if !preferImage && payload.Text != "" {
		a.mu.Lock()
		if time.Since(a.lastNativeEdit) < 60*time.Millisecond {
			a.mu.Unlock()
			return
		}
		a.showShortcuts = false
		a.composer.Insert(payload.Text)
		a.refreshCompletionLocked(false)
		a.mu.Unlock()
		a.requestRedraw()
		return
	}

	// 2. Copied files from Explorer / Finder / desktop chat apps (`CF_HDROP`).
	if len(payload.Files) > 0 {
		a.applyPastedFiles(payload.Files, preferImage)
		return
	}

	// 3. Bitmap / screenshot PNG bytes.
	if len(payload.ImagePNG) > 0 {
		imgData, mime, w, h, compressed, compErr := compressImageToLimit(payload.ImagePNG, "image/png", maxImageAttachBytes)
		if compErr != nil {
			a.pushToast("warning", "Clipboard image exceeds 5 MB limit and could not be compressed")
			return
		}
		ext := extForImageMime(mime)
		outPath, _, saveErr := stageClipboardFile("clipboard", ext, imgData)
		if saveErr != nil {
			a.pushToast("error", "Cannot save clipboard image: "+saveErr.Error())
			return
		}
		a.attachImageBytes(outPath, "", mime, imgData)
		if compressed {
			a.pushToast("info", fmt.Sprintf("Compressed clipboard image to %d×%d (%s)", w, h, formatByteSize(len(imgData))))
		}
		return
	}

	if preferImage {
		a.pushToast("info", "No image found in clipboard (copy an image or screenshot, then press Ctrl+V)")
	} else {
		a.pushToast("info", "Clipboard is empty")
	}
}

func (a *App) attachImageBytes(stagedPath, displayName, mime string, data []byte) {
	a.mu.Lock()
	a.seqCounter++
	id := fmt.Sprintf("att_%d", a.seqCounter)
	idx := len(a.pendingImages) + 1
	if displayName == "" {
		displayName = fmt.Sprintf("Image #%d", idx)
	}
	att := newImageAttachment(id, stagedPath, displayName, mime, data)
	if a.blobCache != nil {
		att.BlobID = a.blobCache[stagedPath]
	}
	a.pendingImages = append(a.pendingImages, att)
	a.showShortcuts = false
	a.mu.Unlock()

	a.requestRedraw()
	a.ensureImageBlobAsync(stagedPath, att.MimeType, data)
}

func (a *App) applyPastedFiles(paths []string, imagesOnly bool) {
	var textTokens []string
	var attached int
	var oversized int
	var compressedNotes []string

	a.mu.Lock()
	cwd := a.cwd
	a.mu.Unlock()

	for _, rawPath := range paths {
		clean := strings.TrimSpace(rawPath)
		if clean == "" {
			continue
		}
		if isSupportedImagePath(clean) {
			data, err := os.ReadFile(clean)
			if err != nil || len(data) == 0 {
				continue
			}
			origExt := strings.ToLower(filepath.Ext(clean))
			origMime := imageMimeTypeForExt(origExt)
			imgData, mime, w, h, compressed, compErr := compressImageToLimit(data, origMime, maxImageAttachBytes)
			if compErr != nil {
				oversized++
				continue
			}
			ext := origExt
			if compressed {
				ext = extForImageMime(mime)
			}
			stem := strings.TrimSuffix(filepath.Base(clean), filepath.Ext(clean))
			stagedPath, _, err := stageClipboardFile(stem, ext, imgData)
			if err != nil {
				continue
			}
			a.attachImageBytes(stagedPath, filepath.Base(clean), mime, imgData)
			attached++
			if compressed {
				compressedNotes = append(compressedNotes, fmt.Sprintf("%s → %d×%d (%s)", filepath.Base(clean), w, h, formatByteSize(len(imgData))))
			}
			continue
		}
		if !imagesOnly {
			textTokens = append(textTokens, formatPastedFileToken(cwd, clean))
		}
	}

	if len(textTokens) > 0 {
		joined := strings.Join(textTokens, " ")
		a.mu.Lock()
		a.showShortcuts = false
		if !a.composer.Empty() && a.composer.cursor > 0 && a.composer.text[a.composer.cursor-1] != ' ' && a.composer.text[a.composer.cursor-1] != '\n' {
			joined = " " + joined
		}
		a.composer.Insert(joined + " ")
		a.refreshCompletionLocked(false)
		a.mu.Unlock()
		a.requestRedraw()
	}

	if len(compressedNotes) == 1 {
		a.pushToast("info", "Compressed "+compressedNotes[0])
	} else if len(compressedNotes) > 1 {
		a.pushToast("info", fmt.Sprintf("Compressed %d images to fit 5 MB limit", len(compressedNotes)))
	}

	if oversized > 0 {
		a.pushToast("warning", "Copied image exceeds 5 MB limit and could not be compressed")
	} else if imagesOnly && attached == 0 {
		a.pushToast("info", "No supported image file found in clipboard")
	}
}

func formatPastedFileToken(cwd, targetPath string) string {
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, targetPath); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			slashRel := filepath.ToSlash(rel)
			return formatAtMentionToken(slashRel)
		}
	}
	if strings.ContainsAny(targetPath, " \t") {
		return `"` + targetPath + `"`
	}
	return targetPath
}

func clipTempDir() string {
	return filepath.Join(os.TempDir(), "tern-agy-clips")
}

// CleanupExpiredClipFiles removes staged clipboard images under
// `os.TempDir()/tern-agy-clips` that are older than maxAge or exceed the
// maxFiles newest entries.
func CleanupExpiredClipFiles(maxAge time.Duration, maxFiles int) int {
	return cleanupExpiredClipFilesInDir(clipTempDir(), time.Now(), maxAge, maxFiles)
}

func cleanupExpiredClipFilesInDir(dir string, now time.Time, maxAge time.Duration, maxFiles int) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	type clipFileInfo struct {
		name    string
		path    string
		modTime time.Time
	}
	var kept []clipFileInfo
	removed := 0
	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := ent.Info()
		if err != nil || info.IsDir() {
			continue
		}
		fullPath := filepath.Join(dir, ent.Name())
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			if os.Remove(fullPath) == nil {
				removed++
			}
			continue
		}
		kept = append(kept, clipFileInfo{
			name:    ent.Name(),
			path:    fullPath,
			modTime: info.ModTime(),
		})
	}
	if maxFiles >= 0 && len(kept) > maxFiles {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.After(kept[j].modTime)
			}
			return kept[i].name > kept[j].name
		})
		for _, victim := range kept[maxFiles:] {
			if os.Remove(victim.path) == nil {
				removed++
			}
		}
	}
	return removed
}

func maybeTriggerClipCleanupAsync() {
	nowNano := time.Now().UnixNano()
	prev := lastClipCleanupNano.Load()
	if prev != 0 && nowNano-prev < clipCleanupMinInterval.Nanoseconds() {
		return
	}
	if lastClipCleanupNano.CompareAndSwap(prev, nowNano) {
		go CleanupExpiredClipFiles(defaultClipMaxAge, defaultClipMaxFiles)
	}
}

func stageClipboardFile(stem, ext string, data []byte) (outPath, fileName string, err error) {
	tmpDir := clipTempDir()
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", "", err
	}
	safeStem := sanitizeClipStem(stem)
	if safeStem == "" {
		safeStem = "clipboard"
	}
	if ext == "" {
		ext = ".png"
	}
	seq := clipFileSeq.Add(1)
	fileName = fmt.Sprintf("%s-%s-%d%s", safeStem, time.Now().Format("150405.000"), seq, ext)
	outPath = filepath.Join(tmpDir, fileName)
	if err := os.WriteFile(outPath, data, 0o600); err != nil {
		return "", "", err
	}
	maybeTriggerClipCleanupAsync()
	return outPath, fileName, nil
}

// compressImageToLimit ensures an image fits within maxBytes by progressively
// stepping down JPEG quality and proportionally downscaling when needed.
func compressImageToLimit(data []byte, origMime string, maxBytes int) (out []byte, mime string, width, height int, compressed bool, err error) {
	if len(data) == 0 {
		return nil, "", 0, 0, false, errors.New("empty image payload")
	}
	if origMime == "" {
		origMime = "image/png"
	}
	if len(data) <= maxBytes {
		w, h := sniffImageDimensions(data)
		return data, origMime, w, h, false, nil
	}

	src, _, decErr := image.Decode(bytes.NewReader(data))
	if decErr != nil {
		return nil, "", 0, 0, false, fmt.Errorf("decode image: %w", decErr)
	}
	cur := flattenImageOpaque(src)

	encodeJPEG := func(img image.Image, quality int) ([]byte, error) {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	b := cur.Bounds()
	for idx, q := range []int{85, 75, 65, 55} {
		encoded, encErr := encodeJPEG(cur, q)
		if encErr == nil && len(encoded) <= maxBytes {
			return encoded, "image/jpeg", b.Dx(), b.Dy(), true, nil
		}
		// If high-quality full-res JPEG is still >2x over budget, jump straight to downscaling.
		if idx == 0 && encErr == nil && len(encoded) > maxBytes*2 {
			break
		}
	}

	for range 6 {
		curBounds := cur.Bounds()
		curW, curH := curBounds.Dx(), curBounds.Dy()
		if curW <= minCompressedImageDim && curH <= minCompressedImageDim {
			break
		}
		nextW := max(minCompressedImageDim, (curW*3)/4)
		nextH := max(minCompressedImageDim, (curH*3)/4)
		if nextW == curW && nextH == curH {
			break
		}
		cur = downscaleImageBilinear(cur, nextW, nextH)
		for _, q := range []int{75, 60, 45} {
			encoded, encErr := encodeJPEG(cur, q)
			if encErr == nil && len(encoded) <= maxBytes {
				return encoded, "image/jpeg", nextW, nextH, true, nil
			}
		}
	}

	return nil, "", 0, 0, false, errors.New("image remains above size limit after compression")
}

func flattenImageOpaque(src image.Image) image.Image {
	type opaquer interface {
		Opaque() bool
	}
	if op, ok := src.(opaquer); ok && op.Opaque() {
		return src
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

func downscaleImageBilinear(src image.Image, newW, newH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	if srcW <= 0 || srcH <= 0 || newW <= 0 || newH <= 0 {
		return dst
	}

	scaleX := float64(srcW) / float64(newW)
	scaleY := float64(srcH) / float64(newH)

	// Fast path for *image.RGBA sources.
	rgbaSrc, isRGBA := src.(*image.RGBA)
	for y := range newH {
		sy := (float64(y)+0.5)*scaleY - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := min(y0+1, srcH-1)
		fy := sy - float64(y0)
		iy0 := sb.Min.Y + y0
		iy1 := sb.Min.Y + y1

		for x := range newW {
			sx := (float64(x)+0.5)*scaleX - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := min(x0+1, srcW-1)
			fx := sx - float64(x0)
			ix0 := sb.Min.X + x0
			ix1 := sb.Min.X + x1

			var r00, g00, b00, r10, g10, b10, r01, g01, b01, r11, g11, b11 float64
			if isRGBA {
				o00 := rgbaSrc.PixOffset(ix0, iy0)
				o10 := rgbaSrc.PixOffset(ix1, iy0)
				o01 := rgbaSrc.PixOffset(ix0, iy1)
				o11 := rgbaSrc.PixOffset(ix1, iy1)
				r00, g00, b00 = float64(rgbaSrc.Pix[o00]), float64(rgbaSrc.Pix[o00+1]), float64(rgbaSrc.Pix[o00+2])
				r10, g10, b10 = float64(rgbaSrc.Pix[o10]), float64(rgbaSrc.Pix[o10+1]), float64(rgbaSrc.Pix[o10+2])
				r01, g01, b01 = float64(rgbaSrc.Pix[o01]), float64(rgbaSrc.Pix[o01+1]), float64(rgbaSrc.Pix[o01+2])
				r11, g11, b11 = float64(rgbaSrc.Pix[o11]), float64(rgbaSrc.Pix[o11+1]), float64(rgbaSrc.Pix[o11+2])
			} else {
				c00 := color.RGBAModel.Convert(src.At(ix0, iy0)).(color.RGBA)
				c10 := color.RGBAModel.Convert(src.At(ix1, iy0)).(color.RGBA)
				c01 := color.RGBAModel.Convert(src.At(ix0, iy1)).(color.RGBA)
				c11 := color.RGBAModel.Convert(src.At(ix1, iy1)).(color.RGBA)
				r00, g00, b00 = float64(c00.R), float64(c00.G), float64(c00.B)
				r10, g10, b10 = float64(c10.R), float64(c10.G), float64(c10.B)
				r01, g01, b01 = float64(c01.R), float64(c01.G), float64(c01.B)
				r11, g11, b11 = float64(c11.R), float64(c11.G), float64(c11.B)
			}

			w00 := (1 - fx) * (1 - fy)
			w10 := fx * (1 - fy)
			w01 := (1 - fx) * fy
			w11 := fx * fy

			off := dst.PixOffset(x, y)
			dst.Pix[off] = uint8(r00*w00 + r10*w10 + r01*w01 + r11*w11 + 0.5)
			dst.Pix[off+1] = uint8(g00*w00 + g10*w10 + g01*w01 + g11*w11 + 0.5)
			dst.Pix[off+2] = uint8(b00*w00 + b10*w10 + b01*w01 + b11*w11 + 0.5)
			dst.Pix[off+3] = 0xFF
		}
	}
	return dst
}

func formatByteSize(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func sanitizeClipStem(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 28 {
			break
		}
	}
	return b.String()
}

// buildComposerImageChipsLocked renders attached images directly inside the
// `omp.editor` glass card (`Role: "omp.composer.chips"`): 68x68 rounded thumbnails
// with native Tern full-screen `zoom` on click, right-click `annotate` canvas support,
// and a hover corner `×` remove button.
func (a *App) buildComposerImageChipsLocked() tern.Element {
	if len(a.pendingImages) == 0 {
		return nil
	}
	canAnnotate := a.session != nil && a.session.Caps().HasFeature("annotate")

	var thumbs []tern.Element
	for i, att := range a.pendingImages {
		attID := att.ID
		label := att.Name
		if label == "" {
			label = fmt.Sprintf("Image #%d", i+1)
		}
		alt := label
		if att.Width > 0 && att.Height > 0 {
			alt = fmt.Sprintf("%s (%d×%d)", label, att.Width, att.Height)
		}
		tip := alt + " · click to zoom"
		var actions *ui.Actions
		var onChange func(*tern.Change)
		if canAnnotate {
			tip = alt + " · click to zoom · right-click to annotate"
			actions = &ui.Actions{
				Menu: []ui.MenuEntry{ui.MenuAct("annotate")},
			}
			onChange = func(ev *tern.Change) {
				go a.applyAnnotatedImage(attID, ev.Value)
			}
		}

		blobID := att.BlobID
		if blobID == "" && a.blobCache != nil {
			blobID = a.blobCache[att.Path]
		}

		rmBtn := ui.Row{
			Common: ui.Common{
				Key:   "rm",
				Role:  "tagy.thumb.rm",
				Title: "Remove image",
				Aria:  "Remove " + label,
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.pendingImages = slices.DeleteFunc(a.pendingImages, func(item ImageAttachment) bool {
						return item.ID == attID
					})
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
					a.focusComposer()
				},
			},
			Align:    ui.AlignCenter,
			Children: ui.Nodes(ui.Icon{Name: "x"}),
		}

		imgNode := ui.Build(tern.KindImage, ui.Image{
			Common: ui.Common{
				Key:      attID,
				Role:     "tagy.composer.thumb",
				Title:    tip,
				Actions:  actions,
				OnChange: onChange,
			},
			Blob: blobID,
			Alt:  alt,
			Path: att.Path,
			W:    float64(att.Width),
			H:    float64(att.Height),
		}, ui.Nodes(rmBtn))

		thumbs = append(thumbs, imgNode)
	}

	return ui.Row{
		Common:   ui.Common{Key: "attachments", Role: "omp.composer.chips"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Wrap:     true,
		Children: thumbs,
	}
}

// applyAnnotatedImage receives the base64 PNG/JPEG emitted by Tern's native
// image annotator (`annotate` action -> `change` event) and updates the attachment in-place.
func (a *App) applyAnnotatedImage(attID string, rawVal any) {
	m, ok := rawVal.(map[string]any)
	if !ok {
		return
	}
	b64, _ := m["data"].(string)
	if b64 == "" {
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(decoded) == 0 {
		return
	}
	mime, _ := m["mime"].(string)
	if mime == "" {
		mime = "image/png"
	}
	imgData, finalMime, w, h, _, compErr := compressImageToLimit(decoded, mime, maxImageAttachBytes)
	if compErr != nil {
		a.pushToast("warning", "Annotated image exceeds 5 MB limit and could not be compressed")
		return
	}
	ext := extForImageMime(finalMime)
	stagedPath, _, err := stageClipboardFile("annotated", ext, imgData)
	if err != nil {
		return
	}

	a.mu.Lock()
	replaced := false
	for i := range a.pendingImages {
		if a.pendingImages[i].ID == attID {
			a.pendingImages[i].Path = stagedPath
			a.pendingImages[i].MimeType = finalMime
			a.pendingImages[i].Size = int64(len(imgData))
			a.pendingImages[i].BlobID = ""
			if w > 0 && h > 0 {
				a.pendingImages[i].Width = w
				a.pendingImages[i].Height = h
			}
			replaced = true
			break
		}
	}
	a.mu.Unlock()
	if replaced {
		a.requestRedraw()
		a.ensureImageBlobAsync(stagedPath, finalMime, imgData)
	}
}

type preparedMentionImage struct {
	OrigPath   string
	StagedPath string
	MimeType   string
	Width      int
	Height     int
	Size       int64
	Data       []byte
	Compressed bool
}

func buildPromptBlocks(cwd, text string, extraImages []ImageAttachment) []acp.PromptBlock {
	blocks, _, _ := buildPromptBlocksWithRoots(cwd, nil, text, extraImages)
	return blocks
}

func buildPromptBlocksWithRoots(cwd string, addDirs []string, text string, extraImages []ImageAttachment) (blocks []acp.PromptBlock, skippedLarge []string, preparedImgs []preparedMentionImage) {
	seenImgPaths := make(map[string]bool, len(extraImages))
	for _, att := range extraImages {
		if key := normalizeImageDedupePath(att.Path); key != "" {
			seenImgPaths[key] = true
		}
		if data, err := os.ReadFile(att.Path); err == nil && len(data) <= maxImageAttachBytes {
			mime := firstNonEmptyStr(att.MimeType, imageMimeTypeForExt(filepath.Ext(att.Path)), "image/png")
			blocks = append(blocks, acp.PromptBlock{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(data),
				MimeType: mime,
			})
		}
	}
	for _, abs := range ResolveAtMentionsInRoots(cwd, addDirs, text) {
		if mime := imageMimeTypeForExt(filepath.Ext(abs)); mime != "" {
			if key := normalizeImageDedupePath(abs); key != "" && seenImgPaths[key] {
				continue
			}
			if data, err := os.ReadFile(abs); err == nil && len(data) > 0 {
				imgData, finalMime, w, h, compressed, compErr := compressImageToLimit(data, mime, maxImageAttachBytes)
				if compErr == nil {
					if key := normalizeImageDedupePath(abs); key != "" {
						seenImgPaths[key] = true
					}
					stagedPath := abs
					if compressed {
						if staged, _, sErr := stageClipboardFile("mention", extForImageMime(finalMime), imgData); sErr == nil {
							stagedPath = staged
						}
					}
					preparedImgs = append(preparedImgs, preparedMentionImage{
						OrigPath:   abs,
						StagedPath: stagedPath,
						MimeType:   finalMime,
						Width:      w,
						Height:     h,
						Size:       int64(len(imgData)),
						Data:       imgData,
						Compressed: compressed,
					})
					blocks = append(blocks, acp.PromptBlock{
						Type:     "image",
						Data:     base64.StdEncoding.EncodeToString(imgData),
						MimeType: finalMime,
					})
				}
			}
			continue
		}
		if st, err := os.Stat(abs); err == nil {
			if st.Size() > maxEmbeddedFileBytes {
				skippedLarge = append(skippedLarge, pathutil.DisplayPath(abs, cwd))
				continue
			}
			if data, err := os.ReadFile(abs); err == nil {
				blocks = append(blocks, acp.PromptBlock{
					Type: "resource",
					Resource: &acp.EmbeddedResource{
						URI:  "file://" + filepath.ToSlash(abs),
						Text: string(data),
					},
				})
			}
		}
	}
	if strings.TrimSpace(text) != "" || len(blocks) == 0 {
		blocks = append(blocks, acp.TextBlock(text))
	}
	return blocks, skippedLarge, preparedImgs
}
