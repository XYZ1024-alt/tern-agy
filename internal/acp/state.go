package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

const (
	// MaxPromptHistoryEntries caps persisted prompt history entries per working directory.
	MaxPromptHistoryEntries = 100

	sessionTitlesFileName = "session-titles.json"
	promptHistoryFileName = "prompt-history.json"
)

var stateFileMu sync.Mutex

type sessionTitlesDoc struct {
	Version int               `json:"version"`
	Titles  map[string]string `json:"titles"`
}

type promptHistoryDoc struct {
	Version int                 `json:"version"`
	ByCwd   map[string][]string `json:"byCwd"`
}

// ResolveStateDir resolves tagy's local state directory in order:
//  1. explicit overrideDir when non-empty
//  2. <TAGY_DATA_DIR>/state when TAGY_DATA_DIR is set
//  3. <homeDir>/.gemini/antigravity-cli/tagy (falling back to os.UserHomeDir)
func ResolveStateDir(overrideDir, homeDir string) (string, error) {
	if explicit := strings.TrimSpace(overrideDir); explicit != "" {
		return filepath.Clean(explicit), nil
	}
	if dataDir := strings.TrimSpace(os.Getenv("TAGY_DATA_DIR")); dataDir != "" {
		return filepath.Join(filepath.Clean(dataDir), "state"), nil
	}
	home := strings.TrimSpace(homeDir)
	if home == "" {
		resolved, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home directory: %w", err)
		}
		home = strings.TrimSpace(resolved)
	}
	if home == "" {
		return "", errors.New("acp: user home directory is empty")
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "tagy"), nil
}

// LoadSessionTitles reads persisted custom session titles from stateDir.
// Returns an empty non-nil map when the file does not yet exist.
func LoadSessionTitles(stateDir string) (map[string]string, error) {
	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return nil, err
	}
	stateFileMu.Lock()
	defer stateFileMu.Unlock()
	return readSessionTitlesLocked(filepath.Join(dir, sessionTitlesFileName))
}

// SaveSessionTitle atomically persists (or deletes when title is blank) a custom
// display title for sessionID inside stateDir.
func SaveSessionTitle(stateDir, sessionID, title string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	title = strings.TrimSpace(title)

	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, sessionTitlesFileName)

	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	titles, err := readSessionTitlesLocked(path)
	if err != nil {
		return err
	}
	if title == "" {
		if _, exists := titles[sessionID]; !exists {
			return nil
		}
		delete(titles, sessionID)
	} else {
		if titles[sessionID] == title {
			return nil
		}
		titles[sessionID] = title
	}
	return writeJSONFileAtomic(path, sessionTitlesDoc{
		Version: 1,
		Titles:  titles,
	})
}

// LoadPromptHistory returns the persisted prompt history for cwd (at most
// MaxPromptHistoryEntries entries, oldest first). Returns nil, nil when absent.
func LoadPromptHistory(stateDir, cwd string) ([]string, error) {
	key := normalizeStateCwdKey(cwd)
	if key == "" {
		return nil, nil
	}
	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return nil, err
	}

	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	byCwd, err := readPromptHistoryLocked(filepath.Join(dir, promptHistoryFileName))
	if err != nil {
		return nil, err
	}
	entries := byCwd[key]
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > MaxPromptHistoryEntries {
		entries = entries[len(entries)-MaxPromptHistoryEntries:]
	}
	return slices.Clone(entries), nil
}

// AppendPromptHistory atomically appends prompt to cwd's persisted history,
// skipping consecutive duplicates and capping the per-cwd list at 100 entries.
func AppendPromptHistory(stateDir, cwd, prompt string) error {
	key := normalizeStateCwdKey(cwd)
	prompt = strings.TrimSpace(prompt)
	if key == "" || prompt == "" {
		return nil
	}
	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, promptHistoryFileName)

	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	byCwd, err := readPromptHistoryLocked(path)
	if err != nil {
		return err
	}
	entries := byCwd[key]
	if n := len(entries); n > 0 && entries[n-1] == prompt {
		return nil
	}
	entries = append(entries, prompt)
	if len(entries) > MaxPromptHistoryEntries {
		entries = entries[len(entries)-MaxPromptHistoryEntries:]
	}
	byCwd[key] = entries

	return writeJSONFileAtomic(path, promptHistoryDoc{
		Version: 1,
		ByCwd:   byCwd,
	})
}

func ensureResolvedStateDir(stateDir string) (string, error) {
	if strings.TrimSpace(stateDir) != "" {
		return filepath.Clean(stateDir), nil
	}
	return ResolveStateDir("", "")
}

func normalizeStateCwdKey(cwd string) string {
	norm := pathutil.NormalizeACPPath(cwd)
	if norm == "" {
		return ""
	}
	key := filepath.ToSlash(filepath.Clean(norm))
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

func readSessionTitlesLocked(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make(map[string]string), nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, utf8BOM))
	if len(trimmed) == 0 {
		return make(map[string]string), nil
	}
	var doc sessionTitlesDoc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	out := make(map[string]string, len(doc.Titles))
	maps.Copy(out, doc.Titles)
	return out, nil
}

func readPromptHistoryLocked(path string) (map[string][]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make(map[string][]string), nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, utf8BOM))
	if len(trimmed) == 0 {
		return make(map[string][]string), nil
	}
	var doc promptHistoryDoc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	out := make(map[string][]string, len(doc.ByCwd))
	for k, v := range doc.ByCwd {
		out[k] = slices.Clone(v)
	}
	return out, nil
}

func writeJSONFileAtomic(path string, v any) error {
	var outBuf bytes.Buffer
	enc := json.NewEncoder(&outBuf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state dir %s: %w", dir, err)
	}

	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(outBuf.Bytes()); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp state file: %w", err)
	}
	_ = tmpFile.Chmod(0o600)
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	cleanupTmp = false
	return nil
}
