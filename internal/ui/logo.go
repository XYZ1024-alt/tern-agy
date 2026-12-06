package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var settingsFileMu sync.Mutex

// agyPixelGrid encodes the exact 12x10 pixel-art rainbow 'A' mark from native `agy` CLI.
var agyPixelGrid = [10][12]string{
	{"", "", "", "", "", "#f2922e", "#f07236", "", "", "", "", ""},
	{"", "", "", "", "#dbb131", "#f6912e", "#f37337", "#f0583b", "", "", "", ""},
	{"", "", "", "#9ec345", "#b5b43e", "#e2993d", "#f67a34", "#f86a35", "#ef5442", "", "", ""},
	{"", "", "", "#86c64e", "#75b45e", "#cc954d", "#ef7947", "#e16652", "#e14f59", "", "", ""},
	{"", "", "#7cc251", "#71c25c", "#5ca98f", "#5c91b3", "#8373b0", "#746fc3", "#995da8", "#9c5b97", "", ""},
	{"", "", "#80c654", "#54b881", "#4097de", "", "", "#4a7ee4", "#706ece", "#8f64b4", "", ""},
	{"", "", "#61c37d", "#43aeab", "", "", "", "", "#4a80ea", "#6c73d8", "", ""},
	{"", "#6dc694", "#62bad5", "#47a8dc", "", "", "", "", "#3d89fb", "#4a81f0", "#6579e1", ""},
	{"", "#6bc7a3", "#64b6f6", "", "", "", "", "", "", "#3886fb", "#4881f4", ""},
	{"#67b9f4", "#64b6f6", "", "", "", "", "", "", "", "", "#3883f9", "#3d85fc"},
}

// AgyRainbowLogoSVG returns a crisp, transparent 60x50 SVG rendering of the
// native `agy` 12x10 rainbow pixel-art 'A' icon (each cell on an exact 5x5 integer grid).
func AgyRainbowLogoSVG() []byte {
	const cell = 5
	var buf bytes.Buffer
	buf.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="60" height="50" viewBox="0 0 60 50" shape-rendering="crispEdges">`)
	for r, row := range agyPixelGrid {
		for c, hexColor := range row {
			if hexColor == "" {
				continue
			}
			fmt.Fprintf(&buf, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s"/>`, c*cell, r*cell, cell, cell, hexColor)
		}
	}
	buf.WriteString(`</svg>`)
	return buf.Bytes()
}

// LocalAgyDefaults holds non-sensitive defaults read from `~/.gemini/antigravity-cli/settings.json`.
type LocalAgyDefaults struct {
	FullModel  string
	ShortModel string
	Effort     string
	Mode       string
	Exists     bool
	HasModel   bool
	HasMode    bool
	ModTime    time.Time
}

