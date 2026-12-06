package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
)

const configCatalogSchemaVersion = 3

// ModelThoughtSpec describes the `thought_level` capability and valid choices
// supported by a specific `agy` model.
type ModelThoughtSpec struct {
	Supported    bool               `json:"supported"`
	DefaultValue string             `json:"defaultValue,omitempty"`
	Options      []acp.ConfigChoice `json:"options,omitempty"`
}

// ConfigCatalog owns the full session configuration catalog (`model`, `mode`,
// per-model `thought_level` options, last seen ACP `availableCommands`, and the
// user's explicit default preferences) so pickers and `/` completions work
// instantaneously in 0ms and default model selection stays rock-solid across restarts.
type ConfigCatalog struct {
	SchemaVersion   int                         `json:"schemaVersion"`
	PreferredModel  string                      `json:"preferredModel,omitempty"`
	PreferredEffort string                      `json:"preferredEffort,omitempty"`
	PreferredMode   string                      `json:"preferredMode,omitempty"`
	Options         []acp.ConfigOption          `json:"options"`
	ModelThoughts   map[string]ModelThoughtSpec `json:"modelThoughts"`
	Commands        []acp.SlashCommand          `json:"commands,omitempty"`
}

var canonicalThoughtOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func thoughtDisplayName(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra"
	case "max":
		return "Max"
	default:
		if value == "" {
			return ""
		}
		return strings.ToUpper(value[:1]) + value[1:]
	}
}

func standardThreeThoughts() []acp.ConfigChoice {
	return []acp.ConfigChoice{
		{Value: "low", Name: "Low"},
		{Value: "medium", Name: "Medium"},
		{Value: "high", Name: "High"},
	}
}

func extendedFourThoughts() []acp.ConfigChoice {
	return []acp.ConfigChoice{
		{Value: "low", Name: "Low"},
		{Value: "medium", Name: "Medium"},
		{Value: "high", Name: "High"},
		{Value: "xhigh", Name: "Extra"},
	}
}

// SeedConfigCatalog returns the exact built-in `agy` model, mode, and per-model
// thinking level specifications verified against `agy acp`.
func SeedConfigCatalog() ConfigCatalog {
	return ConfigCatalog{
		SchemaVersion: configCatalogSchemaVersion,
		Options: []acp.ConfigOption{
			{
				ID:           "model",
				Name:         "Model",
				Category:     "model",
				Type:         "select",
				CurrentValue: "gemini-4-hydrogen",
				Options: []acp.ConfigChoice{
					{Value: "gemini-4-neon", Name: "Gemini 4 Neon"},
					{Value: "gemini-4-carbon", Name: "Gemini 4 Carbon"},
					{Value: "gemini-4-hydrogen", Name: "Gemini 4 Hydrogen"},
					{Value: "gemini-pro-orchestrator-neon", Name: "Orchestrator (Neon)"},
					{Value: "gemini-pro-orchestrator", Name: "Orchestrator (Carbon)"},
					{Value: "gemini-pro-orchestrator-argon", Name: "Orchestrator (Argon)"},
					{Value: "claude-opus-5-5", Name: "Claude Opus 5.5"},
					{Value: "claude-sonnet-5-5", Name: "Claude Sonnet 5.5"},
				},
			},
			{
				ID:           "thought_level",
				Name:         "Thinking Level",
				Category:     "thought_level",
				Type:         "select",
				CurrentValue: "high",
				Options:      extendedFourThoughts(),
			},
			{
				ID:           "mode",
				Name:         "Mode",
				Category:     "mode",
				Type:         "select",
				CurrentValue: "auto",
				Options: []acp.ConfigChoice{
					{Value: "default", Name: "Default", Description: "Ask before edits and commands, per your permission settings."},
					{Value: "accept-edits", Name: "Accept edits", Description: "Approve file edits in the workspace without asking."},
					{Value: "auto", Name: "Auto", Description: "Approve edits and safe commands; ask before irreversible actions."},
					{Value: "plan", Name: "Plan", Description: "Plan carefully before executing a task."},
				},
			},
		},
		ModelThoughts: map[string]ModelThoughtSpec{
			"gemini-4-neon": {
				Supported:    true,
				DefaultValue: "high",
				Options:      extendedFourThoughts(),
			},
			"gemini-4-carbon": {
				Supported:    true,
				DefaultValue: "medium",
				Options:      standardThreeThoughts(),
			},
			"gemini-4-hydrogen": {
				Supported:    true,
				DefaultValue: "high",
				Options:      extendedFourThoughts(),
			},
			"gemini-pro-orchestrator-neon": {
				Supported: false,
			},
			"gemini-pro-orchestrator": {
				Supported: false,
			},
			"gemini-pro-orchestrator-argon": {
				Supported: false,
			},
			"claude-opus-5-5": {
				Supported:    true,
				DefaultValue: "medium",
				Options:      standardThreeThoughts(),
			},
			"claude-sonnet-5-5": {
				Supported:    true,
				DefaultValue: "medium",
				Options:      standardThreeThoughts(),
			},
		},
	}
}

