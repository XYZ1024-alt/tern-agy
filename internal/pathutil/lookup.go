// Package pathutil resolves tool binaries across GUI/CLI environments and
// normalizes workspace file paths returned by ACP servers.
package pathutil

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// FindAgy locates the real Google Antigravity CLI executable (`agy`), checking
// TAGY_AGY_BIN first, then scanning PATH, then common installation paths on
// Windows, macOS, and Linux — strictly skipping our own executable or any
// Tern plugin shim directory so `shims/agy` never recurses into itself.
func FindAgy() (string, error) {
	selfPath, _ := os.Executable()
	return FindAgyWithEnv(runtime.GOOS, selfPath, os.Getenv)
}

// FindAgyWithEnv is the testable core of FindAgy.
func FindAgyWithEnv(goos, selfPath string, getenv func(string) string) (string, error) {
	if override := strings.TrimSpace(getenv("TAGY_AGY_BIN")); override != "" {
		if fileExists(override) && !IsShimOrSelf(override, selfPath) {
			return override, nil
		}
	}

	names := []string{"agy"}
	if goos == "windows" {
		names = []string{"agy.exe", "agy.cmd", "agy.bat"}
	}
	for _, dir := range filepath.SplitList(getenv("PATH")) {
		dir = strings.Trim(strings.TrimSpace(dir), `"`)
		if dir == "" {
			continue
		}
		for _, name := range names {
			candidate := filepath.Join(dir, name)
			if fileExists(candidate) && !IsShimOrSelf(candidate, selfPath) {
				return candidate, nil
			}
		}
	}

	for _, candidate := range agyFallbackPaths(goos, getenv) {
		if fileExists(candidate) && !IsShimOrSelf(candidate, selfPath) {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: "agy", Err: exec.ErrNotFound}
}

// IsShimOrSelf reports whether candidate points to the running binary itself
// or a Tern plugin shim wrapper inside `plugin-data/.../shims`.
func IsShimOrSelf(candidate, selfPath string) bool {
	if candidate == "" {
		return true
	}
	cleanCand := strings.ToLower(filepath.ToSlash(filepath.Clean(candidate)))
	if strings.Contains(cleanCand, "/plugin-data/agy/shims/") || strings.Contains(cleanCand, "/plugin-data/agy/bin/") {
		return true
	}
	base := filepath.Base(cleanCand)
	if base == "tagy" || base == "tagy.exe" {
		return true
	}
	if selfPath != "" {
		if SameDir(candidate, selfPath) {
			return true
		}
		if stA, errA := os.Stat(candidate); errA == nil {
			if stB, errB := os.Stat(selfPath); errB == nil && os.SameFile(stA, stB) {
				return true
			}
		}
	}
	return false
}

func agyFallbackPaths(goos string, getenv func(string) string) []string {
	home := firstNonEmpty(getenv("HOME"), getenv("USERPROFILE"))
	var out []string
	if goos == "windows" {
		if localApp := getenv("LOCALAPPDATA"); localApp != "" {
			out = append(out,
				filepath.Join(localApp, "agy", "bin", "agy.exe"),
				filepath.Join(localApp, "Programs", "Antigravity", "bin", "agy.exe"),
				filepath.Join(localApp, "Programs", "agy", "bin", "agy.exe"),
			)
		}
		if home != "" {
			out = append(out,
				filepath.Join(home, "AppData", "Local", "agy", "bin", "agy.exe"),
				filepath.Join(home, ".local", "bin", "agy.exe"),
				filepath.Join(home, "go", "bin", "agy.exe"),
			)
		}
		return out
	}
	if home != "" {
		out = append(out,
			filepath.Join(home, ".local", "bin", "agy"),
			filepath.Join(home, ".antigravity", "bin", "agy"),
			filepath.Join(home, "bin", "agy"),
			filepath.Join(home, "go", "bin", "agy"),
		)
	}
	out = append(out,
		"/opt/homebrew/bin/agy",
		"/usr/local/bin/agy",
		"/usr/bin/agy",
	)
	return out
}

// NormalizeACPPath converts URI-like Windows paths emitted by ACP servers
// (e.g. "/C:/Users/foo/bar.go") into native filesystem paths while leaving
// POSIX paths untouched.
func NormalizeACPPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "file://") {
		p = strings.TrimPrefix(p, "file://")
		if unescaped, err := url.PathUnescape(p); err == nil {
			p = unescaped
		}
	}
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		p = p[1:]
	}
	if runtime.GOOS == "windows" && len(p) >= 2 && isASCIIAlpha(p[0]) && p[1] == ':' {
		return filepath.Clean(filepath.FromSlash(p))
	}
	return filepath.Clean(p)
}

// SameDir reports whether two directory paths refer to the same normalized
// workspace directory across ACP "/C:/..." and native path formats.
func SameDir(a, b string) bool {
	na := NormalizeACPPath(a)
	nb := NormalizeACPPath(b)
	if na == "" || nb == "" {
		return na == nb
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}

// DisplayPath returns p relative to cwd when inside cwd, or ~/... when inside
// the user's home directory, using forward slashes for clean UI display.
func DisplayPath(p, cwd string) string {
	norm := NormalizeACPPath(p)
	if norm == "" {
		return p
	}
	normCwd := NormalizeACPPath(cwd)
	if normCwd != "" {
		if rel, err := filepath.Rel(normCwd, norm); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return filepath.ToSlash(rel)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		normHome := NormalizeACPPath(home)
		if SameDir(norm, normHome) {
			return "~"
		}
		prefix := normHome + string(filepath.Separator)
		if runtime.GOOS == "windows" {
			if len(norm) > len(prefix) && strings.EqualFold(norm[:len(prefix)], prefix) {
				return "~/" + filepath.ToSlash(norm[len(prefix):])
			}
		} else if strings.HasPrefix(norm, prefix) {
			return "~/" + filepath.ToSlash(strings.TrimPrefix(norm, prefix))
		}
	}
	return filepath.ToSlash(norm)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS != "windows" {
		return st.Mode()&0o111 != 0
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
