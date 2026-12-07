package ui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/acp"
	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

const (
	frameCoalesceInterval = 16 * time.Millisecond
	maxEmbeddedFileBytes  = 128 * 1024
	maxImageAttachBytes   = 5 * 1024 * 1024
)

var defaultModeCycle = []string{"auto", "accept-edits", "plan", "default"}

// BackendStarter launches or attaches an ACP client. Defaults to acp.StartProcess.
type BackendStarter func(ctx context.Context, cfg acp.Config) (*acp.Client, error)

// Options configures an App instance.
type Options struct {
	Cwd             string
	HomeDir         string
	AddDirs         []string
	BrainRoots      []string
	Sandbox         bool
	SkipPermissions bool
	InitialModel    string
	InitialEffort   string
	InitialMode     string
	ResumeID        string
	ContinueLast    bool
	InitialPrompt   string
	Version         string
	AgyBinary       string
	Logger          *slog.Logger
	StartBackend    BackendStarter
	ReadClipboard   func(ctx context.Context, preferImage bool) (ClipboardPayload, error)
}

// ItemKind identifies an element inside a conversation turn.
type ItemKind int

const (
	ItemUser ItemKind = iota
	ItemThought
	ItemTool
	ItemSubagent
	ItemMessage
	ItemNotice
)

// DiffBlock holds structured diff hunks, unified diff fallback, and line counts for a tool call.
type DiffBlock struct {
	Path    string
	Unified string
	Hunks   []ui.Hunk
	Added   int
	Deleted int
}

// ToolEntry stores state for a rendered tool call or subagent invocation.
type ToolEntry struct {
	ID               string
	Name             string
	Title            string
	Kind             string
	Status           string // "pending", "in_progress", "completed", "failed", "cancelled", "ask"
	Target           string
	TargetKind       ui.TargetKind
	Command          string
	Output           string
	cleanOutputCache string
	cleanOutputFor   string
	diffSig          string
	ExitCode         *int
	Diffs            []DiffBlock
	QueuedAt         time.Time
	StartedAt        time.Time
	EndedAt          time.Time
	Approved         ui.Approval

	// Structured question summary captured for `ask_question` tool steps.
	IsQuestion      bool
	QuestionPrompts []string
	QuestionSummary []ui.Pair

	// Subagent / Swarm / Teamwork metadata extracted when Name is invoke_subagent / swarm / run_workflow.
	IsSubagent        bool
	SubagentRole      string
	SubagentType      string
	SubagentTask      string
	SubagentModel     string
	SubagentWorkspace string
	SubagentSessionID string
}

// TurnItem is one chronological block in the transcript.
type TurnItem struct {
	ID         string
	Kind       ItemKind
	Text       string
	Title      string
	Meta       string
	Tone       ui.Tone
	Streaming  bool
	StartedAt  time.Time
	EndedAt    time.Time
	Files      []string
	Images     []ImageAttachment
	Tool       *ToolEntry
	Structured []tern.Element
}

// TurnFooter summarizes token usage or errors at the end of an assistant turn.
type TurnFooter struct {
	Duration  time.Duration
	Usage     acp.TurnUsage
	Stopped   string
	Aborted   bool
	ErrorText string
}

// ConversationTurn groups a user prompt with everything the assistant produced for it.
type ConversationTurn struct {
	ID          string
	User        *TurnItem
	Items       []*TurnItem
	Footer      *TurnFooter
	cachedNodes []tern.Element
	cachedEpoch uint64
}

func (e *ToolEntry) setOutput(raw string) {
	if raw == e.Output && e.cleanOutputFor == raw {
		return
	}
	e.Output = raw
	trimmed := strings.TrimRight(raw, "\r\n")
	if trimmed == "" {
		e.cleanOutputCache = ""
	} else {
		e.cleanOutputCache = stripANSICodes(trimmed)
	}
	e.cleanOutputFor = raw
}

func (e *ToolEntry) cleanOutputText() string {
	trimmed := strings.TrimRight(e.Output, "\r\n")
	if trimmed == "" {
		return ""
	}
	if e.cleanOutputFor == e.Output {
		return e.cleanOutputCache
	}
	e.cleanOutputCache = stripANSICodes(trimmed)
	e.cleanOutputFor = e.Output
	return e.cleanOutputCache
}

type queuedPrompt struct {
	ID     string
	Text   string
	Images []ImageAttachment
}

type pendingPermission struct {
	Req     acp.PermissionRequest
	ReplyCh chan acp.PermissionOutcome
}

type usageBucketView struct {
	Name              string
	Detail            string
	RemainingFraction float64
}

type usageGroupView struct {
	Name        string
	Description string
	Buckets     []usageBucketView
}

type usageModalState struct {
	Open      bool
	Loading   bool
	Error     string
	Groups    []usageGroupView
	FetchedAt time.Time
}

type toastNotice struct {
	ID      int
	Tone    ui.Tone
	Message string
	Expires time.Time
}

// App owns the live UI state, lazy ACP session lifecycle, and TSP surface rendering.
type App struct {
	opts         Options
	logger       *slog.Logger
	startBackend BackendStarter

	ctx    context.Context
	cancel context.CancelFunc

	session *tern.Session
	surface *tern.Surface
	tty     *TTYWriter
	redraw  chan struct{}

	files WorkspaceFiles

	connectMu        sync.Mutex
	mu               sync.Mutex
	cwd              string
	hasDiskOptCache  bool
	gitBranch        string
	gitBranchChecked time.Time

	client       *acp.Client
	logoBlobID   string
	agentVer     string
	welcomeModel string
	tierName     string
	sessionID    string
	sessionName  string
	connState    string // "lazy", "starting", "ready", "error"
	connErr      string

	catalog     ConfigCatalog
	configOpts  []acp.ConfigOption
	commands    []acp.SlashCommand
	localSkills []LocalSkillSpec
	modelValue  string
	modelLabel  string
	effortValue string
	effortLabel string
	modeValue   string
	modeLabel   string

	usedTokens    int64
	contextWindow int64

	turns           []*ConversationTurn
	toolIndex       map[string]*TurnItem
	foldOverrides   map[string]bool
	viewCacheEpoch  uint64
	liveTimers      map[string]float64
	activeTimerPass map[string]bool
	plan            []acp.PlanEntry
	showPlan        bool
	expandAll       bool
	autoFold        bool
	replaying       bool
	creatingSession bool
	running         bool
	turnStart       time.Time
	seqCounter      int

	queue          []queuedPrompt
	pendingImages  []ImageAttachment
	blobCache      map[string]string
	localCmdCancel context.CancelFunc
	permQueue      []*pendingPermission
	elicQueue      []*elicitationSession

	composer             Composer
	completion           CompletionState
	picker               *PickerMenu
	showShortcuts        bool
	prefsModal           prefsModalState
	usageModal           usageModalState
	contextModal         contextModalState
	swarm                SwarmState
	artifacts            []SessionArtifact
	artifactsStamp       int64
	artifactSnap         artifactScanSnapshot
	artifactModal        artifactModalState
	parentStack          []parentSessionCrumb
	viewingSubagentLabel string
	pendingRevealID      string
	toasts               []toastNotice
	toastSeq             int
	lastCtrlC            time.Time
	lastNativeEdit       time.Time
	lastNativeSend       time.Time
	readClipboard        func(ctx context.Context, preferImage bool) (ClipboardPayload, error)
	lastAct              Activity
}

// NewApp creates a new chat frontend state machine.
func NewApp(parent context.Context, opts Options) *App {
	ctx, cancel := context.WithCancel(parent)
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(osDiscard{}, nil))
	}
	starter := opts.StartBackend
	if starter == nil {
		starter = acp.StartProcess
	}
	if opts.Version == "" {
		opts.Version = "0.1.0"
	}
	localDefaults := LocalAgyDefaults{Mode: "auto"}
	if opts.StartBackend == nil || opts.HomeDir != "" {
		localDefaults = ReadLocalAgyDefaults(opts.HomeDir)
	}
	initialVer := strings.TrimSpace(os.Getenv("TAGY_AGY_VERSION"))

	var catalog ConfigCatalog
	var fromDisk bool
	var initialSkills []LocalSkillSpec
	if opts.StartBackend == nil || opts.HomeDir != "" {
		catalog, _, fromDisk = LoadCachedOrSeedCatalogForHome(opts.HomeDir)
		initialSkills = DiscoverLocalSkills(opts.Cwd, opts.HomeDir)
	} else {
		catalog = SeedConfigCatalog()
		initialSkills = DiscoverLocalSkills(opts.Cwd, opts.Cwd)
	}

	modelVal, activeEffort, modeVal := applyAuthoritativeDefaults(opts, localDefaults, &catalog)

	displayModel := firstNonEmptyStr(modelVal, "Auto")
	welcomeModel := strings.TrimSpace(opts.InitialModel)
	if mOpt, ok := acp.FindConfig(catalog.Options, "model"); ok && mOpt.CurrentValue != "" {
		lbl := mOpt.CurrentLabel()
		short, _ := splitModelAndEffortSuffix(lbl)
		displayModel = firstNonEmptyStr(short, lbl, displayModel)
		if welcomeModel == "" {
			welcomeModel = FormatNativeAgySettingsModel(displayModel, activeEffort)
		}
	}
	if welcomeModel == "" {
		welcomeModel = firstNonEmptyStr(localDefaults.FullModel, displayModel)
	}

	a := &App{
		opts:            opts,
		logger:          logger,
		startBackend:    starter,
		readClipboard:   opts.ReadClipboard,
		ctx:             ctx,
		cancel:          cancel,
		redraw:          make(chan struct{}, 1),
		cwd:             opts.Cwd,
		hasDiskOptCache: fromDisk,
		agentVer:        initialVer,
		welcomeModel:    welcomeModel,
		connState:       "lazy",
		catalog:         catalog,
		configOpts:      catalog.Options,
		commands:        slices.Clone(catalog.Commands),
		localSkills:     initialSkills,
		modelValue:      modelVal,
		modelLabel:      displayModel,
		effortValue:     activeEffort,
		effortLabel:     strings.ToLower(activeEffort),
		modeValue:       modeVal,
		modeLabel:       prettyModeName(modeVal),
		toolIndex:       make(map[string]*TurnItem),
		foldOverrides:   make(map[string]bool),
		swarm:           newSwarmState(),
		autoFold:        true,
		lastAct:         Activity{State: "idle"},
	}
	go a.probeGitBranchAsync()
	return a
}

// applyAuthoritativeDefaults resolves the active default model, thinking level,
// and agent mode using `~/.gemini/antigravity-cli/settings.json` as the single
// source of truth whenever present (falling back to the cached catalog only when
// `settings.json` does not exist or omits `"model"`). This prevents background
// catalog cache rewrites from clobbering model/mode changes made in native `agy`.
func applyAuthoritativeDefaults(opts Options, localDefaults LocalAgyDefaults, catalog *ConfigCatalog) (modelVal, activeEffort, modeVal string) {
	var desiredModel, desiredEffort string
	switch {
	case strings.TrimSpace(opts.InitialModel) != "":
		desiredModel = strings.TrimSpace(opts.InitialModel)
		desiredEffort = firstNonEmptyStr(strings.TrimSpace(opts.InitialEffort), catalog.PreferredEffort, localDefaults.Effort)
	case localDefaults.HasModel:
		desiredModel = localDefaults.ShortModel
		desiredEffort = firstNonEmptyStr(strings.TrimSpace(opts.InitialEffort), localDefaults.Effort)
		if desiredEffort == "" && strings.EqualFold(resolveConfigChoice(catalog.Options, "model", localDefaults.ShortModel), catalog.PreferredModel) {
			desiredEffort = catalog.PreferredEffort
		}
	case catalog.PreferredModel != "":
		desiredModel = catalog.PreferredModel
		desiredEffort = firstNonEmptyStr(strings.TrimSpace(opts.InitialEffort), catalog.PreferredEffort, localDefaults.Effort)
	default:
		desiredModel = localDefaults.ShortModel
		desiredEffort = firstNonEmptyStr(strings.TrimSpace(opts.InitialEffort), localDefaults.Effort)
	}

	switch {
	case strings.TrimSpace(opts.InitialMode) != "":
		modeVal = strings.TrimSpace(opts.InitialMode)
	case localDefaults.Exists:
		// Native `agy` omits `"agentMode"` when set to `"auto"` and writes `""`
		// when set to `"default"`. Whenever `settings.json` exists, `localDefaults.Mode`
		// reflects the exact mode configured by the user.
		modeVal = firstNonEmptyStr(localDefaults.Mode, "auto")
	default:
		modeVal = firstNonEmptyStr(catalog.PreferredMode, localDefaults.Mode, "auto")
	}

	modelVal = desiredModel
	if matchedModel := resolveConfigChoice(catalog.Options, "model", desiredModel); matchedModel != "" {
		modelVal = matchedModel
	} else if modelVal == "" {
		if mOpt, ok := acp.FindConfig(catalog.Options, "model"); ok && mOpt.CurrentValue != "" {
			modelVal = mOpt.CurrentValue
		}
	}

	activeEffort = catalog.ApplyModelSelection(modelVal, desiredEffort)
	if matchedMode := resolveConfigChoice(catalog.Options, "mode", modeVal); matchedMode != "" {
		modeVal = matchedMode
		for i := range catalog.Options {
			if catalog.Options[i].ID == "mode" {
				catalog.Options[i].CurrentValue = modeVal
				break
			}
		}
	}

	if localDefaults.HasModel {
		catalog.PreferredModel = modelVal
		catalog.PreferredEffort = activeEffort
	}
	if localDefaults.Exists {
		catalog.PreferredMode = modeVal
	}
	return modelVal, activeEffort, modeVal
}