// Clone returns a deep copy of ConfigCatalog safe for async persistence.
func (c ConfigCatalog) Clone() ConfigCatalog {
	out := ConfigCatalog{
		SchemaVersion:   c.SchemaVersion,
		PreferredModel:  c.PreferredModel,
		PreferredEffort: c.PreferredEffort,
		PreferredMode:   c.PreferredMode,
		Options:         cloneConfigOptions(c.Options),
		ModelThoughts:   make(map[string]ModelThoughtSpec, len(c.ModelThoughts)),
		Commands:        slices.Clone(c.Commands),
	}
	for k, v := range c.ModelThoughts {
		out.ModelThoughts[k] = ModelThoughtSpec{
			Supported:    v.Supported,
			DefaultValue: v.DefaultValue,
			Options:      slices.Clone(v.Options),
		}
	}
	return out
}

// ObserveAvailableCommands records the latest `available_commands_update` list from `agy acp`.
func (c *ConfigCatalog) ObserveAvailableCommands(cmds []acp.SlashCommand) {
	if len(cmds) == 0 {
		return
	}
	c.SchemaVersion = configCatalogSchemaVersion
	c.Commands = slices.Clone(cmds)
}

// ApplyModelSelection updates the active model in `c.Options` and immediately
// synchronizes `thought_level` choices and current value to match `agy acp`'s
// exact per-model behavior (hiding `thought_level` on models without thinking
// levels, and clamping `xhigh` -> `high` when switching to 3-tier models).
func (c *ConfigCatalog) ApplyModelSelection(modelValue, preferredEffort string) string {
	if c.ModelThoughts == nil {
		c.ModelThoughts = SeedConfigCatalog().ModelThoughts
	}
	for i := range c.Options {
		if c.Options[i].ID == "model" {
			c.Options[i].CurrentValue = modelValue
			break
		}
	}

	spec, known := c.ModelThoughts[modelValue]
	if !known {
		if tl, ok := acp.FindConfig(c.Options, "thought_level"); ok {
			if matched := matchChoiceValue(tl.Options, preferredEffort); matched != "" {
				c.setThoughtOption(matched, tl.Options)
				return matched
			}
			return tl.CurrentValue
		}
		return ""
	}

	if !spec.Supported || len(spec.Options) == 0 {
		c.removeThoughtOption()
		return ""
	}

	chosen := selectModelThoughtValue(spec, preferredEffort)
	c.setThoughtOption(chosen, spec.Options)
	return chosen
}

// ObserveSessionModels derives per-model `thought_level` support and defaults
// for every model at once from `session/new` or `session/load`'s `models.availableModels`.
func (c *ConfigCatalog) ObserveSessionModels(available []acp.ModelDescriptor) {
	if len(available) == 0 {
		return
	}
	modelOpt, ok := acp.FindConfig(c.Options, "model")
	if !ok || len(modelOpt.Options) == 0 {
		return
	}
	if c.ModelThoughts == nil {
		c.ModelThoughts = make(map[string]ModelThoughtSpec, len(modelOpt.Options))
	}

	exactModels := make(map[string]bool, len(modelOpt.Options))
	for _, ch := range modelOpt.Options {
		exactModels[ch.Value] = true
	}

	for _, ch := range modelOpt.Options {
		base := ch.Value
		sawExact := false
		defaultVal := ""
		var seenLevels []string

		for _, desc := range available {
			if desc.ModelID == base {
				sawExact = true
				continue
			}
			// Do not mistake another distinct base model (e.g. `gemini-pro-orchestrator-neon`
			// when inspecting `gemini-pro-orchestrator`) for a thinking level suffix.
			if exactModels[desc.ModelID] {
				continue
			}
			if !strings.HasPrefix(desc.ModelID, base+"-") {
				continue
			}
			lvl := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(desc.ModelID, base+"-")))
			if !isKnownThoughtSuffix(lvl, desc.Name) {
				continue
			}
			if defaultVal == "" {
				defaultVal = lvl
			}
			if !slices.Contains(seenLevels, lvl) {
				seenLevels = append(seenLevels, lvl)
			}
		}

		switch {
		case len(seenLevels) > 0:
			c.ModelThoughts[base] = ModelThoughtSpec{
				Supported:    true,
				DefaultValue: defaultVal,
				Options:      orderThoughtChoices(seenLevels),
			}
		case sawExact:
			c.ModelThoughts[base] = ModelThoughtSpec{
				Supported: false,
			}
		}
	}
}

