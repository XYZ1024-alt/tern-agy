// Package acp implements an Agent Client Protocol (ACP) stdio JSON-RPC 2.0
// client tailored to the native Google Antigravity CLI (`agy acp`) contract.
package acp

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ProtocolVersion is the ACP wire protocol version spoken by `agy acp`.
const ProtocolVersion = 1

// RPCError represents a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if len(e.Data) > 0 && string(e.Data) != "null" {
		return fmt.Sprintf("acp rpc error %d: %s (%s)", e.Code, e.Message, string(e.Data))
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// InitializeParams configures the initial ACP handshake.
type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientInfo         ClientInfo         `json:"clientInfo"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

// ClientInfo identifies this ACP host client.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ClientCapabilities declares host callbacks supported by tagy.
type ClientCapabilities struct {
	FS          FSCapabilities           `json:"fs"`
	Terminal    bool                     `json:"terminal"`
	Elicitation *ElicitationCapabilities `json:"elicitation,omitempty"`
	Meta        *ClientCapabilitiesMeta  `json:"_meta,omitempty"`
}

// ClientCapabilitiesMeta carries standard ACP `_meta` capability extensions
// expected by `agy acp` (`clientCapabilities._meta.elicitation.form`).
type ClientCapabilitiesMeta struct {
	Elicitation *ElicitationCapabilities `json:"elicitation,omitempty"`
}

// ElicitationCapabilityFlag serializes as `{}` when non-nil even with `omitempty`.
type ElicitationCapabilityFlag struct{}

// ElicitationCapabilities declares support for structured form (`ask_question`
// in `/teamwork` & `/grill-me`) and URL confirmation elicitations.
type ElicitationCapabilities struct {
	Form *ElicitationCapabilityFlag `json:"form,omitempty"`
	URL  *ElicitationCapabilityFlag `json:"url,omitempty"`
}

// FSCapabilities declares workspace text file read/write support.
type FSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

// InitializeResult is returned by `agy acp` from `initialize`.
type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentInfo         AgentInfo         `json:"agentInfo"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []AuthMethod      `json:"authMethods"`
}

// AgentInfo identifies the running ACP server version.
type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// AgentCapabilities captures negotiated server capabilities.
type AgentCapabilities struct {
	LoadSession        bool               `json:"loadSession"`
	PromptCapabilities PromptCapabilities `json:"promptCapabilities"`
}

// PromptCapabilities describes rich prompt blocks accepted by the agent.
type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