// ReadLocalAgyDefaults reads the user's configured default model, reasoning
// level, and agent mode from `~/.gemini/antigravity-cli/settings.json`.
// When no explicit mode is stored in settings.json, native `agy` (>= 1.5.25)
// defaults to `"auto"` (edits & safe commands auto-approved).
func ReadLocalAgyDefaults(homeDir string) LocalAgyDefaults {
	out := LocalAgyDefaults{
		Mode: "auto",
	}
	if strings.TrimSpace(homeDir) == "" {
		h, err := os.UserHomeDir()
		if err == nil {
			homeDir = h
		}
	}
	if homeDir == "" {
		return out
	}

	settingsPath := filepath.Join(homeDir, ".gemini", "antigravity-cli", "settings.json")
	if info, statErr := os.Stat(settingsPath); statErr == nil {
		out.ModTime = info.ModTime()
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		return out
	}

	var doc struct {
		Model     string  `json:"model"`
		Effort    string  `json:"effort"`
		Mode      *string `json:"mode"`
		AgentMode *string `json:"agentMode"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}

	full := strings.TrimSpace(doc.Model)
	short, parsedEffort := splitModelAndEffortSuffix(full)
	effort := strings.ToLower(strings.TrimSpace(doc.Effort))
	if effort == "" {
		effort = parsedEffort
	}

	mode := "auto"
	hasMode := false
	// Native `agy` stores `"agentMode": ""` for standard `default` mode and omits
	// the key when using its built-in default (`"auto"` where available).
	if doc.AgentMode != nil {
		hasMode = true
		v := strings.ToLower(strings.TrimSpace(*doc.AgentMode))
		if v == "" {
			mode = "default"
		} else {
			mode = v
		}
	} else if doc.Mode != nil {
		hasMode = true
		v := strings.ToLower(strings.TrimSpace(*doc.Mode))
		if v == "" {
			mode = "default"
		} else {
			mode = v
		}
	}

	out.FullModel = full
	out.ShortModel = short
	out.Effort = effort
	out.Mode = mode
	out.Exists = true
	out.HasModel = short != ""
	out.HasMode = hasMode
	return out
}

// FormatNativeAgySettingsModel formats a base model display name and thinking
// level into the exact `"Model Name (Level)"` string stored by native `agy` in
// `~/.gemini/antigravity-cli/settings.json` (verified against `agy models`).
func FormatNativeAgySettingsModel(modelLabel, effortValue string) string {
	base, _ := splitModelAndEffortSuffix(strings.TrimSpace(modelLabel))
	if base == "" {
		return ""
	}
	lvl := strings.ToLower(strings.TrimSpace(effortValue))
	if lvl == "" {
		return base
	}
	var suffix string
	switch lvl {
	case "minimal":
		suffix = "Minimal"
	case "low":
		suffix = "Low"
	case "medium":
		suffix = "Medium"
	case "high":
		suffix = "High"
	case "xhigh", "extra":
		suffix = "XHigh"
	case "max":
		suffix = "Max"
	default:
		suffix = strings.ToUpper(lvl[:1]) + lvl[1:]
	}
	return base + " (" + suffix + ")"
}

// WriteLocalAgyModelDefault atomically updates the `"model"` field in
// `~/.gemini/antigravity-cli/settings.json` while preserving all other keys
// (such as `"trustedWorkspaces"`), keeping Tern `agy` and native `agy` in sync.
func WriteLocalAgyModelDefault(homeDir, modelLabel, effortValue string) error {
	formatted := FormatNativeAgySettingsModel(modelLabel, effortValue)
	if formatted == "" {
		return nil
	}
	return updateLocalAgySettings(homeDir, func(doc map[string]any) bool {
		if existing, ok := doc["model"].(string); ok && existing == formatted {
			return false
		}
		doc["model"] = formatted
		return true
	})
}

// WriteLocalAgyModeDefault atomically updates the `"agentMode"` field in
// `~/.gemini/antigravity-cli/settings.json` while preserving all other keys.
// Following native `agy` conventions, `"default"` is stored as `""` while
// `"auto"`, `"accept-edits"`, and `"plan"` are stored verbatim.
func WriteLocalAgyModeDefault(homeDir, modeValue string) error {
	norm := strings.ToLower(strings.TrimSpace(modeValue))
	if norm == "" {
		return nil
	}
	stored := norm
	if stored == "default" {
		stored = ""
	}
	return updateLocalAgySettings(homeDir, func(doc map[string]any) bool {
		_, hadLegacyMode := doc["mode"]
		existing, hasAgentMode := doc["agentMode"].(string)
		if hasAgentMode && existing == stored && !hadLegacyMode {
			return false
		}
		doc["agentMode"] = stored
		delete(doc, "mode")
		return true
	})
}

func updateLocalAgySettings(homeDir string, mutate func(doc map[string]any) bool) error {
	if strings.TrimSpace(homeDir) == "" {
		h, err := os.UserHomeDir()
		if err != nil || h == "" {
			return err
		}
		homeDir = h
	}

	settingsFileMu.Lock()
	defer settingsFileMu.Unlock()

	settingsPath := filepath.Join(homeDir, ".gemini", "antigravity-cli", "settings.json")
	doc := make(map[string]any)
	if raw, err := os.ReadFile(settingsPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if jsonErr := json.Unmarshal(raw, &doc); jsonErr != nil {
			// Never clobber a malformed user settings file.
			return jsonErr
		}
	}
	if !mutate(doc) {
		return nil
	}

	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		return err
	}
	tmpPath := settingsPath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, settingsPath)
}

func splitModelAndEffortSuffix(model string) (shortModel string, effort string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", ""
	}
	openIdx := strings.LastIndexByte(model, '(')
	if openIdx > 0 && strings.HasSuffix(model, ")") {
		inside := strings.ToLower(strings.TrimSpace(model[openIdx+1 : len(model)-1]))
		switch inside {
		case "minimal", "low", "medium", "high", "xhigh", "extra", "max":
			if inside == "extra" {
				inside = "xhigh"
			}
			return strings.TrimSpace(model[:openIdx]), inside
		}
	}
	return model, ""
}
