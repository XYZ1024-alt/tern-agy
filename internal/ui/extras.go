package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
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
	for qi := range a.queue {
		for ii := range a.queue[qi].Images {
			if a.queue[qi].Images[ii].Path == filePath {
				a.queue[qi].Images[ii].BlobID = blobID
			}
		}
	}
	for _, t := range a.turns {
		if t.User == nil {
			continue
		}
		for ii := range t.User.Images {
			if t.User.Images[ii].Path == filePath {
				t.User.Images[ii].BlobID = blobID
				a.bumpViewCacheLocked()
			}
		}
	}
}

// syncAllImageBlobs uploads any attachments added before the TSP session connected.
func (a *App) syncAllImageBlobs() {
	a.mu.Lock()
	var pending []ImageAttachment
	for _, img := range a.pendingImages {
		if img.BlobID == "" && img.Path != "" {
			pending = append(pending, img)
		}
	}
	for _, t := range a.turns {
		if t.User == nil {
			continue
		}
		for _, img := range t.User.Images {
			if img.BlobID == "" && img.Path != "" {
				pending = append(pending, img)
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
// modal inputs (Picker filter and Elicitation prompts) when `Ctrl+V` is pressed.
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

// PasteClipboardImage explicitly extracts an image from the system clipboard
// (`/paste` or `Alt+V`) even when text is also present on the clipboard.
func (a *App) PasteClipboardImage() {
	a.HandleClipboardPaste(true)
}

// HandleClipboardPaste handles `Ctrl+V` (`preferImage == false`) and `/paste` / `Alt+V`
// (`preferImage == true`), seamlessly attaching screenshots or copied image files as
// `omp`-style visual thumbnails while preserving instant text pasting.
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
		if len(payload.ImagePNG) > maxImageAttachBytes {
			a.pushToast("warning", "Clipboard image exceeds 5 MB limit")
			return
		}
		outPath, _, saveErr := stageClipboardFile("clipboard", ".png", payload.ImagePNG)
		if saveErr != nil {
			a.pushToast("error", "Cannot save clipboard image: "+saveErr.Error())
			return
		}
		a.attachImageBytes(outPath, "", "image/png", payload.ImagePNG)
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
	a.mu.Unlock()

	a.requestRedraw()
	a.ensureImageBlobAsync(stagedPath, att.MimeType, data)
}

func (a *App) applyPastedFiles(paths []string, imagesOnly bool) {
	var textTokens []string
	var attached int
	var oversized int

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
			if len(data) > maxImageAttachBytes {
				oversized++
				continue
			}
			ext := strings.ToLower(filepath.Ext(clean))
			stem := strings.TrimSuffix(filepath.Base(clean), filepath.Ext(clean))
			stagedPath, _, err := stageClipboardFile(stem, ext, data)
			if err != nil {
				continue
			}
			a.attachImageBytes(stagedPath, filepath.Base(clean), imageMimeTypeForExt(ext), data)
			attached++
			continue
		}
		if !imagesOnly {
			textTokens = append(textTokens, formatPastedFileToken(cwd, clean))
		}
	}

	if len(textTokens) > 0 {
		joined := strings.Join(textTokens, " ")
		a.mu.Lock()
		if !a.composer.Empty() && a.composer.cursor > 0 && a.composer.text[a.composer.cursor-1] != ' ' && a.composer.text[a.composer.cursor-1] != '\n' {
			joined = " " + joined
		}
		a.composer.Insert(joined + " ")
		a.refreshCompletionLocked(false)
		a.mu.Unlock()
		a.requestRedraw()
	}

	if oversized > 0 {
		a.pushToast("warning", "Copied image exceeds 5 MB limit")
	} else if imagesOnly && attached == 0 {
		a.pushToast("info", "No supported image file found in clipboard")
	}
}

func formatPastedFileToken(cwd, targetPath string) string {
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, targetPath); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			slashRel := filepath.ToSlash(rel)
			if !strings.ContainsAny(slashRel, " \t") {
				return "@" + slashRel
			}
		}
	}
	if strings.ContainsAny(targetPath, " \t") {
		return `"` + targetPath + `"`
	}
	return targetPath
}

func stageClipboardFile(stem, ext string, data []byte) (outPath, fileName string, err error) {
	tmpDir := filepath.Join(os.TempDir(), "tern-agy-clips")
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
	fileName = fmt.Sprintf("%s-%s%s", safeStem, time.Now().Format("150405.000"), ext)
	outPath = filepath.Join(tmpDir, fileName)
	if err := os.WriteFile(outPath, data, 0o600); err != nil {
		return "", "", err
	}
	return outPath, fileName, nil
}

