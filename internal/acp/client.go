package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

const (
	defaultClientName    = "tagy"
	defaultClientVersion = "0.1.0"
	maxStderrBytes       = 16 * 1024
	maxReadTextFileBytes = 16 * 1024 * 1024 // 16 MiB cap for fs/read_text_file
	pipeDrainGrace       = 150 * time.Millisecond
	closeWaitTimeout     = 500 * time.Millisecond
)

// Callbacks wires asynchronous server notifications and reverse requests to the UI layer.
type Callbacks struct {
	OnUpdate      func(SessionUpdate)
	OnPermission  func(ctx context.Context, req PermissionRequest) (PermissionOutcome, error)
	OnElicitation func(ctx context.Context, req ElicitationRequest) (ElicitationResponse, error)
	OnExit        func(err error)
}

// Config configures how `agy acp` is spawned or driven over IO streams.
// Guardrail 1: Never pass `--agent` overrides or custom system prompts.
type Config struct {
	// Binary overrides automatic lookup of `agy` when non-empty.
	Binary string
	// Cwd sets the working directory of the child process and bounds FS callbacks.
	Cwd string
	// AddDirs grants additional workspace directories via `--add-dir`.
	AddDirs []string
	// Sandbox passes `--sandbox` to `agy acp` when true.
	Sandbox bool
	// ClientName and ClientVersion identify this client in `initialize`.
	ClientName    string
	ClientVersion string
	// Callbacks receives streaming updates and reverse requests.
	Callbacks Callbacks
}

// Client manages one `agy acp` stdio session or pipe transport.
type Client struct {
	cfg     Config
	conn    *Conn
	cmd     *exec.Cmd
	stdoutR *os.File
	stderrR *os.File
	roots   []string
	stderr  *ringBuffer

	closing    atomic.Bool
	closeOnce  sync.Once
	closeErr   error
	procExited chan struct{}

	exitMu  sync.Mutex
	exitErr error
	exited  chan struct{}
}

// StartProcess spawns a native `agy acp` subprocess over dedicated stdio pipes.
// It strictly preserves native `agy` identity, OAuth keychain credentials,
// settings.json, MCP servers, and skills without any prompt/agent tampering,
// binds the process to a kill-on-close Job Object where supported, and ensures
// Close() never deadlocks even if grandchild helpers inherit stdio handles.
func StartProcess(ctx context.Context, cfg Config) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	bin := strings.TrimSpace(cfg.Binary)
	if bin == "" {
		found, err := pathutil.FindAgy()
		if err != nil {
			return nil, fmt.Errorf("locate agy executable: %w", err)
		}
		bin = found
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create agy stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("create agy stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("create agy stderr pipe: %w", err)
	}

	args := BuildACPArgs(cfg)
	cmd := pathutil.BackgroundCommand(bin, args...)
	if cfg.Cwd != "" {
		cmd.Dir = cfg.Cwd
	}
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, fmt.Errorf("start %s acp: %w", bin, err)
	}

	// Release child-side descriptors in the parent immediately so natural EOF
	// occurs when the child tree exits, and bind OS job cleanup.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	_ = pathutil.BindKillOnClose(cmd.Process)

	stderrBuf := &ringBuffer{limit: maxStderrBytes}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		sc := bufio.NewScanner(stderrR)
		sc.Buffer(make([]byte, 4096), 256*1024)
		for sc.Scan() {
			stderrBuf.WriteLine(sc.Text())
		}
	}()

	procExited := make(chan struct{})
	var procErrMu sync.Mutex
	var procExitErr error

	onEOF := func() error {
		select {
		case <-procExited:
			procErrMu.Lock()
			defer procErrMu.Unlock()
			return procExitErr
		case <-time.After(pipeDrainGrace * 2):
			return ErrClosed
		}
	}

	c := newClient(ctx, stdoutR, stdinW, cfg, stderrBuf, onEOF)
	c.cmd = cmd
	c.stdoutR = stdoutR
	c.stderrR = stderrR
	c.procExited = procExited

	go func() {
		rawWaitErr := cmd.Wait()

		// Allow trailing stderr diagnostics to flush, then forcibly close stderrR
		// so orphaned grandchild processes holding inherited handles cannot hang us.
		select {
		case <-stderrDone:
		case <-time.After(pipeDrainGrace):
			_ = stderrR.Close()
			<-stderrDone
		}

		var finalErr error
		if c.closing.Load() || rawWaitErr == nil {
			finalErr = ErrClosed
		} else {
			tail := strings.TrimSpace(stderrBuf.String())
			if tail != "" {
				finalErr = fmt.Errorf("agy acp exited (%w): %s", rawWaitErr, tail)
			} else {
				finalErr = fmt.Errorf("agy acp exited: %w", rawWaitErr)
			}
		}

		procErrMu.Lock()
		procExitErr = finalErr
		procErrMu.Unlock()
		close(procExited)

		c.conn.failWithError(finalErr)
		_ = c.conn.Close()

		// Ensure readLoop also unblocks promptly if an orphaned grandchild still holds stdoutW.
		select {
		case <-c.conn.Done():
		case <-time.After(pipeDrainGrace):
			_ = stdoutR.Close()
		}

		c.recordExit(finalErr)
	}()

	return c, nil
}