// AuthMethod describes a login flow supported by `agy`.
type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// SessionNewParams starts a fresh session in Cwd.
// Guardrail 1: Never include _meta.antigravity.systemPrompt overrides here.
type SessionNewParams struct {
	Cwd        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

// SessionOpenParams loads or resumes an existing session ID in Cwd.
type SessionOpenParams struct {
	SessionID  string `json:"sessionId"`
	Cwd        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

// SessionListParams queries saved sessions.
type SessionListParams struct {
	Cwd string `json:"cwd,omitempty"`
}

// SessionListResult contains stored sessions returned by `session/list`.
type SessionListResult struct {
	Sessions []SessionSummary `json:"sessions"`
}

// SessionSummary describes one saved conversation.
type SessionSummary struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title"`
	UpdatedAt string `json:"updatedAt"`
}

// SessionState is returned by `session/new`, `session/load`, and `session/resume`.
type SessionState struct {
	SessionID     string         `json:"sessionId"`
	Models        ModelsCatalog  `json:"models"`
	Modes         ModesCatalog   `json:"modes"`
	ConfigOptions []ConfigOption `json:"configOptions"`
	Meta          SessionMeta    `json:"_meta"`
}

// SessionMeta holds read-only provider metadata such as the user's account tier.
type SessionMeta struct {
	Antigravity struct {
		Tier struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"tier"`
	} `json:"antigravity"`
}

// ModelsCatalog lists combined model+effort entries reported by ACP.
type ModelsCatalog struct {
	CurrentModelID  string            `json:"currentModelId"`
	AvailableModels []ModelDescriptor `json:"availableModels"`
}

// ModelDescriptor is one entry in ModelsCatalog.
type ModelDescriptor struct {
	ModelID string `json:"modelId"`
	Name    string `json:"name"`
}

// ModesCatalog lists execution/permission modes reported by ACP.
type ModesCatalog struct {
	CurrentModeID  string           `json:"currentModeId"`
	AvailableModes []ModeDescriptor `json:"availableModes"`
}

// ModeDescriptor is one execution mode entry.
type ModeDescriptor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ConfigOption is a dynamic session configuration selector (`model`,
// `thought_level`, `mode`) returned in `configOptions`.
type ConfigOption struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Category     string         `json:"category"`
	Type         string         `json:"type"`
	CurrentValue string         `json:"currentValue"`
	Options      []ConfigChoice `json:"options"`
}

// ConfigChoice is one selectable value of a ConfigOption.
type ConfigChoice struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// CurrentLabel returns the human-readable name of CurrentValue, or CurrentValue itself.
func (o ConfigOption) CurrentLabel() string {
	for _, ch := range o.Options {
		if ch.Value == o.CurrentValue && ch.Name != "" {
			return ch.Name
		}
	}
	return o.CurrentValue
}

// FindConfig looks up a ConfigOption by exact ID first, then by Category.
func FindConfig(opts []ConfigOption, key string) (ConfigOption, bool) {
	for _, o := range opts {
		if strings.EqualFold(o.ID, key) {
			return o, true
		}
	}
	for _, o := range opts {
		if strings.EqualFold(o.Category, key) {
			return o, true
		}
	}
	return ConfigOption{}, false
}

// SetConfigOptionParams updates a session configuration option.
type SetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// SetConfigOptionResult contains the refreshed configOptions slice.
type SetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// PromptBlock is one content block in a `session/prompt` request.
type PromptBlock struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	Data     string            `json:"data,omitempty"`
	MimeType string            `json:"mimeType,omitempty"`
	Resource *EmbeddedResource `json:"resource,omitempty"`
}

// EmbeddedResource embeds a local workspace file into a prompt.
type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
}

// TextBlock constructs a plain text prompt block.
func TextBlock(text string) PromptBlock {
	return PromptBlock{Type: "text", Text: text}
}

// PromptParams sends a user turn on SessionID.
type PromptParams struct {
	SessionID string        `json:"sessionId"`
	Prompt    []PromptBlock `json:"prompt"`
}

// PromptResult concludes a `session/prompt` turn.
type PromptResult struct {
	StopReason string    `json:"stopReason"`
	Usage      TurnUsage `json:"usage"`
}

// TurnUsage holds token metrics reported at the end of a turn.
type TurnUsage struct {
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
	ThoughtTokens     int64 `json:"thoughtTokens"`
	TotalTokens       int64 `json:"totalTokens"`
}

// CancelParams interrupts an active turn on SessionID.
type CancelParams struct {
	SessionID string `json:"sessionId"`
}

// UpdateKind enumerates `session/update` variants emitted by `agy acp`.
type UpdateKind string

const (
	UpdateAgentMessageChunk UpdateKind = "agent_message_chunk"
	UpdateAgentThoughtChunk UpdateKind = "agent_thought_chunk"
	UpdateUserMessageChunk  UpdateKind = "user_message_chunk"
	UpdateToolCall          UpdateKind = "tool_call"
	UpdateToolCallUpdate    UpdateKind = "tool_call_update"
	UpdatePlan              UpdateKind = "plan"
	UpdateAvailableCommands UpdateKind = "available_commands_update"
	UpdateConfigOptions     UpdateKind = "config_option_update"
	UpdateCurrentMode       UpdateKind = "current_mode_update"
	UpdateSessionInfo       UpdateKind = "session_info_update"
	UpdateUsage             UpdateKind = "usage_update"
)

// SlashCommand describes an available slash command or skill reported by ACP.
type SlashCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Input       *struct {
		Hint string `json:"hint"`
	} `json:"input,omitempty"`
}

// PlanEntry is one item in a `plan` session update.
type PlanEntry struct {
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority,omitempty"`
}

// ToolLocation points to a file and optional 1-based line touched by a tool.
type ToolLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// TextPayload holds inner text or image content inside a tool or chunk block.
type TextPayload struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// ToolContent represents one output item in `tool_call` / `tool_call_update`.
type ToolContent struct {
	Type       string       `json:"type"` // "diff", "content", "terminal"
	Path       string       `json:"path,omitempty"`
	OldText    string       `json:"oldText,omitempty"`
	NewText    string       `json:"newText,omitempty"`
	Content    *TextPayload `json:"content,omitempty"`
	TerminalID string       `json:"terminalId,omitempty"`
}

// ToolCallPayload carries tool execution state in `tool_call` and `tool_call_update`.
type ToolCallPayload struct {
	SessionUpdate string          `json:"sessionUpdate"`
	ToolCallID    string          `json:"toolCallId"`
	Name          string          `json:"name"`
	Title         string          `json:"title"`
	Kind          string          `json:"kind"`   // "read", "edit", "execute", "search", "think", "other"
	Status        string          `json:"status"` // "pending", "in_progress", "completed", "failed", "cancelled"
	Args          map[string]any  `json:"args,omitempty"`
	Locations     []ToolLocation  `json:"locations,omitempty"`
	Content       []ToolContent   `json:"content,omitempty"`
	RawInput      json.RawMessage `json:"rawInput,omitempty"`
	RawOutput     json.RawMessage `json:"rawOutput,omitempty"`
}

// ExtractExitCode inspects RawOutput for an integer exit_code when present.
func (tc ToolCallPayload) ExtractExitCode() (int, bool) {
	if len(tc.RawOutput) == 0 {
		return 0, false
	}
	var out struct {
		ExitCode *int `json:"exit_code"`
	}
	if json.Unmarshal(tc.RawOutput, &out) == nil && out.ExitCode != nil {
		return *out.ExitCode, true
	}
	return 0, false
}

// ExtractOutputText concatenates text content blocks (falling back to RawOutput.output).
func (tc ToolCallPayload) ExtractOutputText() string {
	var parts []string
	for _, c := range tc.Content {
		if c.Type == "content" && c.Content != nil && c.Content.Text != "" {
			parts = append(parts, c.Content.Text)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if len(tc.RawOutput) > 0 {
		var out struct {
			Output string `json:"output"`
		}
		if json.Unmarshal(tc.RawOutput, &out) == nil && out.Output != "" {
			return out.Output
		}
	}
	return ""
}

// SessionUpdate is a parsed `session/update` notification from `agy acp`.
type SessionUpdate struct {
	SessionID         string
	Kind              UpdateKind
	Text              string
	ImageData         string
	ImageMime         string
	Title             string
	CurrentModeID     string
	UsedTokens        int64
	ContextSize       int64
	AvailableCommands []SlashCommand
	ConfigOptions     []ConfigOption
	Plan              []PlanEntry
	ToolCall          *ToolCallPayload
}

type wireUpdateBody struct {
	SessionUpdate     UpdateKind      `json:"sessionUpdate"`
	Content           json.RawMessage `json:"content,omitempty"`
	Title             string          `json:"title,omitempty"`
	CurrentModeID     string          `json:"currentModeId,omitempty"`
	Used              int64           `json:"used,omitempty"`
	Size              int64           `json:"size,omitempty"`
	AvailableCommands []SlashCommand  `json:"availableCommands,omitempty"`
	ConfigOptions     []ConfigOption  `json:"configOptions,omitempty"`
	Entries           []PlanEntry     `json:"entries,omitempty"`

	// Tool call fields decoded in the same single pass to avoid triple-unmarshaling large outputs.
	ToolCallID string          `json:"toolCallId,omitempty"`
	Name       string          `json:"name,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	Args       map[string]any  `json:"args,omitempty"`
	Locations  []ToolLocation  `json:"locations,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage `json:"rawOutput,omitempty"`
}

type wireSessionUpdateParams struct {
	SessionID string         `json:"sessionId"`
	Update    wireUpdateBody `json:"update"`
}

// ParseSessionUpdate decodes the wire `session/update` notification payload in a single pass.
func ParseSessionUpdate(params json.RawMessage) (SessionUpdate, error) {
	var env wireSessionUpdateParams
	if err := json.Unmarshal(params, &env); err != nil {
		return SessionUpdate{}, fmt.Errorf("decode session/update envelope: %w", err)
	}
	body := env.Update
	u := SessionUpdate{
		SessionID: env.SessionID,
		Kind:      body.SessionUpdate,
	}
	switch body.SessionUpdate {
	case UpdateAgentMessageChunk, UpdateAgentThoughtChunk, UpdateUserMessageChunk:
		if len(body.Content) > 0 && string(body.Content) != "null" {
			var payload TextPayload
			if err := json.Unmarshal(body.Content, &payload); err == nil {
				if strings.EqualFold(payload.Type, "image") && payload.Data != "" {
					u.ImageData = payload.Data
					u.ImageMime = payload.MimeType
				} else {
					u.Text = payload.Text
				}
			}
		}
	case UpdateToolCall, UpdateToolCallUpdate:
		tc := ToolCallPayload{
			SessionUpdate: string(body.SessionUpdate),
			ToolCallID:    body.ToolCallID,
			Name:          body.Name,
			Title:         body.Title,
			Kind:          body.Kind,
			Status:        body.Status,
			Args:          body.Args,
			Locations:     body.Locations,
			RawInput:      body.RawInput,
			RawOutput:     body.RawOutput,
		}
		if len(body.Content) > 0 && string(body.Content) != "null" {
			var tcContent []ToolContent
			if err := json.Unmarshal(body.Content, &tcContent); err != nil {
				return SessionUpdate{}, fmt.Errorf("decode tool_call content: %w", err)
			}
			tc.Content = tcContent
		}
		u.ToolCall = &tc
	case UpdatePlan:
		u.Plan = body.Entries
	case UpdateAvailableCommands:
		u.AvailableCommands = body.AvailableCommands
	case UpdateConfigOptions:
		u.ConfigOptions = body.ConfigOptions
	case UpdateCurrentMode:
		u.CurrentModeID = body.CurrentModeID
	case UpdateSessionInfo:
		u.Title = body.Title
	case UpdateUsage:
		u.UsedTokens = body.Used
		u.ContextSize = body.Size
	}
	return u, nil
}

// PermissionOption is one choice presented in `session/request_permission`.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // "allow_once", "allow_always", "reject_once", "reject_always"
}

// PermissionRequest is sent by `agy acp` when a tool call requires user approval.
type PermissionRequest struct {
	RequestID string             `json:"-"`
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallPayload    `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// SelectOptionID finds the matching optionId for an allow/deny intent.
func (r PermissionRequest) SelectOptionID(allow bool, always bool) string {
	if allow {
		if always {
			for _, o := range r.Options {
				if strings.Contains(o.Kind, "allow_always") {
					return o.OptionID
				}
			}
		}
		for _, o := range r.Options {
			if strings.Contains(o.Kind, "allow_once") {
				return o.OptionID
			}
		}
		for _, o := range r.Options {
			if strings.Contains(o.Kind, "allow") {
				return o.OptionID
			}
		}
	} else {
		for _, o := range r.Options {
			if strings.Contains(o.Kind, "reject_once") || strings.Contains(o.Kind, "reject") || strings.Contains(o.OptionID, "deny") {
				return o.OptionID
			}
		}
	}
	if len(r.Options) > 0 {
		if allow {
			return r.Options[0].OptionID
		}
		return r.Options[len(r.Options)-1].OptionID
	}
	if allow {
		return "allow"
	}
	return "deny"
}

// PermissionOutcome is returned inside `session/request_permission` result.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`            // "selected" or "cancelled"
	OptionID string `json:"optionId,omitempty"` // set when Outcome == "selected"
}

// ElicitationRequest represents a structured `elicitation/create` server request.
type ElicitationRequest struct {
	RequestID       string          `json:"-"`
	SessionID       string          `json:"sessionId,omitempty"`
	ToolCallID      string          `json:"toolCallId,omitempty"`
	ElicitationID   string          `json:"elicitationId,omitempty"`
	Mode            string          `json:"mode,omitempty"`
	Title           string          `json:"title,omitempty"`
	Message         string          `json:"message,omitempty"`
	URL             string          `json:"url,omitempty"`
	RequestedSchema json.RawMessage `json:"requestedSchema,omitempty"`
}

// ElicitationResponse answers an `elicitation/create` server request.
type ElicitationResponse struct {
	Action  string         `json:"action"` // "accept", "decline", or "cancel"
	Content map[string]any `json:"content,omitempty"`
}