// ObserveLiveConfigOptions updates `c.Options` and records the authoritative
// `thought_level` choices reported by `agy acp` for the currently active model.
func (c *ConfigCatalog) ObserveLiveConfigOptions(opts []acp.ConfigOption) {
	if len(opts) == 0 {
		return
	}
	c.SchemaVersion = configCatalogSchemaVersion
	c.Options = cloneConfigOptions(opts)
	if c.ModelThoughts == nil {
		c.ModelThoughts = make(map[string]ModelThoughtSpec)
	}

	modelOpt, hasModel := acp.FindConfig(opts, "model")
	if !hasModel || modelOpt.CurrentValue == "" {
		return
	}
	curModel := modelOpt.CurrentValue
	if tl, hasTL := acp.FindConfig(opts, "thought_level"); hasTL && len(tl.Options) > 0 {
		prev := c.ModelThoughts[curModel]
		defVal := prev.DefaultValue
		if defVal == "" || matchChoiceValue(tl.Options, defVal) == "" {
			defVal = tl.CurrentValue
		}
		c.ModelThoughts[curModel] = ModelThoughtSpec{
			Supported:    true,
			DefaultValue: defVal,
			Options:      slices.Clone(tl.Options),
		}
	} else {
		c.ModelThoughts[curModel] = ModelThoughtSpec{
			Supported: false,
		}
	}
}

func (c *ConfigCatalog) removeThoughtOption() {
	c.Options = slices.DeleteFunc(c.Options, func(opt acp.ConfigOption) bool {
		return strings.EqualFold(opt.ID, "thought_level") || strings.EqualFold(opt.Category, "thought_level")
	})
}

func (c *ConfigCatalog) setThoughtOption(current string, choices []acp.ConfigChoice) {
	tl := acp.ConfigOption{
		ID:           "thought_level",
		Name:         "Thinking Level",
		Category:     "thought_level",
		Type:         "select",
		CurrentValue: current,
		Options:      slices.Clone(choices),
	}
	for i := range c.Options {
		if strings.EqualFold(c.Options[i].ID, "thought_level") || strings.EqualFold(c.Options[i].Category, "thought_level") {
			c.Options[i] = tl
			return
		}
	}
	// Insert right after `model` so option ordering matches `agy acp` (`model`, `thought_level`, `mode`).
	for i := range c.Options {
		if strings.EqualFold(c.Options[i].ID, "model") {
			c.Options = slices.Insert(c.Options, i+1, tl)
			return
		}
	}
	c.Options = append(c.Options, tl)
}

func selectModelThoughtValue(spec ModelThoughtSpec, preferred string) string {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		if matched := matchChoiceValue(spec.Options, preferred); matched != "" {
			return matched
		}
		// Match `agy acp`: switching from `xhigh`/`max` to a model capped at `high`
		// clamps down to `high` rather than resetting to `medium`.
		switch strings.ToLower(preferred) {
		case "xhigh", "extra", "max":
			if hi := matchChoiceValue(spec.Options, "high"); hi != "" {
				return hi
			}
		}
	}
	if def := matchChoiceValue(spec.Options, spec.DefaultValue); def != "" {
		return def
	}
	if med := matchChoiceValue(spec.Options, "medium"); med != "" {
		return med
	}
	return spec.Options[0].Value
}

func matchChoiceValue(choices []acp.ConfigChoice, desired string) string {
	desired = strings.TrimSpace(desired)
	if desired == "" {
		return ""
	}
	for _, ch := range choices {
		if strings.EqualFold(ch.Value, desired) || strings.EqualFold(ch.Name, desired) {
			return ch.Value
		}
	}
	return ""
}

