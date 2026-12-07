//go:build !windows

package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

func readSystemClipboard(ctx context.Context, preferImage bool) (ClipboardPayload, error) {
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
	switch runtime.GOOS {
	case "darwin":
		tmpPath := filepath.Join(os.TempDir(), fmt.Sprintf("tern-agy-clip-%d.png", time.Now().UnixNano()))
		defer os.Remove(tmpPath)
		osa := fmt.Sprintf(`set f to open for access POSIX file %q with write permission
try
	set eof f to 0
	write (the clipboard as «class PNGf») to f
	close access f
on error errMsg
	try
		close access f
	end try
	error errMsg
end try`, tmpPath)
		if err := pathutil.BackgroundCommandContext(ctx, "osascript", "-e", osa).Run(); err != nil {
			return nil
		}
		data, err := os.ReadFile(tmpPath)
		if err != nil {
			return nil
		}
		return data

	default:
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