type osDiscard struct{}

func (osDiscard) Write(p []byte) (int, error) { return len(p), nil }

// RunTSP attaches App to an open Tern Session and drives the TSP event loop until exit.
func (a *App) RunTSP(s *tern.Session, tty *TTYWriter) error {
	a.session = s
	a.tty = tty

	title := "Antigravity · " + filepath.Base(a.cwd)
	if tty != nil {
		tty.SetTitle(title)
	}
	if blobID, blobErr := s.Blob(AgyRainbowLogoSVG(), "image/svg+xml"); blobErr == nil {
		a.mu.Lock()
		a.logoBlobID = blobID
		a.mu.Unlock()
	}

	// Open with `Chat: true` and `Role: "agent.chat"` so Tern activates its native
	// omp layout: seated centered floating composer over `omp.welcome`, shockwave
	// backdrop, and single native folder indicator (`div.sf-deco.sf-place`), while
	// our surface stylesheet hides `.sf-deco.sf-brand`.
	sf, err := s.Open(tern.SurfaceOptions{
		Mode:  tern.Inline,
		Title: title,
		Role:  "tagy.chat",
		Chat:  true,
		Font:  tern.FontSans,
	})
	if err != nil {
		return err
	}
	a.surface = sf
	_ = sf.Stylesheet("tagy", surfaceStylesheet)

	go a.renderLoop()
	go a.syncAllImageBlobs()
	// Pre-warm workspace file index and CLI version asynchronously without blocking startup.
	go func() {
		a.files.Match(a.cwd, "", nil)
	}()
	go a.probeAgyVersionIfEmpty()

	// Trigger initial paint immediately (instant <5ms startup!).
	a.requestRedraw()

	// Kick off resume/continue or initial prompt asynchronously if requested.
	if a.opts.ResumeID != "" || a.opts.ContinueLast || strings.TrimSpace(a.opts.InitialPrompt) != "" {
		go a.bootstrapInitialSession()
	}

	runErr := s.Run(a.ctx, func(in tern.Input) error {
		switch ev := in.(type) {
		case tern.Key:
			return a.HandleKey(ev)
		case *tern.Resize, *tern.Theme, *tern.Features:
			a.requestRedraw()
		case *tern.ErrorEvent:
			a.logger.Warn("tsp surface error", "msg", ev.Msg, "id", ev.ID, "sheet", ev.Sheet)
		}
		return nil
	})

	a.Shutdown()
	if errors.Is(runErr, tern.ErrStop) || errors.Is(runErr, context.Canceled) {
		return nil
	}
	return runErr
}

// Shutdown cancels running work, clears OSC 7501 status, and terminates `agy acp`.
func (a *App) Shutdown() {
	a.cancel()
	a.mu.Lock()
	cl := a.client
	a.client = nil
	a.drainBlockedRequestsLocked(true)
	a.mu.Unlock()

	if cl != nil {
		_ = cl.Close()
	}
	if a.tty != nil {
		a.tty.Clear()
	}
	if a.surface != nil && !a.surface.Closed() {
		_ = a.surface.Close()
	}
}

// SessionID returns the active conversation ID (if any) for exit resume hints.
func (a *App) SessionID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionID
}

// SnapshotView returns a thread-safe snapshot of the current 3-region TSP View.
func (a *App) SnapshotView() tern.View {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.BuildViewLocked()
}

func (a *App) requestRedraw() {
	select {
	case a.redraw <- struct{}{}:
	default:
	}
}

func (a *App) bumpViewCacheLocked() {
	a.viewCacheEpoch++
}

func (a *App) isComposerActiveLocked() bool {
	return len(a.permQueue) == 0 &&
		len(a.elicQueue) == 0 &&
		a.picker == nil &&
		!a.prefsModal.Open &&
		!a.usageModal.Open &&
		!a.contextModal.Open &&
		!a.showShortcuts &&
		!a.swarm.BoardOpen &&
		!a.artifactModal.Open
}

func (a *App) closeTransientPanelsLocked() {
	a.picker = nil
	a.prefsModal.Open = false
	a.usageModal.Open = false
	a.contextModal.Open = false
	a.showShortcuts = false
	a.completion.Close()
}

func (a *App) activeFocusTargetLocked() string {
	if a.artifactModal.Open {
		if a.artifactModal.Editing {
			return "__preserve__"
		}
		return ""
	}
	if a.swarm.BoardOpen {
		return ""
	}
	switch {
	case len(a.permQueue) > 0:
		return ""
	case len(a.elicQueue) > 0:
		return a.elicQueue[0].ActiveFocusTarget()
	case a.picker != nil:
		return "layer.picker"
	case a.prefsModal.Open, a.usageModal.Open, a.contextModal.Open, a.showShortcuts:
		return ""
	default:
		return "dock.wrap.composer.body.input"
	}
}

// FocusSyncForTest returns the active focus target ID for deterministic unit testing.
func (a *App) FocusSyncForTest() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activeFocusTargetLocked()
}