// NewClientOverIO attaches an ACP Client to arbitrary IO streams (used by unit tests).
func NewClientOverIO(ctx context.Context, r io.Reader, w io.WriteCloser, cfg Config) *Client {
	c := newClient(ctx, r, w, cfg, &ringBuffer{limit: maxStderrBytes}, nil)
	go func() {
		<-c.conn.Done()
		c.recordExit(c.conn.Err())
	}()
	return c
}

// BuildACPArgs constructs the exact CLI arguments for `agy acp`, enforcing Guardrail 1.
func BuildACPArgs(cfg Config) []string {
	args := []string{"acp"}
	for _, dir := range cfg.AddDirs {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			args = append(args, "--add-dir", trimmed)
		}
	}
	if cfg.Sandbox {
		args = append(args, "--sandbox")
	}
	return args
}

func newClient(ctx context.Context, r io.Reader, w io.WriteCloser, cfg Config, stderr *ringBuffer, onEOF func() error) *Client {
	if cfg.ClientName == "" {
		cfg.ClientName = defaultClientName
	}
	if cfg.ClientVersion == "" {
		cfg.ClientVersion = defaultClientVersion
	}
	var roots []string
	if cfg.Cwd != "" {
		roots = append(roots, pathutil.NormalizeACPPath(cfg.Cwd))
	}
	for _, d := range cfg.AddDirs {
		if norm := pathutil.NormalizeACPPath(d); norm != "" {
			roots = append(roots, norm)
		}
	}
	c := &Client{
		cfg:    cfg,
		roots:  roots,
		stderr: stderr,
		exited: make(chan struct{}),
	}
	c.conn = NewConn(ctx, r, w, c.handleServerRequest, c.handleNotification)
	if onEOF != nil {
		c.conn.setOnEOF(onEOF)
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-c.exited:
		}
	}()
	return c
}

func (c *Client) recordExit(err error) {
	c.exitMu.Lock()
	already := false
	select {
	case <-c.exited:
		already = true
	default:
		c.exitErr = err
		close(c.exited)
	}
	c.exitMu.Unlock()
	if !already && c.cfg.Callbacks.OnExit != nil {
		c.cfg.Callbacks.OnExit(err)
	}
}

// Done closes when the underlying process or stream terminates.
func (c *Client) Done() <-chan struct{} {
	return c.exited
}

// Err returns the termination error after Done closes.
func (c *Client) Err() error {
	c.exitMu.Lock()
	defer c.exitMu.Unlock()
	if c.exitErr != nil {
		return c.exitErr
	}
	return c.conn.Err()
}