func sanitizeClipStem(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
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
					a.mu.Unlock()
					a.requestRedraw()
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
	if err != nil || len(decoded) == 0 || len(decoded) > maxImageAttachBytes {
		return
	}
	mime, _ := m["mime"].(string)
	if mime == "" {
		mime = "image/png"
	}
	ext := extForImageMime(mime)
	stagedPath, _, err := stageClipboardFile("annotated", ext, decoded)
	if err != nil {
		return
	}
	w, h := sniffImageDimensions(decoded)

	a.mu.Lock()
	replaced := false
	for i := range a.pendingImages {
		if a.pendingImages[i].ID == attID {
			a.pendingImages[i].Path = stagedPath
			a.pendingImages[i].MimeType = mime
			a.pendingImages[i].Size = int64(len(decoded))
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
		a.ensureImageBlobAsync(stagedPath, mime, decoded)
	}
}

// RunBangShellCommand executes a local `!<command>` directly inside the active
// workspace without consuming an LLM turn, rendering live output in a native
// `ui.Tool` card and allowing `Esc` / `Ctrl+C` interruption.
func (a *App) RunBangShellCommand(rawCmd string) {
	cmdLine := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rawCmd), "!"))
	if cmdLine == "" {
		return
	}

	now := time.Now()
	cmdCtx, cmdCancel := context.WithCancel(a.ctx)

	a.mu.Lock()
	a.seqCounter++
	tid := fmt.Sprintf("t%d", a.seqCounter)
	toolEntry := &ToolEntry{
		ID:         tid + "_bang",
		Name:       "run_command",
		Title:      cmdLine,
		Kind:       "execute",
		Status:     "in_progress",
		Target:     cmdLine,
		TargetKind: ui.TargetCommand,
		Command:    cmdLine,
		StartedAt:  now,
	}
	turn := &ConversationTurn{
		ID: tid,
		User: &TurnItem{
			ID:        tid + "_u",
			Kind:      ItemUser,
			Text:      "!" + cmdLine,
			StartedAt: now,
		},
		Items: []*TurnItem{{
			ID:        tid + "_it",
			Kind:      ItemTool,
			StartedAt: now,
			Tool:      toolEntry,
		}},
	}
	a.turns = append(a.turns, turn)
	a.running = true
	a.turnStart = now
	a.localCmdCancel = cmdCancel
	a.lastAct = Activity{State: "working"}
	cwd := a.cwd
	a.mu.Unlock()
	a.requestRedraw()

	go func() {
		defer cmdCancel()
		cmd := buildPlatformShellCommand(cmdCtx, cwd, cmdLine)
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw

		var outBuf bytes.Buffer
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			chunk := make([]byte, 4096)
			var lastFlush time.Time
			for {
				n, rErr := pr.Read(chunk)
				if n > 0 {
					outBuf.Write(chunk[:n])
					if time.Since(lastFlush) >= 24*time.Millisecond {
						snapshot := outBuf.String()
						a.mu.Lock()
						toolEntry.setOutput(snapshot)
						a.mu.Unlock()
						a.requestRedraw()
						lastFlush = time.Now()
					}
				}
				if rErr != nil {
					return
				}
			}
		}()

		err := cmd.Start()
		if err == nil {
			err = cmd.Wait()
		}
		_ = pw.Close()
		<-readDone
		_ = pr.Close()

		ended := time.Now()
		finalOut := outBuf.String()

		exitCode := 0
		status := "completed"
		aborted := false
		if err != nil {
			if errors.Is(cmdCtx.Err(), context.Canceled) {
				status = "cancelled"
				aborted = true
			} else {
				status = "failed"
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) {
					exitCode = exitErr.ExitCode()
				} else {
					exitCode = 1
					if finalOut == "" {
						finalOut = err.Error()
					}
				}
			}
		}

		a.mu.Lock()
		toolEntry.setOutput(finalOut)
		toolEntry.Status = status
		toolEntry.EndedAt = ended
		toolEntry.ExitCode = &exitCode
		turn.Footer = &TurnFooter{
			Duration: ended.Sub(now),
			Aborted:  aborted,
		}
		a.localCmdCancel = nil
		a.running = false
		if status == "failed" {
			a.lastAct = Activity{State: "idle"}
		} else {
			a.lastAct = Activity{State: "done"}
		}

		var nextTurn *ConversationTurn
		var nextItem *queuedPrompt
		if !aborted {
			nextTurn, nextItem = a.dequeueNextPromptLocked()
		}
		a.mu.Unlock()
		a.requestRedraw()
		go a.probeGitBranchAsync()

		if nextTurn != nil && nextItem != nil {
			go a.executeTurn(nextTurn, nextItem.Text, nextItem.Images)
		}
	}()
}

func buildPlatformShellCommand(ctx context.Context, cwd, cmdLine string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		if pwsh, err := exec.LookPath("pwsh.exe"); err == nil {
			cmd = exec.CommandContext(ctx, pwsh, "-NoLogo", "-NoProfile", "-Command", cmdLine)
		} else {
			cmd = exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-Command", cmdLine)
		}
	} else {
		sh := firstNonEmptyStr(os.Getenv("SHELL"), "/bin/sh")
		cmd = exec.CommandContext(ctx, sh, "-c", cmdLine)
	}
	cmd.Dir = filepath.Clean(cwd)
	pathutil.HideBackgroundWindow(cmd)
	return cmd
}