func (a *App) renderLoop() {
	lastFocusTarget := "__init__"
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			a.mu.Lock()
			pruned := a.pruneToastsLocked(time.Now())
			a.mu.Unlock()
			swarmChanged := a.pollSwarmUnlocked()
			artChanged := a.syncArtifactsUnlocked()
			if !pruned && !swarmChanged && !artChanged {
				continue
			}
		case <-a.redraw:
		}

		a.mu.Lock()
		view := a.BuildViewLocked()
		act := a.computeActivityLocked()
		isStreaming := a.running
		targetFocus := a.activeFocusTargetLocked()
		revealID := a.pendingRevealID
		a.pendingRevealID = ""
		a.mu.Unlock()

		if a.tty != nil {
			a.tty.Report("tagy", act)
		}
		if a.surface != nil {
			if err := a.surface.Render(view); err != nil && !errors.Is(err, tern.ErrClosed) {
				a.logger.Warn("render failed", "err", err)
			}
			if revealID != "" {
				_ = a.surface.Reveal(revealID, "nearest")
			}
			if targetFocus != "__preserve__" && targetFocus != lastFocusTarget {
				_ = a.surface.Focus(targetFocus)
				lastFocusTarget = targetFocus
			}
		}

		// Coalesce high-frequency streaming chunks without adding latency to idle UI input.
		if isStreaming {
			timer := time.NewTimer(frameCoalesceInterval)
			select {
			case <-a.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (a *App) probeAgyVersionIfEmpty() {
	a.mu.Lock()
	already := a.agentVer
	bin := a.opts.AgyBinary
	a.mu.Unlock()
	if already != "" {
		return
	}
	if bin == "" {
		found, err := pathutil.FindAgy()
		if err != nil {
			return
		}
		bin = found
	}
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer cancel()
	out, err := pathutil.RunHiddenOutput(ctx, "", bin, "--version")
	if err != nil {
		return
	}
	ver := strings.TrimSpace(firstLineOnly(string(out)))
	ver = strings.TrimPrefix(ver, "Antigravity CLI ")
	ver = strings.TrimPrefix(ver, "agy ")
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return
	}
	a.mu.Lock()
	if a.agentVer == "" {
		a.agentVer = ver
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	a.mu.Unlock()
}

func (a *App) bootstrapInitialSession() {
	if a.opts.ResumeID != "" {
		if err := a.ensureConnectedAndLoad(a.ctx, a.opts.ResumeID); err != nil {
			a.pushToast("error", "Resume failed: "+err.Error())
		}
	} else if a.opts.ContinueLast {
		if err := a.continueLatestSession(a.ctx); err != nil {
			a.pushToast("warning", err.Error())
		}
	}
	if initPrompt := strings.TrimSpace(a.opts.InitialPrompt); initPrompt != "" {
		a.SubmitPrompt(initPrompt)
	}
}

// ensureClient connects and initializes `agy acp` if not already running.
func (a *App) ensureClient(ctx context.Context) (*acp.Client, error) {
	a.mu.Lock()
	if a.client != nil {
		cl := a.client
		a.mu.Unlock()
		return cl, nil
	}
	a.mu.Unlock()

	a.connectMu.Lock()
	defer a.connectMu.Unlock()

	a.mu.Lock()
	if a.client != nil {
		cl := a.client
		a.mu.Unlock()
		return cl, nil
	}
	a.connState = "starting"
	a.connErr = ""
	a.mu.Unlock()
	a.requestRedraw()

	cl, err := a.startBackend(a.ctx, acp.Config{
		Binary:        a.opts.AgyBinary,
		Cwd:           a.cwd,
		AddDirs:       a.opts.AddDirs,
		Sandbox:       a.opts.Sandbox,
		ClientName:    "tagy",
		ClientVersion: a.opts.Version,
		Callbacks: acp.Callbacks{
			OnUpdate:      a.onSessionUpdate,
			OnPermission:  a.onPermissionRequest,
			OnElicitation: a.onElicitationRequest,
			OnExit:        a.onBackendExit,
		},
	})
	if err != nil {
		a.mu.Lock()
		a.connState = "error"
		a.connErr = err.Error()
		a.mu.Unlock()
		a.requestRedraw()
		return nil, err
	}

	initRes, err := cl.Initialize(ctx)
	if err != nil {
		_ = cl.Close()
		a.mu.Lock()
		a.connState = "error"
		a.connErr = err.Error()
		a.mu.Unlock()
		a.requestRedraw()
		return nil, err
	}

	a.mu.Lock()
	a.client = cl
	a.agentVer = initRes.AgentInfo.Version
	a.connState = "ready"
	a.connErr = ""
	a.mu.Unlock()
	a.requestRedraw()
	return cl, nil
}

// ensureSession guarantees both a live `agy acp` client and an active sessionId.
func (a *App) ensureSession(ctx context.Context) (*acp.Client, string, error) {
	cl, err := a.ensureClient(ctx)
	if err != nil {
		return nil, "", err
	}
	a.mu.Lock()
	sid := a.sessionID
	wantModel := a.modelValue
	wantEffort := a.effortValue
	wantMode := a.modeValue
	a.mu.Unlock()

	if sid != "" {
		return cl, sid, nil
	}

	a.mu.Lock()
	a.creatingSession = true
	a.mu.Unlock()

	st, err := cl.NewSession(ctx, a.cwd)
	if err != nil {
		a.mu.Lock()
		a.creatingSession = false
		a.mu.Unlock()
		return nil, "", err
	}

	a.mu.Lock()
	sid = st.SessionID
	a.sessionID = sid
	if st.Meta.Antigravity.Tier.Name != "" {
		a.tierName = st.Meta.Antigravity.Tier.Name
	}
	a.catalog.ObserveSessionModels(st.Models.AvailableModels)
	serverOpts := st.ConfigOptions
	if len(serverOpts) == 0 {
		serverOpts = cloneConfigOptions(a.configOpts)
	}
	a.mu.Unlock()

	serverOpts = a.syncSessionConfigOptions(ctx, cl, sid, serverOpts, st.Models.CurrentModelID, wantModel, wantEffort, wantMode)
	// Drain any stale `config_option_update` / `current_mode_update` frames queued
	// during `session/new` or earlier `SetConfigOption` calls while `creatingSession`
	// is still true so they cannot revert the synchronized mode back to `"default"`.
	cl.FlushNotifications(ctx)

	a.mu.Lock()
	a.creatingSession = false
	if len(serverOpts) > 0 {
		a.updateConfigOptionsLocked(serverOpts)
	}
	a.mu.Unlock()
	a.requestRedraw()

	return cl, sid, nil
}

func (a *App) syncSessionConfigOptions(ctx context.Context, cl *acp.Client, sid string, serverOpts []acp.ConfigOption, fallbackModelID, wantModel, wantEffort, wantMode string) []acp.ConfigOption {
	if cl == nil || sid == "" {
		return serverOpts
	}
	if strings.TrimSpace(wantModel) != "" {
		curModel := fallbackModelID
		if m, ok := acp.FindConfig(serverOpts, "model"); ok {
			curModel = m.CurrentValue
		}
		if targetModel := resolveConfigChoice(serverOpts, "model", wantModel); targetModel != "" && targetModel != curModel {
			if updated, setErr := cl.SetConfigOption(ctx, sid, "model", targetModel); setErr == nil && len(updated) > 0 {
				serverOpts = updated
			}
		}
		if tl, hasTL := acp.FindConfig(serverOpts, "thought_level"); hasTL && strings.TrimSpace(wantEffort) != "" {
			if targetEffort := resolveConfigChoice(serverOpts, "thought_level", wantEffort); targetEffort != "" && targetEffort != tl.CurrentValue {
				if updated, setErr := cl.SetConfigOption(ctx, sid, "thought_level", targetEffort); setErr == nil && len(updated) > 0 {
					serverOpts = updated
				}
			}
		}
	}
	wantMode = strings.TrimSpace(wantMode)
	if wantMode != "" {
		if md, hasMode := acp.FindConfig(serverOpts, "mode"); hasMode {
			if targetMode := resolveConfigChoice(serverOpts, "mode", wantMode); targetMode != "" && targetMode != md.CurrentValue {
				if updated, setErr := cl.SetConfigOption(ctx, sid, "mode", targetMode); setErr == nil && len(updated) > 0 {
					serverOpts = updated
				}
			}
		}
	}
	return serverOpts
}

func (a *App) syncSessionPreferencesOnState(ctx context.Context, cl *acp.Client, st *acp.SessionState, wantModel, wantEffort, wantMode string) {
	if cl == nil || st == nil || st.SessionID == "" {
		return
	}
	if len(st.ConfigOptions) > 0 {
		st.ConfigOptions = a.syncSessionConfigOptions(ctx, cl, st.SessionID, st.ConfigOptions, st.Models.CurrentModelID, wantModel, wantEffort, wantMode)
		if m, ok := acp.FindConfig(st.ConfigOptions, "model"); ok && m.CurrentValue != "" {
			st.Models.CurrentModelID = m.CurrentValue
		}
		if md, ok := acp.FindConfig(st.ConfigOptions, "mode"); ok && md.CurrentValue != "" {
			st.Modes.CurrentModeID = md.CurrentValue
		}
		return
	}
	wantMode = strings.TrimSpace(wantMode)
	if wantMode != "" && st.Modes.CurrentModeID != "" && !strings.EqualFold(st.Modes.CurrentModeID, wantMode) {
		if updated, setErr := cl.SetConfigOption(ctx, st.SessionID, "mode", wantMode); setErr == nil {
			if len(updated) > 0 {
				st.ConfigOptions = updated
			}
			st.Modes.CurrentModeID = wantMode
		}
	}
}

func resolveConfigChoice(opts []acp.ConfigOption, configID, desired string) string {
	desired = strings.TrimSpace(desired)
	if desired == "" {
		return ""
	}
	cfg, ok := acp.FindConfig(opts, configID)
	if !ok || len(cfg.Options) == 0 {
		return desired
	}
	for _, ch := range cfg.Options {
		if strings.EqualFold(ch.Value, desired) || strings.EqualFold(ch.Name, desired) {
			return ch.Value
		}
	}
	shortDesired, _ := splitModelAndEffortSuffix(desired)
	if shortDesired != "" && shortDesired != desired {
		for _, ch := range cfg.Options {
			if strings.EqualFold(ch.Value, shortDesired) || strings.EqualFold(ch.Name, shortDesired) {
				return ch.Value
			}
		}
	}
	return ""
}

func (a *App) applyConfigOption(ctx context.Context, cl *acp.Client, sid, configID, value string) error {
	opts, err := cl.SetConfigOption(ctx, sid, configID, value)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.updateConfigOptionsLocked(opts)
	a.mu.Unlock()
	a.requestRedraw()
	return nil
}

func (a *App) ensureConnectedAndLoad(ctx context.Context, targetSessionID string) error {
	cl, err := a.ensureClient(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	wantModel := a.catalog.PreferredModel
	wantEffort := a.catalog.PreferredEffort
	if wantModel == "" && strings.TrimSpace(a.opts.InitialModel) != "" {
		wantModel = a.modelValue
		wantEffort = a.effortValue
	}
	wantMode := a.modeValue
	a.turns = nil
	a.toolIndex = make(map[string]*TurnItem)
	a.liveTimers = nil
	a.plan = nil
	a.swarm.Reset()
	a.artifacts = nil
	a.artifactsStamp = 0
	a.artifactSnap = artifactScanSnapshot{}
	a.replaying = true
	a.creatingSession = true
	a.sessionID = targetSessionID
	a.mu.Unlock()
	a.requestRedraw()

	st, err := cl.LoadSession(ctx, targetSessionID, a.cwd)
	if err == nil && st != nil {
		// `agy acp` re-initializes loaded sessions with its backend default model
		// and `"default"` mode; re-apply the user's configured model, thinking level,
		// and execution mode so `--continue` and `/resume` never revert settings.json.
		a.syncSessionPreferencesOnState(ctx, cl, st, wantModel, wantEffort, wantMode)
	}
	cl.FlushNotifications(ctx)
	a.mu.Lock()
	a.replaying = false
	a.creatingSession = false
	if err == nil {
		a.applySessionStateLocked(st)
		a.finalizeReplayedTurnsLocked()
		a.swarm.SyncFromDisk(a.sessionID, a.opts.BrainRoots)
		a.syncArtifactsLocked()
	}
	a.mu.Unlock()
	a.requestRedraw()
	return err
}

func (a *App) continueLatestSession(ctx context.Context) error {
	cl, err := a.ensureClient(ctx)
	if err != nil {
		return err
	}
	list, err := cl.ListSessions(ctx, a.cwd)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errors.New("no saved conversations found; starting fresh")
	}
	chosen := ""
	for _, s := range list {
		if pathutil.SameDir(s.Cwd, a.cwd) {
			chosen = s.SessionID
			break
		}
	}
	if chosen == "" {
		chosen = list[0].SessionID
	}
	return a.ensureConnectedAndLoad(ctx, chosen)
}

func (a *App) applySessionStateLocked(st *acp.SessionState) {
	if st == nil {
		return
	}
	if st.SessionID != "" {
		a.sessionID = st.SessionID
	}
	if st.Meta.Antigravity.Tier.Name != "" {
		a.tierName = st.Meta.Antigravity.Tier.Name
	}
	if len(st.ConfigOptions) > 0 {
		a.catalog.ObserveLiveConfigOptions(st.ConfigOptions)
		a.catalog.ObserveSessionModels(st.Models.AvailableModels)
		a.syncStateFromCatalogLocked()
		a.persistCatalogLocked()
	} else {
		if st.Models.CurrentModelID != "" {
			a.modelValue = st.Models.CurrentModelID
			a.modelLabel = st.Models.CurrentModelID
		}
		if st.Modes.CurrentModeID != "" {
			a.modeValue = st.Modes.CurrentModeID
			a.modeLabel = prettyModeName(st.Modes.CurrentModeID)
		}
	}
}

func (a *App) updateConfigOptionsLocked(opts []acp.ConfigOption) {
	a.catalog.ObserveLiveConfigOptions(opts)
	a.syncStateFromCatalogLocked()
	a.persistCatalogLocked()
}

func (a *App) syncStateFromCatalogLocked() {
	opts := a.catalog.Options
	a.configOpts = opts
	a.hasDiskOptCache = true

	if m, ok := acp.FindConfig(opts, "model"); ok {
		a.modelValue = m.CurrentValue
		short, _ := splitModelAndEffortSuffix(m.CurrentLabel())
		a.modelLabel = firstNonEmptyStr(short, m.CurrentLabel())
		a.welcomeModel = m.CurrentLabel()
	}
	if eff, ok := acp.FindConfig(opts, "thought_level"); ok {
		a.effortValue = eff.CurrentValue
		a.effortLabel = strings.ToLower(eff.CurrentValue)
	} else {
		a.effortValue = ""
		a.effortLabel = ""
	}
	if md, ok := acp.FindConfig(opts, "mode"); ok {
		a.modeValue = md.CurrentValue
		a.modeLabel = md.CurrentLabel()
	}
}

func (a *App) persistCatalogLocked() {
	snapshot, ok := a.snapshotCatalogForPersistLocked()
	if !ok {
		return
	}
	homeOverride := a.opts.HomeDir
	go SaveCachedCatalogForHome(homeOverride, snapshot)
}

func (a *App) snapshotCatalogForPersistLocked() (ConfigCatalog, bool) {
	if a.opts.StartBackend != nil && a.opts.HomeDir == "" {
		return ConfigCatalog{}, false
	}
	return a.catalog.Clone(), true
}

func (a *App) recordUserPreferenceLocked(configID string) (snapshot ConfigCatalog, modelLbl, effVal, modeVal string, ok bool) {
	switch configID {
	case "mode":
		a.catalog.PreferredMode = a.modeValue
	case "model", "thought_level":
		a.catalog.PreferredModel = a.modelValue
		a.catalog.PreferredEffort = a.effortValue
	default:
		a.catalog.PreferredModel = a.modelValue
		a.catalog.PreferredEffort = a.effortValue
		a.catalog.PreferredMode = a.modeValue
	}
	snap, canPersist := a.snapshotCatalogForPersistLocked()
	return snap, a.modelLabel, a.effortValue, a.modeValue, canPersist
}

// SubmitPrompt handles user submission: slash commands execute immediately when
// local, prompts submitted during an active turn enter the queue, and idle
// prompts start a turn right away.
func (a *App) SubmitPrompt(raw string) {
	text := strings.TrimSpace(raw)
	a.mu.Lock()
	if text == "" && len(a.pendingImages) == 0 {
		a.mu.Unlock()
		return
	}
	if text != "" {
		a.composer.Remember(text)
	}
	if strings.HasPrefix(text, "/") && a.handleLocalSlashLocked(text) {
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	if strings.HasPrefix(text, "!") && len(strings.TrimSpace(text[1:])) > 0 && !a.running {
		a.mu.Unlock()
		go a.RunBangShellCommand(text)
		return
	}
	attachedImgs := slices.Clone(a.pendingImages)
	a.pendingImages = nil
	if a.running {
		a.seqCounter++
		a.queue = append(a.queue, queuedPrompt{
			ID:     fmt.Sprintf("q%d", a.seqCounter),
			Text:   text,
			Images: attachedImgs,
		})
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	turn := a.beginUserTurnLocked(text, attachedImgs)
	a.mu.Unlock()
	a.requestRedraw()

	go a.executeTurn(turn, text, attachedImgs)
}

func (a *App) beginUserTurnLocked(text string, extraImages []ImageAttachment) *ConversationTurn {
	a.seqCounter++
	id := fmt.Sprintf("t%d", a.seqCounter)
	mentions := ResolveAtMentions(a.cwd, text)
	var relFiles []string
	userImgs := slices.Clone(extraImages)
	var asyncBlobs []ImageAttachment

	for _, abs := range mentions {
		if mime := imageMimeTypeForExt(filepath.Ext(abs)); mime != "" {
			if data, err := os.ReadFile(abs); err == nil && len(data) <= maxImageAttachBytes {
				a.seqCounter++
				att := newImageAttachment(fmt.Sprintf("uimg_%d", a.seqCounter), abs, pathutil.DisplayPath(abs, a.cwd), mime, data)
				if a.blobCache != nil {
					att.BlobID = a.blobCache[abs]
				}
				userImgs = append(userImgs, att)
				if att.BlobID == "" {
					asyncBlobs = append(asyncBlobs, att)
				}
				continue
			}
		}
		relFiles = append(relFiles, pathutil.DisplayPath(abs, a.cwd))
	}

	turn := &ConversationTurn{
		ID: id,
		User: &TurnItem{
			ID:        id + "_u",
			Kind:      ItemUser,
			Text:      text,
			Files:     relFiles,
			Images:    userImgs,
			StartedAt: time.Now(),
		},
	}
	a.turns = append(a.turns, turn)
	a.running = true
	a.turnStart = time.Now()
	a.lastAct = Activity{State: "working"}

	for _, img := range asyncBlobs {
		p, m := img.Path, img.MimeType
		go a.ensureImageBlobAsync(p, m, nil)
	}
	return turn
}

func (a *App) executeTurn(turn *ConversationTurn, text string, extraImages []ImageAttachment) {
	startTime := time.Now()
	cl, sid, err := a.ensureSession(a.ctx)
	if err != nil {
		a.finishTurnLocked(turn, nil, err, time.Since(startTime))
		return
	}

	blocks := buildPromptBlocks(a.cwd, text, extraImages)
	res, err := cl.Prompt(a.ctx, sid, blocks)
	cl.FlushNotifications(a.ctx)
	a.finishTurnLocked(turn, res, err, time.Since(startTime))
	go a.probeGitBranchAsync()
}

func (a *App) finishTurnLocked(turn *ConversationTurn, res *acp.PromptResult, err error, took time.Duration) {
	a.mu.Lock()
	now := time.Now()
	for _, it := range turn.Items {
		if it.Streaming {
			it.Streaming = false
			if it.EndedAt.IsZero() {
				it.EndedAt = now
			}
		}
		if it.Tool != nil && (it.Tool.Status == "in_progress" || it.Tool.Status == "running" || it.Tool.Status == "pending") {
			if err != nil {
				it.Tool.Status = "cancelled"
			} else {
				it.Tool.Status = "completed"
			}
			if !it.Tool.StartedAt.IsZero() && it.Tool.EndedAt.IsZero() {
				it.Tool.EndedAt = now
			}
		}
	}

	footer := &TurnFooter{Duration: took}
	if res != nil {
		footer.Usage = res.Usage
		if res.StopReason == "cancelled" {
			footer.Aborted = true
		} else if res.StopReason != "" && res.StopReason != "end_turn" {
			footer.Stopped = res.StopReason
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			footer.Aborted = true
		} else {
			footer.ErrorText = err.Error()
		}
	}
	turn.Footer = footer
	a.running = false

	if footer.ErrorText != "" {
		a.lastAct = Activity{State: "error", Msg: footer.ErrorText, Bell: true}
	} else if footer.Aborted {
		a.lastAct = Activity{State: "idle"}
	} else {
		a.lastAct = Activity{State: "done"}
	}

	// Dequeue the next queued prompt automatically unless the turn aborted or errored!
	var nextTurn *ConversationTurn
	var nextItem *queuedPrompt
	if !footer.Aborted && footer.ErrorText == "" {
		nextTurn, nextItem = a.dequeueNextPromptLocked()
	}
	a.mu.Unlock()
	a.requestRedraw()

	if nextTurn != nil && nextItem != nil {
		go a.executeTurn(nextTurn, nextItem.Text, nextItem.Images)
	}
}

func (a *App) dequeueNextPromptLocked() (*ConversationTurn, *queuedPrompt) {
	for len(a.queue) > 0 {
		item := a.queue[0]
		a.queue = a.queue[1:]
		if item.Text != "" || len(item.Images) > 0 {
			turn := a.beginUserTurnLocked(item.Text, item.Images)
			return turn, &item
		}
	}
	return nil, nil
}

func buildPromptBlocks(cwd, text string, extraImages []ImageAttachment) []acp.PromptBlock {
	var blocks []acp.PromptBlock
	for _, att := range extraImages {
		if data, err := os.ReadFile(att.Path); err == nil && len(data) <= maxImageAttachBytes {
			mime := firstNonEmptyStr(att.MimeType, imageMimeTypeForExt(filepath.Ext(att.Path)), "image/png")
			blocks = append(blocks, acp.PromptBlock{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(data),
				MimeType: mime,
			})
		}
	}
	for _, abs := range ResolveAtMentions(cwd, text) {
		if mime := imageMimeTypeForExt(filepath.Ext(abs)); mime != "" {
			if data, err := os.ReadFile(abs); err == nil && len(data) <= maxImageAttachBytes {
				blocks = append(blocks, acp.PromptBlock{
					Type:     "image",
					Data:     base64.StdEncoding.EncodeToString(data),
					MimeType: mime,
				})
			}
			continue
		}
		if st, err := os.Stat(abs); err == nil && st.Size() <= maxEmbeddedFileBytes {
			if data, err := os.ReadFile(abs); err == nil {
				blocks = append(blocks, acp.PromptBlock{
					Type: "resource",
					Resource: &acp.EmbeddedResource{
						URI:  "file://" + filepath.ToSlash(abs),
						Text: string(data),
					},
				})
			}
		}
	}
	if strings.TrimSpace(text) != "" || len(blocks) == 0 {
		blocks = append(blocks, acp.TextBlock(text))
	}
	return blocks
}

// Interrupt cancels the currently running turn via `session/cancel`.
func (a *App) Interrupt() {
	a.mu.Lock()
	cl := a.client
	sid := a.sessionID
	running := a.running
	bangCancel := a.localCmdCancel
	a.drainBlockedRequestsLocked(true)
	a.mu.Unlock()

	if bangCancel != nil {
		bangCancel()
	}
	if running && cl != nil && sid != "" {
		_ = cl.Cancel(sid)
	}
	a.requestRedraw()
}

func (a *App) onSessionUpdate(upd acp.SessionUpdate) {
	a.mu.Lock()
	defer func() {
		a.mu.Unlock()
		a.requestRedraw()
	}()

	if a.sessionID != "" && upd.SessionID != "" && upd.SessionID != a.sessionID {
		return
	}

	now := time.Now()
	switch upd.Kind {
	case acp.UpdateAvailableCommands:
		a.commands = upd.AvailableCommands
		a.catalog.ObserveAvailableCommands(upd.AvailableCommands)
		a.persistCatalogLocked()
		if a.completion.Open() && a.completion.Kind == "command" {
			a.refreshCompletionLocked(false)
		}

	case acp.UpdateConfigOptions:
		if a.creatingSession {
			// Ignore transient default config pushes while `ensureSession` is still
			// applying the user's chosen model/effort/mode onto the new session.
			return
		}
		a.updateConfigOptionsLocked(upd.ConfigOptions)

	case acp.UpdateCurrentMode:
		if a.creatingSession {
			return
		}
		if upd.CurrentModeID != "" {
			a.modeValue = upd.CurrentModeID
			a.modeLabel = prettyModeName(upd.CurrentModeID)
			for i := range a.catalog.Options {
				if a.catalog.Options[i].ID == "mode" {
					a.catalog.Options[i].CurrentValue = upd.CurrentModeID
					break
				}
			}
			a.configOpts = a.catalog.Options
		}

	case acp.UpdateSessionInfo:
		if upd.Title != "" {
			a.sessionName = upd.Title
			if a.tty != nil {
				go a.tty.SetTitle("Antigravity · " + upd.Title)
			}
		}

	case acp.UpdateUsage:
		if upd.UsedTokens > 0 {
			a.usedTokens = upd.UsedTokens
		}
		if upd.ContextSize > 0 {
			a.contextWindow = upd.ContextSize
		}

	case acp.UpdatePlan:
		a.plan = upd.Plan

	case acp.UpdateUserMessageChunk:
		// Emitted during `session/load` history replay.
		if upd.Text == "" && upd.ImageData == "" {
			return
		}
		var targetUser *TurnItem
		if a.replaying && len(a.turns) > 0 {
			last := a.turns[len(a.turns)-1]
			if len(last.Items) == 0 && last.User != nil {
				targetUser = last.User
			}
		}
		if targetUser == nil {
			a.seqCounter++
			tid := fmt.Sprintf("t%d", a.seqCounter)
			targetUser = &TurnItem{
				ID:        tid + "_u",
				Kind:      ItemUser,
				StartedAt: now,
			}
			a.turns = append(a.turns, &ConversationTurn{
				ID:   tid,
				User: targetUser,
			})
		}
		if upd.Text != "" {
			targetUser.Text += upd.Text
		}
		if upd.ImageData != "" {
			if decoded, err := base64.StdEncoding.DecodeString(upd.ImageData); err == nil && len(decoded) > 0 && len(decoded) <= maxImageAttachBytes {
				mime := firstNonEmptyStr(upd.ImageMime, "image/png")
				if staged, _, sErr := stageClipboardFile("history", extForImageMime(mime), decoded); sErr == nil {
					a.seqCounter++
					att := newImageAttachment(
						fmt.Sprintf("himg_%d", a.seqCounter),
						staged,
						fmt.Sprintf("Image #%d", len(targetUser.Images)+1),
						mime,
						decoded,
					)
					if a.blobCache != nil {
						att.BlobID = a.blobCache[staged]
					}
					targetUser.Images = append(targetUser.Images, att)
					go a.ensureImageBlobAsync(staged, mime, decoded)
				}
			}
		}

	case acp.UpdateAgentThoughtChunk:
		if upd.Text == "" {
			return
		}
		turn := a.currentTurnLocked(now)
		if n := len(turn.Items); n > 0 && turn.Items[n-1].Kind == ItemThought && turn.Items[n-1].Streaming {
			turn.Items[n-1].Text += upd.Text
			return
		}
		a.closeStreamingItemsLocked(turn, now)
		a.seqCounter++
		var started time.Time
		if !a.replaying {
			started = now
		}
		turn.Items = append(turn.Items, &TurnItem{
			ID:        fmt.Sprintf("th%d", a.seqCounter),
			Kind:      ItemThought,
			Text:      upd.Text,
			Streaming: !a.replaying,
			StartedAt: started,
		})

	case acp.UpdateAgentMessageChunk:
		if upd.Text == "" {
			return
		}
		turn := a.currentTurnLocked(now)
		if n := len(turn.Items); n > 0 && turn.Items[n-1].Kind == ItemMessage && (turn.Items[n-1].Streaming || a.replaying) {
			turn.Items[n-1].Text += upd.Text
			return
		}
		a.closeStreamingItemsLocked(turn, now)
		a.seqCounter++
		turn.Items = append(turn.Items, &TurnItem{
			ID:        fmt.Sprintf("msg%d", a.seqCounter),
			Kind:      ItemMessage,
			Text:      upd.Text,
			Streaming: !a.replaying,
			StartedAt: now,
		})

	case acp.UpdateToolCall, acp.UpdateToolCallUpdate:
		if upd.ToolCall == nil {
			return
		}
		a.upsertToolCallLocked(*upd.ToolCall, now)
	}
}

func (a *App) currentTurnLocked(now time.Time) *ConversationTurn {
	if len(a.turns) == 0 {
		a.seqCounter++
		tid := fmt.Sprintf("t%d", a.seqCounter)
		t := &ConversationTurn{ID: tid}
		a.turns = append(a.turns, t)
	}
	return a.turns[len(a.turns)-1]
}

func (a *App) closeStreamingItemsLocked(turn *ConversationTurn, now time.Time) {
	for _, it := range turn.Items {
		if it.Streaming {
			it.Streaming = false
			if !a.replaying && !it.StartedAt.IsZero() && it.EndedAt.IsZero() {
				it.EndedAt = now
			}
		}
	}
}

func (a *App) finalizeReplayedTurnsLocked() {
	now := time.Now()
	for _, t := range a.turns {
		a.closeStreamingItemsLocked(t, now)
	}
}

func (a *App) upsertToolCallLocked(tc acp.ToolCallPayload, now time.Time) {
	turn := a.currentTurnLocked(now)
	a.closeStreamingItemsLocked(turn, now)

	id := tc.ToolCallID
	if id == "" {
		a.seqCounter++
		id = fmt.Sprintf("call_%d", a.seqCounter)
	}

	item, exists := a.toolIndex[id]
	if !exists {
		var queuedAt time.Time
		if !a.replaying {
			queuedAt = now
		}
		entry := &ToolEntry{
			ID:       id,
			QueuedAt: queuedAt,
		}
		item = &TurnItem{
			ID:        "tc_" + sanitizeKey(id),
			Kind:      ItemTool,
			Tool:      entry,
			StartedAt: queuedAt,
		}
		a.toolIndex[id] = item
		turn.Items = append(turn.Items, item)
	}

	e := item.Tool
	if tc.Name != "" {
		e.Name = tc.Name
	}
	if tc.Kind != "" {
		e.Kind = tc.Kind
	}
	if tc.Title != "" {
		e.Title = tc.Title
	}
	if tc.Status != "" {
		e.Status = tc.Status
		if !a.replaying {
			switch tc.Status {
			case "in_progress", "running":
				if e.StartedAt.IsZero() {
					e.StartedAt = now
					item.StartedAt = now
				}
			case "ask":
				e.StartedAt = time.Time{}
			case "completed", "done", "failed", "error", "cancelled":
				if e.EndedAt.IsZero() {
					if e.StartedAt.IsZero() && exists && !e.QueuedAt.IsZero() && tc.Status != "cancelled" {
						start := e.QueuedAt
						for _, prev := range turn.Items {
							if prev == item {
								break
							}
							if prev.Tool != nil && !prev.Tool.EndedAt.IsZero() && prev.Tool.EndedAt.After(start) && !prev.Tool.EndedAt.After(now) {
								start = prev.Tool.EndedAt
							}
						}
						e.StartedAt = start
						item.StartedAt = start
					}
					if !e.StartedAt.IsZero() {
						e.EndedAt = now
						item.EndedAt = now
					}
				}
			}
		}
	}

	populateToolPresentation(e, tc, a.cwd)
	if strings.EqualFold(e.Name, "swarm") {
		a.swarm.ObserveToolCall(tc.Args)
		a.swarm.SyncFromDisk(a.sessionID, a.opts.BrainRoots)
	}
	if e.IsSubagent {
		item.Kind = ItemSubagent
	}
	if !a.replaying {
		a.promoteLeadingPendingToolLocked(turn, now)
	}
}

// promoteLeadingPendingToolLocked starts the execution clock on the first active
// `"pending"` tool in `turn` when no earlier tool is running or waiting on user approval.
func (a *App) promoteLeadingPendingToolLocked(turn *ConversationTurn, now time.Time) {
	if turn == nil || len(a.permQueue) > 0 || len(a.elicQueue) > 0 {
		return
	}
	for _, it := range turn.Items {
		if it.Tool == nil {
			continue
		}
		switch it.Tool.Status {
		case "in_progress", "running", "ask":
			return
		case "pending", "":
			if it.Tool.StartedAt.IsZero() {
				it.Tool.StartedAt = now
				it.StartedAt = now
			}
			return
		}
	}
}

func populateToolPresentation(e *ToolEntry, tc acp.ToolCallPayload, cwd string) {
	lowerName := strings.ToLower(e.Name)
	switch lowerName {
	case "swarm":
		e.IsSubagent = true
		act, _ := stringArg(tc.Args, "action")
		nm, _ := stringArg(tc.Args, "name")
		ttl, _ := stringArg(tc.Args, "title")
		brief, _ := stringArg(tc.Args, "brief")
		if mdl, ok := stringArg(tc.Args, "model"); ok {
			e.SubagentModel = mdl
		}
		if ws, ok := stringArg(tc.Args, "workspace"); ok {
			e.SubagentWorkspace = ws
		}
		e.SubagentType = firstNonEmptyStr(act, "swarm")
		switch strings.ToLower(act) {
		case "title":
			e.SubagentRole = "Swarm"
			e.SubagentTask = "Named swarm: " + ttl
		case "add":
			targets := expandSwarmTargetNames(firstNonEmptyStr(nm, "worker"), tc.Args)
			e.SubagentRole = "@" + strings.Join(targets, ", @")
			e.SubagentTask = truncateSingleLine(brief, 100)
		case "kill":
			e.SubagentRole = "@" + firstNonEmptyStr(nm, "worker")
			e.SubagentTask = "Retired worker from swarm"
		case "model":
			e.SubagentRole = "@" + firstNonEmptyStr(nm, "worker")
			e.SubagentTask = "Switched model to " + e.SubagentModel
		default:
			e.SubagentRole = "Swarm"
			e.SubagentTask = firstNonEmptyStr(act, e.Title)
		}

	case "ask_question", "default_api:ask_question":
		e.IsQuestion = true
		e.QuestionPrompts = extractQuestionPromptsFromArgs(tc.Args)
		if len(e.QuestionPrompts) > 0 {
			e.Target = e.QuestionPrompts[0]
			e.TargetKind = ui.TargetText
		}

	case "invoke_subagent", "run_workflow":
		e.IsSubagent = true
		if role, ok := stringArg(tc.Args, "Role", "name", "Description"); ok {
			e.SubagentRole = role
		}
		if typ, ok := stringArg(tc.Args, "TypeName", "action"); ok {
			e.SubagentType = typ
		}
		if prompt, ok := stringArg(tc.Args, "Prompt", "brief", "title"); ok {
			e.SubagentTask = truncateSingleLine(prompt, 100)
		}
		if mdl, ok := stringArg(tc.Args, "Model", "model"); ok && !strings.EqualFold(mdl, "inherit") {
			e.SubagentModel = mdl
		}
		if ws, ok := stringArg(tc.Args, "Workspace", "workspace"); ok {
			e.SubagentWorkspace = ws
		}
		if sid := extractSubagentConversationID(tc.RawOutput); sid != "" {
			e.SubagentSessionID = sid
		}
	}

	if cmdStr, ok := stringArg(tc.Args, "CommandLine", "command"); ok && cmdStr != "" {
		e.Command = cmdStr
		e.Target = cmdStr
		e.TargetKind = ui.TargetCommand
	} else if len(tc.Locations) > 0 && tc.Locations[0].Path != "" {
		disp := pathutil.DisplayPath(tc.Locations[0].Path, cwd)
		if tc.Locations[0].Line > 0 {
			disp = fmt.Sprintf("%s:%d", disp, tc.Locations[0].Line)
		}
		e.Target = disp
		e.TargetKind = ui.TargetPath
	} else if pathArg, ok := stringArg(tc.Args, "Path", "TargetFile", "SearchPath", "DirectoryPath"); ok && pathArg != "" {
		e.Target = pathutil.DisplayPath(pathArg, cwd)
		e.TargetKind = ui.TargetPath
	} else if qArg, ok := stringArg(tc.Args, "Query", "query", "Pattern"); ok && qArg != "" {
		e.Target = qArg
		e.TargetKind = ui.TargetQuery
	} else if e.Title != "" && e.Target == "" {
		e.Target = e.Title
		e.TargetKind = ui.TargetText
	}

	if code, ok := tc.ExtractExitCode(); ok {
		e.ExitCode = &code
	}
	if out := tc.ExtractOutputText(); out != "" {
		e.setOutput(out)
	}

	hintLine := 0
	if len(tc.Locations) > 0 && tc.Locations[0].Line > 0 {
		hintLine = tc.Locations[0].Line
	}

	var sigBuilder strings.Builder
	hasDiffContent := false
	for _, c := range tc.Content {
		if c.Type == "diff" {
			hasDiffContent = true
			fmt.Fprintf(&sigBuilder, "%s:%d:%d:%d;", c.Path, hintLine, len(c.OldText), len(c.NewText))
			if len(c.NewText) > 0 {
				sigBuilder.WriteString(c.NewText[:min(64, len(c.NewText))])
			}
		}
	}
	if hasDiffContent {
		sig := sigBuilder.String()
		if sig != e.diffSig || len(e.Diffs) == 0 {
			var diffs []DiffBlock
			for _, c := range tc.Content {
				if c.Type == "diff" {
					disp := pathutil.DisplayPath(c.Path, cwd)
					diskText := readDiskSnippetSource(c.Path, cwd)
					baseLine := acp.ResolveSnippetBaseLine(diskText, c.OldText, c.NewText, hintLine)
					res := acp.ComputeDiff(disp, c.OldText, c.NewText, baseLine)
					if res.Unified != "" || len(res.Hunks) > 0 {
						uiHunks := make([]ui.Hunk, 0, len(res.Hunks))
						for _, hk := range res.Hunks {
							osLine := hk.OldStart
							nsLine := hk.NewStart
							uiHunks = append(uiHunks, ui.Hunk{
								OldStart: &osLine,
								NewStart: &nsLine,
								Lines:    hk.Lines,
							})
						}
						diffs = append(diffs, DiffBlock{
							Path:    disp,
							Unified: res.Unified,
							Hunks:   uiHunks,
							Added:   res.Added,
							Deleted: res.Deleted,
						})
					}
				}
			}
			if len(diffs) > 0 {
				e.Diffs = diffs
				e.diffSig = sig
			}
		}
	}
}

func (a *App) onPermissionRequest(ctx context.Context, req acp.PermissionRequest) (acp.PermissionOutcome, error) {
	if a.opts.SkipPermissions {
		return acp.PermissionOutcome{
			Outcome:  "selected",
			OptionID: req.SelectOptionID(true, false),
		}, nil
	}

	a.mu.Lock()
	if req.ToolCall.ToolCallID == "" {
		if req.RequestID != "" {
			req.ToolCall.ToolCallID = "perm_" + sanitizeKey(req.RequestID)
		} else {
			a.seqCounter++
			req.ToolCall.ToolCallID = fmt.Sprintf("perm_%d", a.seqCounter)
		}
	}
	p := &pendingPermission{
		Req:     req,
		ReplyCh: make(chan acp.PermissionOutcome, 1),
	}
	a.permQueue = append(a.permQueue, p)
	a.upsertToolCallLocked(req.ToolCall, time.Now())
	if it, ok := a.toolIndex[req.ToolCall.ToolCallID]; ok && it.Tool != nil {
		it.Tool.Status = "ask"
		it.Tool.StartedAt = time.Time{}
		if len(a.turns) > 0 {
			lastTurn := a.turns[len(a.turns)-1]
			a.pendingRevealID = fmt.Sprintf("main.%s_r.%s", lastTurn.ID, it.ID)
		}
	}
	a.bumpViewCacheLocked()
	a.mu.Unlock()
	a.requestRedraw()

	select {
	case out := <-p.ReplyCh:
		return out, nil
	case <-ctx.Done():
		a.removePendingPermission(p)
		return acp.PermissionOutcome{Outcome: "cancelled"}, ctx.Err()
	}
}

func (a *App) removePendingPermission(target *pendingPermission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if idx := slices.Index(a.permQueue, target); idx >= 0 {
		a.permQueue = slices.Delete(a.permQueue, idx, idx+1)
	}
}

func (a *App) resolvePermissionLocked(allow bool, always bool, cancelTurn bool) {
	if len(a.permQueue) == 0 {
		return
	}
	front := a.permQueue[0]
	a.permQueue = a.permQueue[1:]

	var outcome acp.PermissionOutcome
	var badge ui.Approval
	if cancelTurn {
		outcome = acp.PermissionOutcome{Outcome: "cancelled"}
		badge = ui.Denied
	} else {
		outcome = acp.PermissionOutcome{
			Outcome:  "selected",
			OptionID: front.Req.SelectOptionID(allow, always),
		}
		switch {
		case !allow:
			badge = ui.Denied
		case always:
			badge = ui.ApprovedAlways
		default:
			badge = ui.ApprovedOnce
		}
	}

	if tcID := front.Req.ToolCall.ToolCallID; tcID != "" {
		if it, ok := a.toolIndex[tcID]; ok && it.Tool != nil {
			it.Tool.Approved = badge
			if allow && !cancelTurn {
				now := time.Now()
				it.Tool.Status = "in_progress"
				it.Tool.StartedAt = now
				it.StartedAt = now
			} else {
				it.Tool.Status = "cancelled"
				it.Tool.StartedAt = time.Time{}
				it.Tool.EndedAt = time.Time{}
			}
		}
	}

	select {
	case front.ReplyCh <- outcome:
	default:
	}
	a.bumpViewCacheLocked()
}

func (a *App) onElicitationRequest(ctx context.Context, req acp.ElicitationRequest) (acp.ElicitationResponse, error) {
	el := newElicitationSession(req)
	a.mu.Lock()
	a.elicQueue = append(a.elicQueue, el)
	a.mu.Unlock()
	a.requestRedraw()

	select {
	case resp := <-el.ReplyCh:
		return resp, nil
	case <-ctx.Done():
		a.mu.Lock()
		if idx := slices.Index(a.elicQueue, el); idx >= 0 {
			a.elicQueue = slices.Delete(a.elicQueue, idx, idx+1)
		}
		a.mu.Unlock()
		return acp.ElicitationResponse{Action: "cancel"}, ctx.Err()
	}
}

func (a *App) resolveElicitationLocked(accept bool) {
	if len(a.elicQueue) == 0 {
		return
	}
	front := a.elicQueue[0]
	a.elicQueue = a.elicQueue[1:]
	resp := acp.ElicitationResponse{Action: "decline"}
	if accept {
		resp = acp.ElicitationResponse{
			Action:  "accept",
			Content: front.BuildAcceptContent(),
		}
		a.attachElicitationSummaryLocked(front)
	}
	select {
	case front.ReplyCh <- resp:
	default:
	}
}

func (a *App) attachElicitationSummaryLocked(es *elicitationSession) {
	pairs := es.SummaryPairs()
	if len(pairs) == 0 {
		return
	}
	if tcID := es.Req.ToolCallID; tcID != "" {
		if it, ok := a.toolIndex[tcID]; ok && it.Tool != nil {
			it.Tool.QuestionSummary = pairs
			return
		}
	}
	if len(a.turns) == 0 {
		return
	}
	last := a.turns[len(a.turns)-1]
	for i := len(last.Items) - 1; i >= 0; i-- {
		it := last.Items[i]
		if it.Tool != nil && it.Tool.IsQuestion {
			it.Tool.QuestionSummary = pairs
			return
		}
	}
}

func (a *App) onBackendExit(err error) {
	a.mu.Lock()
	a.client = nil
	a.sessionID = ""
	a.drainBlockedRequestsLocked(true)
	if err != nil && !errors.Is(err, acp.ErrClosed) && !errors.Is(err, context.Canceled) {
		a.connState = "error"
		a.connErr = err.Error()
		a.enqueueToastLocked(ui.ToneError, "agy acp exited: "+truncateSingleLine(err.Error(), 90))
	} else {
		a.connState = "lazy"
		a.connErr = ""
	}
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) drainBlockedRequestsLocked(cancelled bool) {
	for _, p := range a.permQueue {
		select {
		case p.ReplyCh <- acp.PermissionOutcome{Outcome: "cancelled"}:
		default:
		}
	}
	a.permQueue = nil
	for _, el := range a.elicQueue {
		act := "decline"
		if cancelled {
			act = "cancel"
		}
		select {
		case el.ReplyCh <- acp.ElicitationResponse{Action: act}:
		default:
		}
	}
	a.elicQueue = nil
}

// HandleKey routes keyboard input across full-screen overlays, inline Dock
// panels (permissions, elicitation, pickers, settings, quota, context, help),
// caret completions, and the multi-line composer.
func (a *App) HandleKey(k tern.Key) error {
	a.mu.Lock()
	defer func() {
		a.mu.Unlock()
		a.requestRedraw()
	}()

	// 1. Full-screen `/swarm board` (`Alt+S`) 3-pane live board.
	if a.swarm.BoardOpen {
		a.handleSwarmBoardKeyLocked(k)
		return nil
	}

	// 2. Full-screen Artifact Review sheet (`/artifact`, `Ctrl+R`).
	if a.artifactModal.Open {
		a.handleArtifactModalKeyLocked(k)
		return nil
	}

	// 3. Inline Dock permission confirmation panel (`y` approve, `n` deny, `a` always, `esc` cancel).
	if len(a.permQueue) > 0 {
		switch {
		case k.Is("y"), k.Is("enter"), k.Is("1"):
			a.resolvePermissionLocked(true, false, false)
		case k.Is("a"), k.Is("2"):
			a.resolvePermissionLocked(true, true, false)
		case k.Is("n"), k.Is("3"):
			a.resolvePermissionLocked(false, false, false)
		case k.Is("escape"):
			a.resolvePermissionLocked(false, false, true)
		case k.Is("ctrl+c"):
			go a.Interrupt()
		}
		return nil
	}

	// 4. Inline Dock structured elicitation / questionnaire panel (`/teamwork` & `/grill-me` interviews).
	if len(a.elicQueue) > 0 {
		if k.Is("ctrl+c") {
			go a.Interrupt()
			return nil
		}
		if k.Is("ctrl+v") || k.Is("meta+v") {
			if txt := a.ReadClipboardText(); txt != "" {
				k = tern.Key{Name: "paste", Text: txt}
			}
		}
		front := a.elicQueue[0]
		if done, accept := front.HandleKey(k); done {
			a.resolveElicitationLocked(accept)
		}
		return nil
	}

	// 5. Inline Dock searchable Picker (`/model`, `/effort`, `/mode`, `/skills`, `/agents`, `/resume`).
	if a.picker != nil {
		if k.Is("ctrl+v") || k.Is("meta+v") {
			if txt := a.ReadClipboardText(); txt != "" {
				k = tern.Key{Name: "paste", Text: txt}
			}
		}
		closeMenu, onPick := a.picker.HandleKey(k)
		if closeMenu {
			a.picker = nil
		}
		if onPick != nil {
			go onPick()
		}
		return nil
	}

	// 6. Inline Dock settings panel (`/config`).
	if a.prefsModal.Open {
		a.handlePrefsModalKeyLocked(k)
		return nil
	}

	// 7. Inline Dock account quota panel (`/usage`: `r` refreshes, `esc`/`q` closes).
	if a.usageModal.Open {
		switch {
		case k.Is("escape"), k.Is("q"):
			a.usageModal.Open = false
		case k.Is("r") && !a.usageModal.Loading:
			go a.RefreshAccountUsage(true)
		}
		return nil
	}

	// 8. Inline Dock Context Window inspector (`/context`).
	if a.contextModal.Open {
		a.handleContextModalKeyLocked(k)
		return nil
	}

	// 9. Inline Dock shortcuts help panel (`?` when composer is empty, or `/help`).
	if a.showShortcuts {
		if k.Is("escape") || k.Is("q") || k.Text == "?" {
			a.showShortcuts = false
		}
		return nil
	}

	// 5. Global Ctrl+C / Ctrl+D exit & interrupt handling.
	empty := a.composer.Empty()
	switch {
	case k.Is("ctrl+c"):
		switch {
		case !empty:
			a.composer.Reset()
			a.completion.Close()
		case time.Since(a.lastCtrlC) < 2*time.Second:
			return tern.ErrStop
		case a.running:
			a.lastCtrlC = time.Now()
			go a.Interrupt()
		default:
			a.lastCtrlC = time.Now()
			a.enqueueToastLocked(ui.ToneInfo, "Press Ctrl+C again to exit")
		}
		return nil
	case k.Is("ctrl+d") && empty:
		return tern.ErrStop
	case k.Is("alt+s"):
		a.closeTransientPanelsLocked()
		a.swarm.SyncFromDisk(a.sessionID, a.opts.BrainRoots)
		a.swarm.BoardOpen = !a.swarm.BoardOpen
		return nil
	case k.Is("alt+x"):
		if a.swarm.Active {
			a.swarm.Hidden = !a.swarm.Hidden
			if a.swarm.Hidden {
				a.swarm.WorkersExpanded = false
			}
		}
		return nil
	case k.Is("alt+b") && len(a.parentStack) > 0:
		go a.ReturnToParentSession()
		return nil
	case k.Is("ctrl+v"), k.Is("meta+v"):
		go a.HandleClipboardPaste(false)
		return nil
	case k.Is("alt+v"):
		go a.HandleClipboardPaste(true)
		return nil
	case k.Is("ctrl+r"):
		go a.OpenArtifactViewer()
		return nil
	case k.Is("ctrl+o"):
		a.expandAll = !a.expandAll
		clear(a.foldOverrides)
		a.bumpViewCacheLocked()
		return nil
	case empty && k.Text == "?" && !k.Ctrl && !k.Alt && !k.Meta:
		a.closeTransientPanelsLocked()
		a.showShortcuts = true
		return nil
	}

	// 5. Caret autocomplete popup (`/` slash commands & `@` workspace files).
	if a.completion.Open() {
		switch {
		case k.Is("up"), k.Is("ctrl+p"):
			n := len(a.completion.Items)
			a.completion.Sel = (a.completion.Sel - 1 + n) % n
			return nil
		case k.Is("down"), k.Is("ctrl+n"):
			n := len(a.completion.Items)
			a.completion.Sel = (a.completion.Sel + 1) % n
			return nil
		case k.Is("tab"):
			a.acceptCompletionLocked()
			return nil
		case k.Is("enter"):
			kind := a.completion.Kind
			chosen := a.completion.Items[a.completion.Sel]
			a.acceptCompletionLocked()
			if kind == "command" && !strings.HasSuffix(chosen.Replacement, " ") {
				text := a.composer.String()
				a.composer.Reset()
				go a.SubmitPrompt(text)
			}
			return nil
		case k.Is("escape"):
			a.completion.Close()
			return nil
		}
	}

	// 6. Multi-line Composer keys.
	switch {
	case k.Is("enter"):
		if time.Since(a.lastNativeSend) < 80*time.Millisecond {
			return nil
		}
		text := a.composer.String()
		if strings.TrimSpace(text) != "" || len(a.pendingImages) > 0 {
			a.composer.Reset()
			a.completion.Close()
			go a.SubmitPrompt(text)
		}
		return nil
	case k.Is("shift+enter"), k.Is("alt+enter"), k.Is("ctrl+j"):
		a.composer.Insert("\n")
	case k.Is("shift+tab"):
		go a.CycleMode()
		return nil
	case k.Is("escape"):
		if a.running {
			go a.Interrupt()
		}
		return nil
	case k.Is("tab"):
		a.refreshCompletionLocked(true)
		return nil
	case k.Is("ctrl+z"):
		a.composer.Undo()
	case k.Is("ctrl+y"), k.Is("ctrl+shift+z"):
		a.composer.Redo()
	case k.Is("backspace"):
		if time.Since(a.lastNativeEdit) < 50*time.Millisecond {
			return nil
		}
		if a.composer.Empty() && len(a.pendingImages) > 0 {
			a.pendingImages = a.pendingImages[:len(a.pendingImages)-1]
			return nil
		}
		a.composer.DeleteRange(a.composer.PrevChar(), a.composer.cursor)
	case k.Is("alt+backspace"), k.Is("ctrl+backspace"), k.Is("ctrl+w"):
		a.composer.DeleteRange(a.composer.PrevWord(), a.composer.cursor)
	case k.Is("delete"):
		if time.Since(a.lastNativeEdit) < 50*time.Millisecond {
			return nil
		}
		a.composer.DeleteRange(a.composer.cursor, a.composer.NextChar())
	case k.Is("alt+delete"), k.Is("ctrl+delete"), k.Is("alt+d"):
		a.composer.DeleteRange(a.composer.cursor, a.composer.NextWord())
	case k.Is("ctrl+u"):
		a.composer.DeleteRange(a.composer.LineStart(), a.composer.cursor)
	case k.Is("ctrl+k"):
		end := a.composer.LineEnd()
		if end == a.composer.cursor {
			end = a.composer.NextChar()
		}
		a.composer.DeleteRange(a.composer.cursor, end)
	case k.Is("left"), k.Is("ctrl+b"):
		a.composer.cursor = a.composer.PrevChar()
	case k.Is("right"), k.Is("ctrl+f"):
		a.composer.cursor = a.composer.NextChar()
	case k.Is("alt+left"), k.Is("ctrl+left"), k.Is("alt+b"):
		a.composer.cursor = a.composer.PrevWord()
	case k.Is("alt+right"), k.Is("ctrl+right"), k.Is("alt+f"):
		a.composer.cursor = a.composer.NextWord()
	case k.Is("home"), k.Is("ctrl+a"):
		a.composer.cursor = a.composer.LineStart()
	case k.Is("end"), k.Is("ctrl+e"):
		a.composer.cursor = a.composer.LineEnd()
	case k.Is("up"):
		if !a.composer.MoveLine(-1) {
			a.composer.BrowseHistory(-1)
		}
	case k.Is("down"):
		if !a.composer.MoveLine(1) {
			a.composer.BrowseHistory(1)
		}
	case k.Name == "paste":
		if k.Text == "" {
			go a.HandleClipboardPaste(true)
			return nil
		}
		if time.Since(a.lastNativeEdit) < 60*time.Millisecond {
			return nil
		}
		a.composer.Insert(k.Text)
	case k.Text != "" && !k.Ctrl && !k.Meta:
		if time.Since(a.lastNativeEdit) < 60*time.Millisecond {
			return nil
		}
		a.composer.Insert(k.Text)
	default:
		return nil
	}

	a.refreshCompletionLocked(false)
	return nil
}

func (a *App) refreshCompletionLocked(force bool) {
	tok, start := a.composer.ActiveToken()
	fullBuf := a.composer.String()
	lowerBuf := strings.ToLower(fullBuf)
	switch {
	case strings.HasPrefix(lowerBuf, "/swarm ") && start == len("/swarm ") && !strings.Contains(fullBuf[len("/swarm "):], " "):
		if strings.HasPrefix("board", strings.ToLower(tok)) {
			a.completion.Kind = "command"
			a.completion.Query = tok
			a.completion.Items = []CompletionItem{{
				Label:       "/swarm board",
				Detail:      "Open the live 3-pane Swarm Board (Alt+S)",
				Hint:        "Alt+S",
				Replacement: "board",
			}}
			a.completion.Sel = 0
			return
		}
		a.completion.Close()
		return

	case strings.HasPrefix(lowerBuf, "/skills ") && start == len("/skills ") && !strings.Contains(fullBuf[len("/skills "):], " "):
		if strings.HasPrefix("reload", strings.ToLower(tok)) {
			a.completion.Kind = "command"
			a.completion.Query = tok
			a.completion.Items = []CompletionItem{{
				Label:       "/skills reload",
				Detail:      "Reload local, global, and plugin SKILL.md files from disk",
				Replacement: "reload",
			}}
			a.completion.Sel = 0
			return
		}
		a.completion.Close()
		return

	case start == 0 && strings.HasPrefix(tok, "/") && !strings.Contains(fullBuf, " "):
		dyn := make([]BuiltinCommandSpec, 0, len(a.localSkills)+len(a.commands))
		for _, sk := range a.localSkills {
			dyn = append(dyn, BuiltinCommandSpec{
				Name:        sk.Name,
				Description: sk.Description,
				Hint:        sk.Source,
				TakesArg:    true,
			})
		}
		for _, c := range a.commands {
			hint := "skill"
			if c.Input != nil && c.Input.Hint != "" {
				hint = c.Input.Hint
			}
			dyn = append(dyn, BuiltinCommandSpec{
				Name:        c.Name,
				Description: c.Description,
				Hint:        hint,
				TakesArg:    true,
			})
		}
		items := MatchCommandCompletions(tok, dyn)
		if len(items) == 0 {
			a.completion.Close()
			return
		}
		if a.completion.Query != tok {
			a.completion.Sel = 0
		} else {
			a.completion.Sel = min(a.completion.Sel, len(items)-1)
		}
		a.completion.Kind = "command"
		a.completion.Query = tok
		a.completion.Items = items

	case strings.HasPrefix(tok, "@") && (len(tok) >= 1 || force):
		var memberHits []CompletionItem
		qMem := strings.ToLower(strings.TrimPrefix(tok, "@"))
		for _, m := range a.swarm.Members {
			if m.Role == "coordinator" || m.Killed {
				continue
			}
			if qMem == "" || strings.HasPrefix(strings.ToLower(m.Name), qMem) {
				memberHits = append(memberHits, CompletionItem{
					Label:       "@" + m.Name,
					Detail:      firstNonEmptyStr(m.Task, "Message swarm worker directly"),
					Hint:        "swarm " + m.Status,
					Replacement: "@" + m.Name + " ",
				})
			}
		}
		fileHits := a.files.Match(a.cwd, tok, func() {
			a.mu.Lock()
			a.refreshCompletionLocked(false)
			a.mu.Unlock()
			a.requestRedraw()
		})
		items := append(memberHits, fileHits...)
		if len(items) == 0 {
			a.completion.Close()
			return
		}
		a.completion.Kind = "file"
		a.completion.Query = tok
		a.completion.Items = items
		a.completion.Sel = min(a.completion.Sel, len(items)-1)

	default:
		a.completion.Close()
	}
}

func (a *App) acceptCompletionLocked() {
	if !a.completion.Open() {
		return
	}
	chosen := a.completion.Items[a.completion.Sel]
	a.composer.ReplaceActiveToken(chosen.Replacement)
	a.completion.Close()
}

func (a *App) handleLocalSlashLocked(text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(strings.TrimPrefix(fields[0], "/"))
	arg := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))

	switch cmd {
	case "config", "settings":
		a.closeTransientPanelsLocked()
		a.prefsModal.Open = true
		if a.prefsModal.Focus == "" {
			a.prefsModal.Focus = "model"
		}
		return true

	case "model", "models":
		if arg != "" {
			go a.SetOptionByUser("model", arg)
		} else {
			go a.OpenConfigPicker("model", "Select Model", "model", "Search models…")
		}
		return true

	case "effort", "thinking", "thought_level":
		if _, ok := acp.FindConfig(a.configOpts, "thought_level"); !ok {
			a.enqueueToastLocked(ui.ToneInfo, a.modelLabel+" does not use configurable thinking levels")
			return true
		}
		if arg != "" {
			go a.SetOptionByUser("thought_level", arg)
		} else {
			go a.OpenConfigPicker("thought_level", "Thinking Level", "sparkle", "Search thinking levels…")
		}
		return true

	case "mode", "permissions":
		if cmd == "mode" && arg != "" {
			go a.SetOptionByUser("mode", arg)
		} else {
			go a.OpenConfigPicker("mode", "Agent Mode", "sliders", "Search agent modes…")
		}
		return true

	case "conversations", "conversation", "resume", "switch":
		if arg != "" {
			go func() {
				if err := a.ensureConnectedAndLoad(a.ctx, arg); err != nil {
					a.pushToast("error", "Resume failed: "+err.Error())
				}
			}()
		} else {
			go a.OpenResumePicker()
		}
		return true

	case "continue":
		go func() {
			if err := a.continueLatestSession(a.ctx); err != nil {
				a.pushToast("warning", err.Error())
			}
		}()
		return true

	case "fork", "branch":
		go a.ForkCurrentConversation()
		return true

	case "rename":
		go a.RenameConversation(arg)
		return true

	case "usage", "quota", "credits":
		a.closeTransientPanelsLocked()
		a.usageModal.Open = true
		go a.RefreshAccountUsage(false)
		return true

	case "skills":
		if strings.EqualFold(arg, "reload") {
			go a.ReloadLocalSkills()
		} else {
			go a.OpenSkillsPicker()
		}
		return true

	case "mcp":
		subArgs := []string{"mcp", "list"}
		if arg != "" {
			subArgs = append([]string{"mcp"}, strings.Fields(arg)...)
		}
		go a.RunAgyCLICard("MCP Servers", subArgs...)
		return true

	case "plugin", "plugins":
		subArgs := []string{"plugin", "list"}
		if arg != "" {
			subArgs = append([]string{"plugin"}, strings.Fields(arg)...)
		}
		go a.RunAgyCLICard("Antigravity Plugins", subArgs...)
		return true

	case "swarm":
		// `/swarm board` opens the live 3-pane board locally; `/swarm <task>` forwards to `agy acp`!
		if strings.EqualFold(arg, "board") {
			a.closeTransientPanelsLocked()
			a.swarm.SyncFromDisk(a.sessionID, a.opts.BrainRoots)
			a.swarm.BoardOpen = true
			return true
		}
		return false

	case "artifact", "artifacts":
		go a.OpenArtifactViewer()
		return true

	case "agent", "agents":
		go a.OpenAgentsManager(arg)
		return true

	case "context", "ctx":
		a.closeTransientPanelsLocked()
		a.contextModal.Open = true
		return true

	case "diff":
		go a.ShowWorkspaceDiff()
		return true

	case "paste":
		go a.PasteClipboardImage()
		return true

	case "copy":
		go a.CopyAssistantResponse(arg)
		return true

	case "add-dir":
		go a.AddWorkspaceDirectory(arg)
		return true

	case "changelog":
		go a.RunAgyCLICard("Antigravity CLI Changelog", "changelog")
		return true

	case "new", "clear", "reset":
		go a.ResetToNewSession()
		return true

	case "help":
		a.closeTransientPanelsLocked()
		a.showShortcuts = true
		return true

	case "quit", "exit":
		go a.Shutdown()
		return true
	}

	// All other slash commands (e.g. `/compact`, `/swarm`, `/boost`, `/plan`, `/goal`, custom skills)
	// are native `agy` agent commands and must be forwarded directly to `session/prompt`!
	return false
}

// CycleMode steps through available execution/permission modes (`Shift+Tab`).
func (a *App) CycleMode() {
	a.mu.Lock()
	modes := defaultModeCycle
	if opt, ok := acp.FindConfig(a.configOpts, "mode"); ok && len(opt.Options) > 0 {
		modes = make([]string, 0, len(opt.Options))
		for _, ch := range opt.Options {
			modes = append(modes, ch.Value)
		}
	}
	idx := slices.Index(modes, a.modeValue)
	next := modes[(idx+1)%len(modes)]
	a.applyOptimisticOptionLocked("mode", next)
	snap, _, _, modeVal, canPersist := a.recordUserPreferenceLocked("mode")
	homeOverride := a.opts.HomeDir
	cl := a.client
	sid := a.sessionID
	a.mu.Unlock()
	if canPersist {
		_ = WriteLocalAgyModeDefault(homeOverride, modeVal)
		SaveCachedCatalogForHome(homeOverride, snap)
	}
	a.requestRedraw()

	if cl != nil && sid != "" {
		if err := a.applyConfigOption(a.ctx, cl, sid, "mode", next); err != nil {
			a.pushToast("error", "Failed to switch mode: "+err.Error())
		} else {
			a.mu.Lock()
			snap2, _, _, modeVal2, canPersist2 := a.recordUserPreferenceLocked("mode")
			a.mu.Unlock()
			if canPersist2 {
				_ = WriteLocalAgyModeDefault(homeOverride, modeVal2)
				SaveCachedCatalogForHome(homeOverride, snap2)
			}
		}
	}
}

// SetOptionByUser applies a configuration value (`model`, `thought_level`, `mode`)
// optimistically in 0ms on the UI, and only sends an async RPC if an ACP session
// is already connected (otherwise `ensureSession` applies it on first prompt).
func (a *App) SetOptionByUser(configID, value string) {
	a.mu.Lock()
	if configID == "thought_level" {
		if _, ok := acp.FindConfig(a.configOpts, "thought_level"); !ok {
			modelName := firstNonEmptyStr(a.modelLabel, "Current model")
			a.enqueueToastLocked(ui.ToneInfo, modelName+" does not use configurable thinking levels")
			a.mu.Unlock()
			a.requestRedraw()
			return
		}
	}
	resolved := resolveConfigChoice(a.configOpts, configID, value)
	if resolved == "" {
		if cfg, ok := acp.FindConfig(a.configOpts, configID); ok && len(cfg.Options) > 0 {
			a.enqueueToastLocked(ui.ToneWarning, fmt.Sprintf("%q is not available for %s", strings.TrimSpace(value), firstNonEmptyStr(a.modelLabel, cfg.Name)))
			a.mu.Unlock()
			a.requestRedraw()
			return
		}
		resolved = strings.TrimSpace(value)
	}
	a.applyOptimisticOptionLocked(configID, resolved)
	snap, modelLbl, effVal, modeVal, canPersist := a.recordUserPreferenceLocked(configID)
	homeOverride := a.opts.HomeDir
	cl := a.client
	sid := a.sessionID
	a.mu.Unlock()
	if canPersist {
		switch configID {
		case "model", "thought_level":
			_ = WriteLocalAgyModelDefault(homeOverride, modelLbl, effVal)
		case "mode":
			_ = WriteLocalAgyModeDefault(homeOverride, modeVal)
		}
		SaveCachedCatalogForHome(homeOverride, snap)
	}
	a.requestRedraw()

	if cl != nil && sid != "" {
		if err := a.applyConfigOption(a.ctx, cl, sid, configID, resolved); err != nil {
			a.pushToast("error", err.Error())
		} else {
			a.mu.Lock()
			snap2, modelLbl2, effVal2, modeVal2, canPersist2 := a.recordUserPreferenceLocked(configID)
			a.mu.Unlock()
			if canPersist2 {
				switch configID {
				case "model", "thought_level":
					_ = WriteLocalAgyModelDefault(homeOverride, modelLbl2, effVal2)
				case "mode":
					_ = WriteLocalAgyModeDefault(homeOverride, modeVal2)
				}
				SaveCachedCatalogForHome(homeOverride, snap2)
			}
		}
	}
}

func (a *App) applyOptimisticOptionLocked(configID, value string) {
	switch configID {
	case "model":
		nextEffort := a.catalog.ApplyModelSelection(value, a.effortValue)
		a.configOpts = a.catalog.Options
		a.modelValue = value
		if mOpt, ok := acp.FindConfig(a.configOpts, "model"); ok {
			lbl := mOpt.CurrentLabel()
			short, _ := splitModelAndEffortSuffix(lbl)
			a.modelLabel = firstNonEmptyStr(short, lbl, value)
			a.welcomeModel = firstNonEmptyStr(lbl, value)
		} else {
			a.modelLabel = value
			a.welcomeModel = value
		}
		a.effortValue = nextEffort
		a.effortLabel = strings.ToLower(nextEffort)
		return

	case "thought_level":
		for i := range a.catalog.Options {
			if a.catalog.Options[i].ID == "thought_level" {
				a.catalog.Options[i].CurrentValue = value
				break
			}
		}
		a.configOpts = a.catalog.Options
		a.effortValue = value
		a.effortLabel = strings.ToLower(value)
		return

	case "mode":
		for i := range a.catalog.Options {
			if a.catalog.Options[i].ID == "mode" {
				a.catalog.Options[i].CurrentValue = value
				break
			}
		}
		a.configOpts = a.catalog.Options
		a.modeValue = value
		if mdOpt, ok := acp.FindConfig(a.configOpts, "mode"); ok {
			a.modeLabel = firstNonEmptyStr(mdOpt.CurrentLabel(), prettyModeName(value))
		} else {
			a.modeLabel = prettyModeName(value)
		}
		return
	}
}

// RefreshAccountUsage opens/updates the `/usage` modal by invoking `agy usage --json`
// with a generous 35s timeout (since `agy usage` performs a live remote quota fetch
// that typically takes ~9-13s on cold start).
func (a *App) RefreshAccountUsage(force bool) {
	a.mu.Lock()
	if !a.usageModal.Open || a.usageModal.Loading {
		a.mu.Unlock()
		return
	}
	if !force && len(a.usageModal.Groups) > 0 && time.Since(a.usageModal.FetchedAt) < 45*time.Second {
		a.mu.Unlock()
		a.requestRedraw()
		return
	}
	a.usageModal.Loading = true
	a.usageModal.Error = ""
	bin := a.opts.AgyBinary
	a.mu.Unlock()
	a.requestRedraw()

	if bin == "" {
		found, err := pathutil.FindAgy()
		if err != nil {
			a.mu.Lock()
			a.usageModal.Loading = false
			a.usageModal.Error = "Cannot locate agy executable: " + err.Error()
			a.mu.Unlock()
			a.requestRedraw()
			return
		}
		bin = found
	}

	ctx, cancel := context.WithTimeout(a.ctx, 35*time.Second)
	defer cancel()
	out, err := pathutil.RunHiddenOutput(ctx, "", bin, "usage", "--json")
	if err != nil {
		a.mu.Lock()
		a.usageModal.Loading = false
		a.usageModal.Error = "Failed to fetch quota: " + err.Error()
		a.mu.Unlock()
		a.requestRedraw()
		return
	}

	groups, parseErr := parseAgyUsageJSON(out)
	a.mu.Lock()
	a.usageModal.Loading = false
	if parseErr != nil {
		a.usageModal.Error = parseErr.Error()
	} else {
		a.usageModal.Groups = groups
		a.usageModal.Error = ""
		a.usageModal.FetchedAt = time.Now()
	}
	a.mu.Unlock()
	a.requestRedraw()
}

func parseAgyUsageJSON(raw []byte) ([]usageGroupView, error) {
	trimmed := strings.TrimSpace(string(raw))
	if idx := strings.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	var payload struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Buckets     []struct {
						Name              string  `json:"name"`
						Description       string  `json:"description"`
						RemainingFraction float64 `json:"remaining_fraction"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, fmt.Errorf("could not parse `agy usage --json` output: %w", err)
	}
	if len(payload.Command.Data.Groups) == 0 {
		return nil, errors.New("no quota groups returned by `agy usage --json`")
	}
	var groups []usageGroupView
	for _, g := range payload.Command.Data.Groups {
		gv := usageGroupView{
			Name:        g.Name,
			Description: g.Description,
		}
		for _, b := range g.Buckets {
			detail := strings.TrimSpace(b.Description)
			if i := strings.Index(strings.ToLower(detail), "it will "); i >= 0 {
				detail = strings.TrimSuffix(strings.TrimSpace(detail[i+len("it will "):]), ".")
			}
			gv.Buckets = append(gv.Buckets, usageBucketView{
				Name:              b.Name,
				Detail:            detail,
				RemainingFraction: max(0, min(1, b.RemainingFraction)),
			})
		}
		groups = append(groups, gv)
	}
	return groups, nil
}

// OpenConfigPicker opens the native keyboard-navigable `ui.Picker` for `model`, `thought_level`, or `mode`.
func (a *App) OpenConfigPicker(configID, title string, icon ui.IconName, placeholder string) {
	menu := &PickerMenu{
		Title:       title,
		Subtitle:    "Antigravity ACP",
		Icon:        icon,
		Placeholder: placeholder,
		Noun:        "options",
		Loading:     true,
	}
	a.mu.Lock()
	hasOpts := len(a.configOpts) > 0
	if hasOpts {
		if configID == "thought_level" {
			if _, ok := acp.FindConfig(a.configOpts, "thought_level"); !ok {
				a.enqueueToastLocked(ui.ToneInfo, firstNonEmptyStr(a.modelLabel, "Current model")+" does not use configurable thinking levels")
				a.mu.Unlock()
				a.requestRedraw()
				return
			}
		}
		menu.Loading = false
		menu.Items = a.buildConfigChoicesLocked(configID)
		menu.SelectCurrent()
	}
	a.closeTransientPanelsLocked()
	a.picker = menu
	a.mu.Unlock()
	a.requestRedraw()

	if hasOpts {
		return
	}

	_, _, err := a.ensureSession(a.ctx)
	a.mu.Lock()
	if a.picker == menu {
		menu.Loading = false
		if err != nil {
			menu.Error = err.Error()
		} else {
			menu.Items = a.buildConfigChoicesLocked(configID)
			menu.SelectCurrent()
		}
	}
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) buildConfigChoicesLocked(configID string) []PickerChoice {
	opt, ok := acp.FindConfig(a.configOpts, configID)
	if !ok {
		return nil
	}
	var out []PickerChoice
	for _, ch := range opt.Options {
		val := ch.Value
		label := firstNonEmptyStr(ch.Name, ch.Value)
		detail := strings.TrimSpace(ch.Description)
		var badges []string
		if ch.Name != "" && ch.Value != "" && !strings.EqualFold(ch.Name, ch.Value) {
			badges = append(badges, ch.Value)
		}
		out = append(out, PickerChoice{
			ID:      val,
			Label:   label,
			Detail:  detail,
			Badges:  badges,
			Current: val == opt.CurrentValue,
			OnPick: func() {
				a.SetOptionByUser(opt.ID, val)
			},
		})
	}
	return out
}

// OpenResumePicker opens the native keyboard-navigable `ui.Picker` listing stored sessions.
func (a *App) OpenResumePicker() {
	menu := &PickerMenu{
		Title:       "Resume Conversation",
		Subtitle:    pathutil.DisplayPath(a.cwd, ""),
		Icon:        ui.IconHistory,
		Size:        ui.SizeLG,
		Layout:      ui.LayoutCards,
		Placeholder: "Search saved conversations…",
		Noun:        "conversations",
		Loading:     true,
	}
	a.mu.Lock()
	a.closeTransientPanelsLocked()
	a.picker = menu
	a.mu.Unlock()
	a.requestRedraw()

	cl, err := a.ensureClient(a.ctx)
	if err != nil {
		a.mu.Lock()
		if a.picker == menu {
			menu.Loading = false
			menu.Error = err.Error()
		}
		a.mu.Unlock()
		a.requestRedraw()
		return
	}

	sessions, err := cl.ListSessions(a.ctx, a.cwd)
	a.mu.Lock()
	if a.picker == menu {
		menu.Loading = false
		if err != nil {
			menu.Error = err.Error()
		} else {
			curID := a.sessionID
			// Sort current workspace sessions first, then others.
			var localList, otherList []acp.SessionSummary
			for _, s := range sessions {
				if pathutil.SameDir(s.Cwd, a.cwd) {
					localList = append(localList, s)
				} else {
					otherList = append(otherList, s)
				}
			}
			ordered := append(localList, otherList...)
			for _, s := range ordered {
				sid := s.SessionID
				cleanTitle := firstLineOnly(strings.TrimSpace(s.Title))
				title := firstNonEmptyStr(cleanTitle, sid)
				dispDir := pathutil.DisplayPath(s.Cwd, "")
				ts := shortTimestamp(strings.TrimSpace(s.UpdatedAt))
				var badges []string
				if pathutil.SameDir(s.Cwd, a.cwd) {
					badges = append(badges, "this folder")
				}
				var pvLines []string
				pvLines = append(pvLines, "### "+title, "", "- **Session ID**: `"+sid+"`")
				if dispDir != "" {
					pvLines = append(pvLines, "- **Directory**: `"+dispDir+"`")
				}
				if ts != "" {
					pvLines = append(pvLines, "- **Updated**: `"+ts+"`")
				}
				menu.Items = append(menu.Items, PickerChoice{
					ID:      sid,
					Label:   title,
					Detail:  joinNonEmptyStr(" · ", dispDir, ts),
					Badges:  badges,
					Current: sid == curID,
					Preview: strings.Join(pvLines, "\n"),
					OnPick: func() {
						if err := a.ensureConnectedAndLoad(a.ctx, sid); err != nil {
							a.pushToast("error", "Failed to load conversation: "+err.Error())
						}
					},
				})
			}
			menu.SelectCurrent()
		}
	}
	a.mu.Unlock()
	a.requestRedraw()
}

// ResetToNewSession clears the transcript and starts a clean session in cwd.
func (a *App) ResetToNewSession() {
	a.mu.Lock()
	cl := a.client
	oldSid := a.sessionID
	wasRunning := a.running
	bangCancel := a.localCmdCancel
	tty := a.tty
	cwdBase := filepath.Base(a.cwd)

	a.drainBlockedRequestsLocked(true)
	a.turns = nil
	a.toolIndex = make(map[string]*TurnItem)
	clear(a.foldOverrides)
	clear(a.liveTimers)
	a.plan = nil
	a.swarm.Reset()
	a.artifacts = nil
	a.artifactsStamp = 0
	a.artifactSnap = artifactScanSnapshot{}
	a.artifactModal = artifactModalState{}
	a.prefsModal = prefsModalState{}
	a.usageModal = usageModalState{}
	a.contextModal = contextModalState{}
	a.picker = nil
	a.showShortcuts = false
	a.completion.Close()
	a.parentStack = nil
	a.viewingSubagentLabel = ""
	a.sessionID = ""
	a.sessionName = ""
	a.usedTokens = 0
	a.contextWindow = 0
	a.queue = nil
	a.pendingImages = nil
	a.localCmdCancel = nil
	a.running = false
	a.lastAct = Activity{State: "idle"}
	if a.opts.StartBackend == nil || a.opts.HomeDir != "" {
		defs := ReadLocalAgyDefaults(a.opts.HomeDir)
		applyAuthoritativeDefaults(Options{HomeDir: a.opts.HomeDir}, defs, &a.catalog)
		a.syncStateFromCatalogLocked()
	} else if a.catalog.PreferredModel != "" || a.catalog.PreferredMode != "" {
		if a.catalog.PreferredModel != "" {
			a.catalog.ApplyModelSelection(a.catalog.PreferredModel, a.catalog.PreferredEffort)
		}
		if a.catalog.PreferredMode != "" {
			for i := range a.catalog.Options {
				if a.catalog.Options[i].ID == "mode" {
					a.catalog.Options[i].CurrentValue = a.catalog.PreferredMode
					break
				}
			}
		}
		a.syncStateFromCatalogLocked()
	}
	a.mu.Unlock()

	if bangCancel != nil {
		bangCancel()
	}
	if wasRunning && cl != nil && oldSid != "" {
		_ = cl.Cancel(oldSid)
	}
	if tty != nil {
		tty.SetTitle("Antigravity · " + cwdBase)
	}
	a.requestRedraw()
}

func (a *App) appendLocalNoticeLocked(title, markdown string) {
	a.seqCounter++
	turn := a.currentTurnLocked(time.Now())
	turn.Items = append(turn.Items, &TurnItem{
		ID:    fmt.Sprintf("notice%d", a.seqCounter),
		Kind:  ItemNotice,
		Title: title,
		Text:  markdown,
		Tone:  ui.ToneInfo,
	})
}

func (a *App) pushToast(level, msg string) {
	tone := ui.ToneInfo
	switch level {
	case "error":
		tone = ui.ToneError
	case "warning":
		tone = ui.ToneWarning
	case "success":
		tone = ui.ToneSuccess
	}
	a.mu.Lock()
	a.enqueueToastLocked(tone, msg)
	a.mu.Unlock()
	a.requestRedraw()
}

func (a *App) enqueueToastLocked(tone ui.Tone, msg string) {
	a.toastSeq++
	a.toasts = append(a.toasts, toastNotice{
		ID:      a.toastSeq,
		Tone:    tone,
		Message: msg,
		Expires: time.Now().Add(4 * time.Second),
	})
	if len(a.toasts) > 3 {
		a.toasts = a.toasts[len(a.toasts)-3:]
	}
}

func (a *App) pruneToastsLocked(now time.Time) bool {
	if len(a.toasts) == 0 {
		return false
	}
	kept := a.toasts[:0]
	changed := false
	for _, t := range a.toasts {
		if now.Before(t.Expires) {
			kept = append(kept, t)
		} else {
			changed = true
		}
	}
	a.toasts = kept
	return changed
}

func (a *App) computeActivityLocked() Activity {
	if len(a.permQueue) > 0 {
		req := a.permQueue[0].Req
		title := firstNonEmptyStr(req.ToolCall.Title, req.ToolCall.Name, "tool execution")
		return Activity{
			State: "blocked",
			Kind:  "permission",
			Msg:   "Approve " + title + "?",
			Bell:  true,
		}
	}
	if len(a.elicQueue) > 0 {
		req := a.elicQueue[0].Req
		return Activity{
			State: "blocked",
			Kind:  "question",
			Msg:   firstNonEmptyStr(req.Message, req.Title, "Input required"),
			Bell:  true,
		}
	}
	if a.running {
		return Activity{State: "working"}
	}
	return a.lastAct
}

func (a *App) probeGitBranchAsync() {
	a.mu.Lock()
	cwd := a.cwd
	a.mu.Unlock()
	if strings.TrimSpace(cwd) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 400*time.Millisecond)
	defer cancel()
	out, err := pathutil.RunHiddenOutput(ctx, cwd, "git", "-C", cwd, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return
	}
	b := strings.TrimSpace(string(out))
	if b != "" && b != "HEAD" {
		a.mu.Lock()
		a.gitBranch = b
		a.gitBranchChecked = time.Now()
		a.mu.Unlock()
		a.requestRedraw()
	}
}

func readDiskSnippetSource(rawPath, cwd string) string {
	norm := pathutil.NormalizeACPPath(rawPath)
	if norm == "" {
		return ""
	}
	if !filepath.IsAbs(norm) && cwd != "" {
		norm = filepath.Join(cwd, norm)
	}
	info, err := os.Stat(norm)
	if err != nil || info.IsDir() || info.Size() > 2*1024*1024 {
		return ""
	}
	data, err := os.ReadFile(norm)
	if err != nil {
		return ""
	}
	return string(data)
}

func extractQuestionPromptsFromArgs(args map[string]any) []string {
	rawQs, ok := args["questions"]
	if !ok {
		return nil
	}
	list, ok := rawQs.([]any)
	if !ok {
		return nil
	}
	var prompts []string
	for _, elem := range list {
		if m, ok := elem.(map[string]any); ok {
			if q, ok := m["question"].(string); ok && strings.TrimSpace(q) != "" {
				prompts = append(prompts, strings.TrimSpace(q))
			}
		}
	}
	return prompts
}

func (a *App) appendStructuredNoticeLocked(title, meta string, tone ui.Tone, children ...tern.Element) {
	a.seqCounter++
	turn := a.currentTurnLocked(time.Now())
	turn.Items = append(turn.Items, &TurnItem{
		ID:         fmt.Sprintf("notice%d", a.seqCounter),
		Kind:       ItemNotice,
		Title:      title,
		Meta:       meta,
		Tone:       tone,
		Structured: children,
	})
}

func stringArg(args map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := args[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
	}
	return "", false
}

func sanitizeKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "item"
	}
	return b.String()
}

func prettyModeName(mode string) string {
	switch mode {
	case "default", "":
		return "Default"
	case "accept-edits":
		return "Accept edits"
	case "auto":
		return "Auto"
	case "plan":
		return "Plan"
	default:
		return mode
	}
}

func shortTimestamp(iso string) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	return t.Local().Format("2006-01-02 15:04")
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func joinNonEmptyStr(sep string, vals ...string) string {
	var parts []string
	for _, v := range vals {
		if v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, sep)
}
