//go:build !windows

package ui

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

func readSystemClipboard(ctx context.Context, preferImage bool) (ClipboardPayload, error) {
	if runtime.GOOS == "darwin" {
		return readDarwinClipboard(ctx, preferImage)
	}
	if !preferImage {
		if txt := readUnixClipboardText(ctx); txt != "" {
			return ClipboardPayload{Text: txt}, nil
		}
	}
	if img := readUnixClipboardImagePNG(ctx); len(img) > 0 {
		return ClipboardPayload{ImagePNG: img}, nil
	}
	if preferImage {
		return ClipboardPayload{}, nil
	}
	return ClipboardPayload{Text: readUnixClipboardText(ctx)}, nil
}

// readDarwinClipboard inspects macOS NSPasteboard via JXA (argv-safe, no script
// interpolation), supporting Finder copied file URLs, PNG/TIFF/JPEG pasteboard
// images (converted to PNG), and plain text.
func readDarwinClipboard(ctx context.Context, preferImage bool) (ClipboardPayload, error) {
	tmpFile, err := os.CreateTemp("", "tern-agy-clip-*.png")
	if err != nil {
		if txt := readUnixClipboardText(ctx); txt != "" {
			return ClipboardPayload{Text: txt}, nil
		}
		return ClipboardPayload{}, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	// Pass tmpPath via argv (never interpolated into source) and query NSPasteboard:
	// 1. Finder file URLs -> files[]
	// 2. Native pasteboard image (PNG, TIFF, JPEG, etc.) -> PNG written to tmpPath
	// 3. Plain text fallback -> text
	const jxa = `ObjC.import('AppKit');
ObjC.import('Foundation');
function run(argv) {
	var outPath = argv[0];
	var preferImage = argv[1] === '1';
	var pb = $.NSPasteboard.generalPasteboard;
	var res = { files: [], hasImage: false, text: '' };

	var items = pb.pasteboardItems;
	if (items && items.count > 0) {
		for (var i = 0; i < items.count; i++) {
			var u = items.objectAtIndex(i).stringForType($.NSPasteboardTypeFileURL);
			if (u && !u.isNil()) {
				var nsurl = $.NSURL.URLWithString(u);
				if (nsurl && !nsurl.isNil()) {
					var p = ObjC.unwrap(nsurl.path);
					if (p && p.length > 0) {
						res.files.push(p);
					}
				}
			}
		}
	}

	if (res.files.length > 0) {
		return JSON.stringify(res);
	}

	var plain = pb.stringForType($.NSPasteboardTypeString);
	var plainStr = (plain && !plain.isNil()) ? ObjC.unwrap(plain) : '';

	var pngData = pb.dataForType($.NSPasteboardTypePNG);
	var hasDirectImage = (pngData && !pngData.isNil() && pngData.length > 0);
	var tiffData = null;
	if (!hasDirectImage) {
		tiffData = pb.dataForType($.NSPasteboardTypeTIFF);
		hasDirectImage = (tiffData && !tiffData.isNil() && tiffData.length > 0);
	}

	if (!preferImage && plainStr.length > 0 && !hasDirectImage) {
		res.text = plainStr;
		return JSON.stringify(res);
	}

	if (hasDirectImage) {
		var written = false;
		if (pngData && !pngData.isNil() && pngData.length > 0) {
			written = pngData.writeToFileAtomically(outPath, true);
		} else if (tiffData && !tiffData.isNil() && tiffData.length > 0) {
			var rep = $.NSBitmapImageRep.imageRepWithData(tiffData);
			if (rep && !rep.isNil()) {
				var converted = rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $({}));
				if (converted && !converted.isNil() && converted.length > 0) {
					written = converted.writeToFileAtomically(outPath, true);
				}
			}
		}
		if (written) {
			res.hasImage = true;
			return JSON.stringify(res);
		}
	}

	if (!preferImage && plainStr.length > 0) {
		res.text = plainStr;
	}
	return JSON.stringify(res);
}`

	prefFlag := "0"
	if preferImage {
		prefFlag = "1"
	}
	out, runErr := pathutil.BackgroundCommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa, "--", tmpPath, prefFlag).Output()
	if runErr != nil {
		if !preferImage {
			if txt := readUnixClipboardText(ctx); txt != "" {
				return ClipboardPayload{Text: txt}, nil
			}
		}
		return ClipboardPayload{}, nil
	}

	var parsed struct {
		Files    []string `json:"files"`
		HasImage bool     `json:"hasImage"`
		Text     string   `json:"text"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &parsed); err != nil {
		if !preferImage {
			if txt := readUnixClipboardText(ctx); txt != "" {
				return ClipboardPayload{Text: txt}, nil
			}
		}
		return ClipboardPayload{}, nil
	}
	if len(parsed.Files) > 0 {
		return ClipboardPayload{Files: parsed.Files}, nil
	}
	if parsed.HasImage {
		if data, err := os.ReadFile(tmpPath); err == nil && len(data) > 0 {
			return ClipboardPayload{ImagePNG: data}, nil
		}
	}
	if !preferImage && parsed.Text != "" {
		return ClipboardPayload{Text: parsed.Text}, nil
	}
	return ClipboardPayload{}, nil
}

func readUnixClipboardText(ctx context.Context) string {
	switch runtime.GOOS {
	case "darwin":
		out, err := pathutil.BackgroundCommandContext(ctx, "pbpaste").Output()
		if err == nil {
			return string(out)
		}
	default:
		if _, err := exec.LookPath("wl-paste"); err == nil {
			if out, runErr := pathutil.BackgroundCommandContext(ctx, "wl-paste", "--no-newline", "--type", "text/plain").Output(); runErr == nil && len(out) > 0 {
				return string(out)
			}
		}
		if _, err := exec.LookPath("xclip"); err == nil {
			if out, runErr := pathutil.BackgroundCommandContext(ctx, "xclip", "-selection", "clipboard", "-o").Output(); runErr == nil && len(out) > 0 {
				return string(out)
			}
		}
	}
	return ""
}

func readUnixClipboardImagePNG(ctx context.Context) []byte {
	if _, err := exec.LookPath("wl-paste"); err == nil {
		if data, runErr := pathutil.BackgroundCommandContext(ctx, "wl-paste", "--no-newline", "--type", "image/png").Output(); runErr == nil && len(data) > 0 {
			return data
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		if data, runErr := pathutil.BackgroundCommandContext(ctx, "xclip", "-selection", "clipboard", "-t", "image/png", "-o").Output(); runErr == nil && len(data) > 0 {
			return data
		}
	}
	return nil
}

func writeSystemClipboard(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = pathutil.BackgroundCommand("pbcopy")
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = pathutil.BackgroundCommand("wl-copy")
		} else {
			cmd = pathutil.BackgroundCommand("xclip", "-selection", "clipboard")
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