func isKnownThoughtSuffix(lvl, displayName string) bool {
	if slices.Contains(canonicalThoughtOrder, lvl) {
		return true
	}
	_, parsed := splitModelAndEffortSuffix(displayName)
	return parsed != "" && strings.EqualFold(parsed, lvl)
}

func orderThoughtChoices(levels []string) []acp.ConfigChoice {
	var out []acp.ConfigChoice
	for _, canonical := range canonicalThoughtOrder {
		if slices.Contains(levels, canonical) {
			out = append(out, acp.ConfigChoice{
				Value: canonical,
				Name:  thoughtDisplayName(canonical),
			})
		}
	}
	for _, lvl := range levels {
		if !slices.Contains(canonicalThoughtOrder, lvl) {
			out = append(out, acp.ConfigChoice{
				Value: lvl,
				Name:  thoughtDisplayName(lvl),
			})
		}
	}
	return out
}

func cloneConfigOptions(opts []acp.ConfigOption) []acp.ConfigOption {
	out := make([]acp.ConfigOption, len(opts))
	for i, o := range opts {
		out[i] = o
		out[i].Options = slices.Clone(o.Options)
	}
	return out
}

func configCatalogCachePathForHome(homeOverride string) string {
	if strings.TrimSpace(homeOverride) != "" {
		return filepath.Join(homeOverride, ".cache", "tern-agy", "config-catalog-v3.json")
	}
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "tern-agy", "config-catalog-v3.json")
}

func configCatalogCachePath() string {
	return configCatalogCachePathForHome("")
}

func legacyConfigCachePaths() []string {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return nil
	}
	return []string{
		filepath.Join(dir, "tern-agy", "config-options.json"),
		filepath.Join(dir, "tern-agy", "config-catalog-v2.json"),
	}
}

// LoadCachedOrSeedCatalog loads the persisted v3 per-model configuration catalog
// from disk (falling back to SeedConfigCatalog on first run) and removes any
// obsolete cache files.
func LoadCachedOrSeedCatalog() (catalog ConfigCatalog, modTime time.Time, fromDisk bool) {
	return LoadCachedOrSeedCatalogForHome("")
}

// LoadCachedOrSeedCatalogForHome loads the persisted v3 catalog using an optional
// homeOverride directory (used for hermetic unit tests; pass "" in production).
func LoadCachedOrSeedCatalogForHome(homeOverride string) (catalog ConfigCatalog, modTime time.Time, fromDisk bool) {
	if strings.TrimSpace(homeOverride) == "" {
		for _, old := range legacyConfigCachePaths() {
			_ = os.Remove(old)
		}
	}
	if p := configCatalogCachePathForHome(homeOverride); p != "" {
		var mtime time.Time
		if info, statErr := os.Stat(p); statErr == nil {
			mtime = info.ModTime()
		}
		if raw, err := os.ReadFile(p); err == nil {
			var cached ConfigCatalog
			if json.Unmarshal(raw, &cached) == nil && cached.SchemaVersion == configCatalogSchemaVersion && len(cached.Options) > 0 {
				// Backfill any newly seeded model specs missing from older sessions.
				seed := SeedConfigCatalog()
				if cached.ModelThoughts == nil {
					cached.ModelThoughts = seed.ModelThoughts
				} else {
					for k, v := range seed.ModelThoughts {
						if _, exists := cached.ModelThoughts[k]; !exists {
							cached.ModelThoughts[k] = v
						}
					}
				}
				return cached, mtime, true
			}
		}
	}
	return SeedConfigCatalog(), time.Time{}, false
}

// SaveCachedCatalog persists the v3 per-model configuration catalog to disk.
func SaveCachedCatalog(catalog ConfigCatalog) {
	SaveCachedCatalogForHome("", catalog)
}

// SaveCachedCatalogForHome persists the v3 catalog using an optional homeOverride.
func SaveCachedCatalogForHome(homeOverride string, catalog ConfigCatalog) {
	if len(catalog.Options) == 0 {
		return
	}
	p := configCatalogCachePathForHome(homeOverride)
	if p == "" {
		return
	}
	catalog.SchemaVersion = configCatalogSchemaVersion
	raw, err := json.Marshal(catalog)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}