// Stderr returns captured diagnostic lines from the `agy acp` subprocess.
func (c *Client) Stderr() string {
	return c.stderr.String()
}

// Close shuts down the ACP connection, closes stdio pipes, and terminates any
// child process without deadlocking on inherited grandchild handles.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		c.closeErr = c.conn.Close()
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		if c.stdoutR != nil {
			_ = c.stdoutR.Close()
		}
		if c.stderrR != nil {
			_ = c.stderrR.Close()
		}
		if c.cmd != nil {
			select {
			case <-c.exited:
			case <-time.After(closeWaitTimeout):
				c.recordExit(ErrClosed)
			}
		} else {
			c.recordExit(ErrClosed)
		}
	})
	return c.closeErr
}

// Initialize performs the ACP `initialize` handshake.
func (c *Client) Initialize(ctx context.Context) (*InitializeResult, error) {
	elicCaps := &ElicitationCapabilities{
		Form: &ElicitationCapabilityFlag{},
		URL:  &ElicitationCapabilityFlag{},
	}
	params := InitializeParams{
		ProtocolVersion: ProtocolVersion,
		ClientInfo: ClientInfo{
			Name:    c.cfg.ClientName,
			Version: c.cfg.ClientVersion,
		},
		ClientCapabilities: ClientCapabilities{
			FS: FSCapabilities{
				ReadTextFile:  true,
				WriteTextFile: true,
			},
			Terminal:    false,
			Elicitation: elicCaps,
			Meta: &ClientCapabilitiesMeta{
				Elicitation: elicCaps,
			},
		},
	}
	var res InitializeResult
	if err := c.conn.Call(ctx, "initialize", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// NewSession creates a fresh conversation in cwd without altering native prompts.
func (c *Client) NewSession(ctx context.Context, cwd string) (*SessionState, error) {
	c.AllowRoot(cwd)
	params := SessionNewParams{
		Cwd:        cwd,
		MCPServers: []any{},
	}
	var res SessionState
	if err := c.conn.Call(ctx, "session/new", params, &res); err != nil {
		return nil, err
	}
	c.FlushNotifications(ctx)
	return &res, nil
}

// ListSessions lists saved conversations reported by `agy acp`.
func (c *Client) ListSessions(ctx context.Context, cwd string) ([]SessionSummary, error) {
	var res SessionListResult
	if err := c.conn.Call(ctx, "session/list", SessionListParams{Cwd: cwd}, &res); err != nil {
		return nil, err
	}
	return res.Sessions, nil
}

// ResumeSession attaches to an existing session without replaying historical chunks.
func (c *Client) ResumeSession(ctx context.Context, sessionID, cwd string) (*SessionState, error) {
	c.AllowRoot(cwd)
	params := SessionOpenParams{
		SessionID:  sessionID,
		Cwd:        cwd,
		MCPServers: []any{},
	}
	var res SessionState
	if err := c.conn.Call(ctx, "session/resume", params, &res); err != nil {
		return nil, err
	}
	if res.SessionID == "" {
		res.SessionID = sessionID
	}
	c.FlushNotifications(ctx)
	return &res, nil
}

// LoadSession attaches to an existing session and replays its history through
// `session/update` notifications before returning SessionState.
func (c *Client) LoadSession(ctx context.Context, sessionID, cwd string) (*SessionState, error) {
	c.AllowRoot(cwd)
	params := SessionOpenParams{
		SessionID:  sessionID,
		Cwd:        cwd,
		MCPServers: []any{},
	}
	var res SessionState
	if err := c.conn.Call(ctx, "session/load", params, &res); err != nil {
		return nil, err
	}
	if res.SessionID == "" {
		res.SessionID = sessionID
	}
	c.FlushNotifications(ctx)
	return &res, nil
}

// ForkSession clones an existing session into a parallel branch session via `session/fork`.
func (c *Client) ForkSession(ctx context.Context, sessionID, cwd string) (*SessionState, error) {
	c.AllowRoot(cwd)
	params := SessionOpenParams{
		SessionID:  sessionID,
		Cwd:        cwd,
		MCPServers: []any{},
	}
	var res SessionState
	if err := c.conn.Call(ctx, "session/fork", params, &res); err != nil {
		return nil, err
	}
	c.FlushNotifications(ctx)
	return &res, nil
}

// Prompt sends a user turn and blocks until the turn finishes or is cancelled,
// flushing all preceding streaming `session/update` notifications before returning.
func (c *Client) Prompt(ctx context.Context, sessionID string, blocks []PromptBlock) (*PromptResult, error) {
	if len(blocks) == 0 {
		return nil, errors.New("acp: prompt blocks cannot be empty")
	}
	var res PromptResult
	if err := c.conn.Call(ctx, "session/prompt", PromptParams{
		SessionID: sessionID,
		Prompt:    blocks,
	}, &res); err != nil {
		return nil, err
	}
	c.FlushNotifications(ctx)
	return &res, nil
}

// Cancel sends a `session/cancel` notification to interrupt an active turn.
func (c *Client) Cancel(sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return c.conn.Notify("session/cancel", CancelParams{SessionID: sessionID})
}

// SetConfigOption updates `model`, `thought_level`, or `mode` for sessionID.
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID, value string) ([]ConfigOption, error) {
	var res SetConfigOptionResult
	if err := c.conn.Call(ctx, "session/set_config_option", SetConfigOptionParams{
		SessionID: sessionID,
		ConfigID:  configID,
		Value:     value,
	}, &res); err != nil {
		return nil, err
	}
	c.FlushNotifications(ctx)
	return res.ConfigOptions, nil
}

// FlushNotifications waits for previously queued `session/update` notifications
// to finish dispatching before returning.
func (c *Client) FlushNotifications(ctx context.Context) {
	if c == nil || c.conn == nil {
		return
	}
	c.conn.FlushNotifications(ctx)
}

// AllowRoot grants workspace filesystem access for an additional directory root.
func (c *Client) AllowRoot(cwd string) {
	norm := pathutil.NormalizeACPPath(cwd)
	if norm == "" {
		return
	}
	c.exitMu.Lock()
	defer c.exitMu.Unlock()
	for _, r := range c.roots {
		if pathutil.SameDir(r, norm) {
			return
		}
	}
	c.roots = append(c.roots, norm)
}

// resolveCanonicalPath resolves symlinks along p, walking up to the deepest
// existing ancestor when p (or intermediate directories) do not yet exist.
// This ensures both symlink-escape rejection and macOS /tmp -> /private/tmp parity.
func resolveCanonicalPath(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func (c *Client) isAllowedPath(target string) (string, error) {
	norm := pathutil.NormalizeACPPath(target)
	if norm == "" || !filepath.IsAbs(norm) {
		return "", fmt.Errorf("path must be absolute: %q", target)
	}
	c.exitMu.Lock()
	roots := append([]string(nil), c.roots...)
	c.exitMu.Unlock()
	if len(roots) == 0 {
		return "", errors.New("no workspace root registered")
	}
	canonTarget := resolveCanonicalPath(norm)
	for _, root := range roots {
		canonRoot := resolveCanonicalPath(root)
		if pathutil.SameDir(canonTarget, canonRoot) {
			return canonTarget, nil
		}
		prefix := canonRoot
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if runtime.GOOS == "windows" {
			if len(canonTarget) > len(prefix) && strings.EqualFold(canonTarget[:len(prefix)], prefix) {
				return canonTarget, nil
			}
		} else if strings.HasPrefix(canonTarget, prefix) {
			return canonTarget, nil
		}
	}
	return "", fmt.Errorf("path %q is outside workspace roots", target)
}

func (c *Client) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" || c.cfg.Callbacks.OnUpdate == nil {
		return
	}
	upd, err := ParseSessionUpdate(params)
	if err != nil {
		return
	}
	c.cfg.Callbacks.OnUpdate(upd)
}

