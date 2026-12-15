package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const (
	// MaxPromptHistoryEntries caps persisted global prompt history entries.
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
	Prompts []string            `json:"prompts,omitempty"`
	ByCwd   map[string][]string `json:"byCwd,omitempty"`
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

// LoadPromptHistory returns the persisted global prompt history (at most
// `MaxPromptHistoryEntries` entries, oldest first). Returns `nil, nil` when absent.
func LoadPromptHistory(stateDir string) ([]string, error) {
	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return nil, err
	}

	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	entries, err := readPromptHistoryLocked(filepath.Join(dir, promptHistoryFileName))
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > MaxPromptHistoryEntries {
		entries = entries[len(entries)-MaxPromptHistoryEntries:]
	}
	return slices.Clone(entries), nil
}

// PrependPromptHistory merges older `entries` ahead of the global prompt history
// on disk without overwriting newer prompts from other panes. It drops blank
// entries and entries already present in disk history, caps the result at
// `MaxPromptHistoryEntries`, and skips disk writes when nothing changes.
func PrependPromptHistory(stateDir string, entries []string) error {
	if len(entries) == 0 {
		return nil
	}
	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, promptHistoryFileName)

	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	existing, err := readPromptHistoryLocked(path)
	if err != nil {
		return err
	}
	if len(existing) > MaxPromptHistoryEntries {
		existing = existing[len(existing)-MaxPromptHistoryEntries:]
	}
	room := MaxPromptHistoryEntries - len(existing)
	if room <= 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(existing)+len(entries))
	for _, entry := range existing {
		seen[entry] = struct{}{}
	}
	rev := make([]string, 0, min(len(entries), room))
	for i := len(entries) - 1; i >= 0; i-- {
		prompt := normalizePromptHistoryEntry(entries[i])
		if prompt == "" {
			continue
		}
		if _, dup := seen[prompt]; dup {
			continue
		}
		seen[prompt] = struct{}{}
		rev = append(rev, prompt)
		if len(rev) >= room {
			break
		}
	}
	if len(rev) == 0 {
		return nil
	}
	slices.Reverse(rev)
	merged := append(rev, existing...)
	return writeJSONFileAtomic(path, promptHistoryDoc{
		Version: 2,
		Prompts: merged,
	})
}

// AppendPromptHistory atomically appends `prompt` to the global history,
// skipping consecutive duplicates and capping the list at `MaxPromptHistoryEntries`.
func AppendPromptHistory(stateDir, prompt string) error {
	prompt = normalizePromptHistoryEntry(prompt)
	if prompt == "" {
		return nil
	}
	dir, err := ensureResolvedStateDir(stateDir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, promptHistoryFileName)

	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	entries, err := readPromptHistoryLocked(path)
	if err != nil {
		return err
	}
	if n := len(entries); n > 0 && entries[n-1] == prompt {
		return nil
	}
	entries = append(entries, prompt)
	if len(entries) > MaxPromptHistoryEntries {
		entries = entries[len(entries)-MaxPromptHistoryEntries:]
	}

	return writeJSONFileAtomic(path, promptHistoryDoc{
		Version: 2,
		Prompts: entries,
	})
}

func ensureResolvedStateDir(stateDir string) (string, error) {
	if strings.TrimSpace(stateDir) != "" {
		return filepath.Clean(stateDir), nil
	}
	return ResolveStateDir("", "")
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

func readPromptHistoryLocked(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, utf8BOM))
	if len(trimmed) == 0 {
		return nil, nil
	}
	var doc promptHistoryDoc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if doc.Version >= 2 || len(doc.Prompts) > 0 {
		return sanitizePromptHistory(doc.Prompts), nil
	}
	if len(doc.ByCwd) == 0 {
		return nil, nil
	}
	return flattenLegacyPromptHistory(doc.ByCwd), nil
}

func normalizePromptHistoryEntry(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.TrimSpace(s)
}

func sanitizePromptHistory(entries []string) []string {
	if len(entries) == 0 {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		clean := normalizePromptHistoryEntry(entry)
		if clean == "" {
			continue
		}
		if n := len(out); n > 0 && out[n-1] == clean {
			continue
		}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// flattenLegacyPromptHistory converts v1 per-workspace history into a single
// global slice. When combined entries exceed `MaxPromptHistoryEntries`, it trims
// the oldest entries from the largest workspace buckets so every workspace keeps
// its most recent prompts instead of losing earlier paths alphabetically.
func flattenLegacyPromptHistory(byCwd map[string][]string) []string {
	keys := make([]string, 0, len(byCwd))
	for k := range byCwd {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	buckets := make([][]string, 0, len(keys))
	total := 0
	for _, k := range keys {
		clean := sanitizePromptHistory(byCwd[k])
		if len(clean) == 0 {
			continue
		}
		buckets = append(buckets, clean)
		total += len(clean)
	}
	if total == 0 {
		return nil
	}
	for total > MaxPromptHistoryEntries {
		maxIdx := 0
		for i := 1; i < len(buckets); i++ {
			if len(buckets[i]) > len(buckets[maxIdx]) {
				maxIdx = i
			}
		}
		buckets[maxIdx] = buckets[maxIdx][1:]
		total--
	}

	out := make([]string, 0, total)
	for _, bucket := range buckets {
		for _, entry := range bucket {
			if n := len(out); n > 0 && out[n-1] == entry {
				continue
			}
			out = append(out, entry)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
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