func (c *Client) handleServerRequest(ctx context.Context, reqID string, method string, params json.RawMessage) (any, error) {
	switch method {
	case "session/request_permission":
		req, err := ParsePermissionRequest(reqID, params)
		if err != nil {
			return nil, &RPCError{Code: -32602, Message: "invalid permission params: " + err.Error()}
		}
		if c.cfg.Callbacks.OnPermission == nil {
			return map[string]any{
				"outcome": PermissionOutcome{Outcome: "cancelled"},
			}, nil
		}
		outcome, err := c.cfg.Callbacks.OnPermission(ctx, req)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return map[string]any{
					"outcome": PermissionOutcome{Outcome: "cancelled"},
				}, nil
			}
			return nil, err
		}
		return map[string]any{"outcome": outcome}, nil

	case "elicitation/create":
		req, err := ParseElicitationRequest(reqID, params)
		if err != nil {
			return nil, &RPCError{Code: -32602, Message: "invalid elicitation params: " + err.Error()}
		}
		if c.cfg.Callbacks.OnElicitation == nil {
			return ElicitationResponse{Action: "decline"}, nil
		}
		resp, err := c.cfg.Callbacks.OnElicitation(ctx, req)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return ElicitationResponse{Action: "cancel"}, nil
			}
			return nil, err
		}
		return resp, nil

	case "fs/read_text_file":
		var req struct {
			Path  string `json:"path"`
			Line  int    `json:"line,omitempty"`
			Limit int    `json:"limit,omitempty"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &RPCError{Code: -32602, Message: err.Error()}
		}
		safePath, err := c.isAllowedPath(req.Path)
		if err != nil {
			return nil, &RPCError{Code: -32001, Message: err.Error()}
		}
		data, err := readFileBounded(safePath, maxReadTextFileBytes)
		if err != nil {
			return nil, &RPCError{Code: -32000, Message: err.Error()}
		}
		content := string(data)
		if req.Line > 1 || req.Limit > 0 {
			content = sliceLines(content, req.Line, req.Limit)
		}
		return map[string]any{"content": content}, nil

	case "fs/write_text_file":
		var req struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &RPCError{Code: -32602, Message: err.Error()}
		}
		safePath, err := c.isAllowedPath(req.Path)
		if err != nil {
			return nil, &RPCError{Code: -32001, Message: err.Error()}
		}
		if err := os.MkdirAll(filepath.Dir(safePath), 0o755); err != nil {
			return nil, &RPCError{Code: -32000, Message: err.Error()}
		}
		if err := os.WriteFile(safePath, []byte(req.Content), 0o644); err != nil {
			return nil, &RPCError{Code: -32000, Message: err.Error()}
		}
		return map[string]any{}, nil

	default:
		return nil, &RPCError{Code: -32601, Message: "unsupported client method: " + method}
	}
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read non-regular file: %s", path)
	}
	if st.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds maximum read size (%d bytes): %s", maxBytes, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds maximum read size (%d bytes): %s", maxBytes, path)
	}
	return data, nil
}

func sliceLines(text string, startLine, limit int) string {
	lines := strings.Split(text, "\n")
	start := 0
	if startLine > 1 {
		start = min(startLine-1, len(lines))
	}
	end := len(lines)
	if limit > 0 {
		end = min(start+limit, len(lines))
	}
	return strings.Join(lines[start:end], "\n")
}

type ringBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (r *ringBuffer) WriteLine(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buf.Len() > 0 {
		r.buf.WriteByte('\n')
	}
	r.buf.WriteString(line)
	if r.limit > 0 && r.buf.Len() > r.limit {
		b := r.buf.Bytes()
		cut := b[len(b)-r.limit:]
		if idx := bytes.IndexByte(cut, '\n'); idx >= 0 && idx+1 < len(cut) {
			cut = cut[idx+1:]
		}
		var next bytes.Buffer
		next.Write(cut)
		r.buf = next
	}
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}
