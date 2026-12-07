package ui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

const (
	swarmOverlayKey    = "swarm_board"
	swarmSearchInputID = "layer.swarm_board.board_root.toolbar.search"
	swarmReplyInputID  = "layer.swarm_board.board_root.reply_bar.reply"
)

// openSwarmWorkspaceLocked opens the full-screen Swarm Workspace overlay,
// immediately syncing disk state and worker transcripts. Caller holds `a.mu`.
func (a *App) openSwarmWorkspaceLocked(preferredTab string) {
	a.closeTransientPanelsLocked()
	effSID := a.swarm.EffectiveSessionID(a.sessionID)
	a.swarm.SetWorkspaceDir(a.cwd)
	if effSID != "" {
		a.swarm.SyncFromDisk(effSID, a.opts.HomeDir, a.opts.BrainRoots)
		a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
	}
	if !a.swarm.Active && len(a.swarm.Members) == 0 && len(a.swarm.Posts) == 0 {
		a.refreshRecentSwarmsLocked(false)
	}
	if preferredTab != "" {
		a.swarm.Tab = preferredTab
		a.swarm.TabChosenByUser = true
	}
	a.swarm.BoardOpen = true
	a.swarm.SearchFocused = false
	a.swarm.ReplyFocused = false
	a.swarm.CloseReplyMentions()
	a.swarm.LightboxIndex = -1
	if len(a.swarm.Screenshots) > 0 {
		shots := slices.Clone(a.swarm.Screenshots)
		go a.ensureSwarmScreenshotBlobsAsync(shots)
	}
}

func (a *App) closeSwarmWorkspaceLocked() {
	a.swarm.BoardOpen = false
	a.swarm.SearchFocused = false
	a.swarm.ReplyFocused = false
	a.swarm.CloseReplyMentions()
	a.swarm.ReplyMentionDismissed = false
	a.swarm.LightboxIndex = -1
	a.forceFocus = true
}

func (a *App) refreshRecentSwarmsLocked(force bool) {
	if !force && time.Since(a.swarm.recentScannedAt) < 5*time.Second && len(a.swarm.RecentSwarms) > 0 {
		return
	}
	a.swarm.RecentSwarms = DiscoverRecentSwarms(a.opts.HomeDir, a.opts.BrainRoots, swarmMaxRecentSwarms)
	a.swarm.recentScannedAt = time.Now()
}

// buildSwarmDockLocked builds the sleek, omp-aligned Swarm Dock status strip
// above the composer (`Alt+X` hides/restores, `Alt+S` opens full Workspace).
func (a *App) buildSwarmDockLocked() tern.Element {
	sw := &a.swarm
	if !sw.StatusRowVisible() || len(a.permQueue) > 0 || len(a.elicQueue) > 0 {
		return nil
	}

	working := sw.WorkingCount()
	waiting := sw.WaitingCount()
	active := sw.ActiveWorkerCount()

	var statusLead tern.Element
	if working > 0 {
		statusLead = ui.Spinner{
			Common: ui.Common{Key: "sp", Tone: ui.ToneAccent},
			Style:  ui.SpinnerOrbit,
		}
	} else {
		statusLead = ui.Icon{
			Common: ui.Common{Key: "ico", Tone: ui.ToneSuccess},
			Name:   ui.IconBranch,
		}
	}

	var faces []ui.Face
	for _, m := range sw.Members {
		if m.Killed {
			continue
		}
		faces = append(faces, ui.Face{
			Text:    strings.ToUpper(m.Name),
			Seed:    m.Name,
			Variant: ui.AvatarSquare,
			Title:   fmt.Sprintf("@%s · %s", m.Name, m.Status),
		})
	}

	statusParts := make([]string, 0, 2)
	if working > 0 {
		statusParts = append(statusParts, fmt.Sprintf("%d working", working))
	}
	if waiting > 0 {
		statusParts = append(statusParts, fmt.Sprintf("%d waiting", waiting))
	}
	if len(statusParts) == 0 {
		statusParts = append(statusParts, fmt.Sprintf("%d agents", len(sw.Members)))
	}
	statusTone := ui.ToneMuted
	if working > 0 {
		statusTone = ui.ToneAccent
	} else if active > 0 {
		statusTone = ui.ToneSuccess
	}

	headKids := []tern.Element{
		statusLead,
		ui.Text{
			Common:   ui.Common{Key: "title"},
			Spans:    []ui.Span{{T: truncateSingleLine(sw.EffectiveTitle(), 38), S: "strong"}},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
		},
	}
	if len(faces) > 0 {
		headKids = append(headKids, ui.Avatars{
			Common: ui.Common{Key: "faces"},
			Items:  faces,
			Max:    4,
			Size:   ui.SizeXS,
		})
	}
	headKids = append(headKids, ui.Badge{
		Common: ui.Common{Key: "state", Tone: statusTone},
		Text:   strings.Join(statusParts, " · "),
	})

	if latest, ok := sw.LatestUpdatePost(); ok {
		preview := fmt.Sprintf("@%s: %s", latest.Agent, firstLineSummary(latest.DisplayText, 56))
		headKids = append(headKids, ui.Text{
			Common: ui.Common{
				Key:   "latest",
				Grow:  1,
				Title: "Open Swarm Board (Alt+S)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.openSwarmWorkspaceLocked(SwarmTabBoard)
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Spans:    []ui.Span{{T: preview, S: "muted"}},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
		})
	} else {
		headKids = append(headKids, ui.Row{Common: ui.Common{Key: "fill", Grow: 1}})
	}

	if active > 0 {
		toggleIcon := ui.IconChev
		toggleTitle := "Show active workers"
		if sw.WorkersExpanded {
			toggleIcon = ui.IconChevUp
			toggleTitle = "Collapse active workers"
		}
		headKids = append(headKids, ui.Button{
			Common: ui.Common{
				Key:   "expand",
				Title: toggleTitle,
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.WorkersExpanded = !a.swarm.WorkersExpanded
					if a.swarm.WorkersExpanded {
						a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:    toggleIcon,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		})
	}

	headKids = append(headKids,
		ui.Button{
			Common: ui.Common{
				Key:   "open",
				Title: "Open Swarm Workspace (Alt+S)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.openSwarmWorkspaceLocked("")
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Swarm",
			Keys:    []string{"alt", "s"},
			Variant: ui.ButtonDefault,
			Size:    ui.SizeSM,
		},
		ui.Button{
			Common: ui.Common{
				Key:   "hide",
				Title: "Hide Swarm bar (Alt+X to restore)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Hidden = true
					a.swarm.WorkersExpanded = false
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:    ui.IconX,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		},
	)

	rows := []tern.Element{
		ui.Row{
			Common:   ui.Common{Key: "bar", Role: "tagy.swarm.dock.bar"},
			Align:    ui.AlignCenter,
			Gap:      ui.GapSM,
			Children: headKids,
		},
	}

	if sw.WorkersExpanded {
		var workerRows []tern.Element
		shown := 0
		for _, m := range sw.Members {
			if m.Killed || m.Role == "coordinator" {
				continue
			}
			shown++
			if shown > 6 {
				break
			}
			workerName := m.Name
			act := sw.WorkerActivities[m.ConversationID]
			var agentTool *ui.AgentTool
			if act != nil && act.CurrentTool != "" && m.Status == "working" {
				agentTool = &ui.AgentTool{
					Name:   act.CurrentTool,
					Intent: act.CurrentTarget,
				}
			}
			var badges []ui.Chip
			if m.WorkspaceMode != "" && m.WorkspaceMode != "inherit" {
				badges = append(badges, ui.Chip{Text: m.WorkspaceMode, Tone: ui.ToneInfo})
			}
			if m.HasDonePost {
				badges = append(badges, ui.Chip{Text: "done", Tone: ui.ToneSuccess})
			} else if m.HasBlocker {
				badges = append(badges, ui.Chip{Text: "attention", Tone: ui.ToneWarning})
			}
			workerRows = append(workerRows, ui.Agent{
				Common: ui.Common{
					Key:   "w_" + sanitizeKey(workerName),
					Title: "Inspect @" + workerName + " in Swarm Workspace",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.SelectedAgent = workerName
						a.openSwarmWorkspaceLocked(SwarmTabAgents)
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Name:   "@" + m.Name,
				Agent:  "worker",
				Badges: badges,
				Task:   ui.T(firstNonEmptyStr(m.Task, m.LastPostLine, "Idle")),
				Status: swarmMemberAgentState(m),
				Model:  compactSwarmModelBadge(m.Model),
				Tool:   agentTool,
			})
		}
		if len(workerRows) > 0 {
			rows = append(rows, ui.Col{
				Common:   ui.Common{Key: "workers", Role: "tagy.swarm.dock.workers"},
				Gap:      ui.GapXS,
				Children: workerRows,
			})
		}
	}

	return ui.Col{
		Common:   ui.Common{Key: "swarm_dock", Role: "tagy.swarm.dock"},
		Gap:      ui.GapXS,
		Children: rows,
	}
}

// buildSwarmWorkspaceOverlayLocked renders the full-screen Agy App-grade Swarm
// Workspace (`Overview`, `Board`, `Agents`, plus Screenshot Lightbox).
func (a *App) buildSwarmWorkspaceOverlayLocked() tern.Element {
	sw := &a.swarm
	title := sw.EffectiveTitle()
	working := sw.WorkingCount()
	active := sw.ActiveWorkerCount()
	postCount := len(sw.Posts)

	// Header Meta: live status + elapsed duration or external preview indicator.
	var metaSpans []ui.Span
	isExternal := sw.InspectSessionID != "" && sw.InspectSessionID != a.sessionID
	if isExternal {
		metaSpans = append(metaSpans, ui.Span{T: "Inspecting external swarm", S: "info"})
	} else if working > 0 {
		metaSpans = append(metaSpans, ui.Span{T: fmt.Sprintf("%d working", working), S: "accent strong"})
		if active > working {
			metaSpans = append(metaSpans, ui.Span{T: fmt.Sprintf(" · %d waiting", active-working), S: "muted"})
		}
	} else if active > 0 {
		metaSpans = append(metaSpans, ui.Span{T: fmt.Sprintf("%d waiting", active), S: "muted"})
	} else if len(sw.Members) > 0 {
		metaSpans = append(metaSpans, ui.Span{T: fmt.Sprintf("%d retired", len(sw.Members)), S: "dim"})
	}

	// Header End: live spinner/elapsed, overlapping avatars, segmented view switcher, close button.
	var headEndKids []tern.Element
	if isExternal {
		targetSID := sw.InspectSessionID
		headEndKids = append(headEndKids,
			ui.Button{
				Common: ui.Common{
					Key:   "switch_sess",
					Title: "Load this swarm conversation into the main chat",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.InspectSessionID = ""
						a.closeSwarmWorkspaceLocked()
						a.mu.Unlock()
						a.requestRedraw()
						go a.JumpToSwarmSession(targetSID, title)
					},
				},
				Text:    "Open Session",
				Icon:    ui.IconOpen,
				Variant: ui.ButtonPrimary,
				Size:    ui.SizeSM,
			},
			ui.Button{
				Common: ui.Common{
					Key:   "exit_preview",
					Title: "Return to current conversation's swarm view",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.InspectSessionID = ""
						a.swarm.Reset()
						a.swarm.BoardOpen = true
						a.swarm.SetWorkspaceDir(a.cwd)
						if a.sessionID != "" {
							a.swarm.SyncFromDisk(a.sessionID, a.opts.HomeDir, a.opts.BrainRoots)
						}
						a.refreshRecentSwarmsLocked(true)
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Back",
				Icon:    ui.IconBack,
				Variant: ui.ButtonQuiet,
				Size:    ui.SizeSM,
			},
		)
	}

	if working > 0 {
		liveKids := []tern.Element{
			ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
			ui.Text{Common: ui.Common{Key: "lbl"}, Spans: []ui.Span{{T: "LIVE", S: "accent strong"}}},
		}
		if !sw.CreatedAt.IsZero() {
			if age := a.liveAgeMsLocked("swarm:elapsed:"+sw.watchedSessionID, sw.CreatedAt); age != nil {
				liveKids = append(liveKids,
					ui.Text{Common: ui.Common{Key: "dot"}, Spans: []ui.Span{{T: "·", S: "dim"}}},
					ui.Elapsed{Common: ui.Common{Key: "el"}, Age: *age, Format: ui.ElapsedShort},
				)
			}
		}
		headEndKids = append(headEndKids, ui.Row{
			Common:   ui.Common{Key: "live_pill", Role: "tagy.swarm.live.pill"},
			Align:    ui.AlignCenter,
			Gap:      ui.GapXS,
			Children: liveKids,
		})
	}

	if len(sw.Members) > 0 {
		var faces []ui.Face
		for _, m := range sw.Members {
			if m.Killed {
				continue
			}
			faces = append(faces, ui.Face{
				Text:    strings.ToUpper(m.Name),
				Seed:    m.Name,
				Variant: ui.AvatarSquare,
				Title:   fmt.Sprintf("@%s (%s)", m.Name, m.Status),
			})
		}
		if len(faces) > 0 {
			headEndKids = append(headEndKids, ui.Avatars{
				Common: ui.Common{Key: "faces"},
				Items:  faces,
				Max:    5,
				Size:   ui.SizeXS,
			})
		}

		boardCount := postCount
		agentCount := len(sw.Members)
		activeTab := firstNonEmptyStr(sw.Tab, SwarmTabOverview)
		headEndKids = append(headEndKids, ui.Tabs{
			Common: ui.Common{
				Key: "tabs",
				OnSelect: func(ev *tern.Select) {
					a.mu.Lock()
					a.swarm.Tab = ev.Item
					a.swarm.TabChosenByUser = true
					a.swarm.SearchFocused = false
					a.swarm.ReplyFocused = false
					a.swarm.CloseReplyMentions()
					a.swarm.LightboxIndex = -1
					if ev.Item == SwarmTabAgents {
						a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Variant: ui.TabsSegmented,
			Active:  activeTab,
			Items: []ui.Tab{
				{ID: SwarmTabOverview, Label: ui.T("Overview")},
				{ID: SwarmTabBoard, Label: ui.T("Board"), Count: &boardCount},
				{ID: SwarmTabAgents, Label: ui.T("Agents"), Count: &agentCount},
			},
		})
	}

	if nAsk := len(a.permQueue) + len(a.elicQueue); nAsk > 0 {
		headEndKids = append(headEndKids, ui.Button{
			Common: ui.Common{
				Key:   "ask_wait",
				Title: "Return to chat to answer pending prompt",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.closeSwarmWorkspaceLocked()
					a.mu.Unlock()
					a.requestRedraw()
					a.focusComposer()
				},
			},
			Text:    fmt.Sprintf("%d waiting", nAsk),
			Icon:    ui.IconBell,
			Variant: ui.ButtonPrimary,
			Size:    ui.SizeSM,
		})
	}

	headEndKids = append(headEndKids, ui.Button{
		Common: ui.Common{
			Key:   "close",
			Title: "Close Swarm Workspace (Esc or Alt+S)",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.closeSwarmWorkspaceLocked()
				a.mu.Unlock()
				a.requestRedraw()
				a.focusComposer()
			},
		},
		Icon:    ui.IconX,
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	})

	var body []tern.Element
	switch {
	case len(sw.Members) == 0 && len(sw.Posts) == 0:
		body = append(body, a.buildSwarmEmptyStateLocked())
	case sw.LightboxIndex >= 0 && sw.LightboxIndex < len(sw.Screenshots):
		body = append(body, a.buildSwarmLightboxLocked())
	case sw.Tab == SwarmTabBoard:
		body = append(body, a.buildSwarmBoardTabLocked())
	case sw.Tab == SwarmTabAgents:
		body = append(body, a.buildSwarmAgentsTabLocked())
	default:
		body = append(body, a.buildSwarmOverviewTabLocked())
	}

	var metaRich ui.Rich
	if len(metaSpans) > 0 {
		metaRich = ui.Spans(metaSpans...)
	}

	return ui.Overlay{
		Common: ui.Common{
			Key:  swarmOverlayKey,
			Role: "tagy.swarm.workspace",
		},
		Anchor: ui.AnchorCenter,
		Size:   ui.SizeFull,
		Modal:  true,
		Icon:   ui.IconBranch,
		Head:   ui.Spans(ui.Span{T: title, S: "strong"}),
		Meta:   metaRich,
		End: ui.Row{
			Common:   ui.Common{Key: "head_end"},
			Align:    ui.AlignCenter,
			Gap:      ui.GapSM,
			Children: headEndKids,
		},
		Children: body,
	}
}

func (a *App) buildSwarmEmptyStateLocked() tern.Element {
	sw := &a.swarm
	kids := []tern.Element{
		ui.Empty{
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "empty", Role: "tagy.swarm.empty"},
			Icon:               new(ui.IconBranch),
			Title:              ui.T("No active swarm in this conversation"),
			Text:               ui.T("Launch parallel workers collaborating on a shared message board with /swarm <task>."),
			Children: ui.Nodes(
				ui.Button{
					Common: ui.Common{
						Key: "start_swarm",
						OnClick: func(*tern.Action) {
							a.mu.Lock()
							a.closeSwarmWorkspaceLocked()
							a.composer.Set("/swarm ")
							a.completion.Close()
							a.mu.Unlock()
							a.requestRedraw()
							a.focusComposer()
						},
					},
					Text:    "Start /swarm",
					Icon:    ui.IconSparkle,
					Variant: ui.ButtonPrimary,
				},
			),
		},
	}

	if len(sw.RecentSwarms) > 0 {
		var rows []tern.Element
		for _, item := range sw.RecentSwarms {
			sid := item.SessionID
			itemTitle := item.Title
			statusTone := ui.ToneMuted
			statusText := fmt.Sprintf("%d agents", item.TotalMembers)
			if item.WorkingCount > 0 {
				statusTone = ui.ToneAccent
				statusText = fmt.Sprintf("%d working · %d active", item.WorkingCount, item.ActiveCount)
			} else if item.ActiveCount > 0 {
				statusTone = ui.ToneSuccess
				statusText = fmt.Sprintf("%d waiting", item.ActiveCount)
			}
			rows = append(rows, ui.Row{
				Common: ui.Common{
					Key:   "rs_" + sanitizeKey(sid),
					Role:  "tagy.swarm.recent.row",
					Title: "Inspect swarm " + itemTitle,
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.InspectSessionID = sid
						a.swarm.TabChosenByUser = false
						a.swarm.SyncFromDiskWithWorkspace(sid, a.opts.HomeDir, a.opts.BrainRoots, a.cwd)
						a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
						shots := slices.Clone(a.swarm.Screenshots)
						a.mu.Unlock()
						a.requestRedraw()
						if len(shots) > 0 {
							a.ensureSwarmScreenshotBlobsAsync(shots)
						}
					},
				},
				Align: ui.AlignCenter,
				Gap:   ui.GapSM,
				Children: ui.Nodes(
					ui.Icon{Common: ui.Common{Key: "ico", Tone: statusTone}, Name: ui.IconBranch},
					ui.Col{
						Common: ui.Common{Key: "info", Grow: 1},
						Gap:    ui.GapNone,
						Children: ui.Nodes(
							ui.Text{
								Common:   ui.Common{Key: "t"},
								Spans:    []ui.Span{{T: itemTitle, S: "strong"}},
								Wrap:     ui.WrapNone,
								Truncate: ui.TruncateEnd,
							},
							ui.Text{
								Common: ui.Common{Key: "sub"},
								Spans: []ui.Span{
									{T: statusText, S: "muted"},
									{T: fmt.Sprintf(" · %d posts · %s", item.PostCount, formatRelativeSwarmTime(item.UpdatedAt)), S: "dim"},
								},
								Wrap:     ui.WrapNone,
								Truncate: ui.TruncateEnd,
							},
						),
					},
					ui.Button{
						Common: ui.Common{
							Key: "inspect",
							OnClick: func(*tern.Action) {
								a.mu.Lock()
								a.swarm.InspectSessionID = sid
								a.swarm.TabChosenByUser = false
								a.swarm.SyncFromDisk(sid, a.opts.HomeDir, a.opts.BrainRoots)
								a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
								shots := slices.Clone(a.swarm.Screenshots)
								a.mu.Unlock()
								a.requestRedraw()
								if len(shots) > 0 {
									a.ensureSwarmScreenshotBlobsAsync(shots)
								}
							},
						},
						Text:    "Inspect",
						Icon:    ui.IconEye,
						Variant: ui.ButtonDefault,
						Size:    ui.SizeSM,
					},
					ui.Button{
						Common: ui.Common{
							Key: "open",
							OnClick: func(*tern.Action) {
								a.mu.Lock()
								a.swarm.InspectSessionID = ""
								a.closeSwarmWorkspaceLocked()
								a.mu.Unlock()
								a.requestRedraw()
								go a.JumpToSwarmSession(sid, itemTitle)
							},
						},
						Text:    "Open",
						Icon:    ui.IconOpen,
						Variant: ui.ButtonQuiet,
						Size:    ui.SizeSM,
					},
				),
			})
		}

		kids = append(kids, ui.Card{
			Common:   ui.Common{Key: "recent_card", Role: "tagy.swarm.recent.card"},
			Head:     ui.Spans(ui.Span{T: "Recent Local Swarms", S: "strong"}),
			Meta:     ui.T(fmt.Sprintf("%d found", len(sw.RecentSwarms))),
			Icon:     ui.IconHistory,
			Children: ui.Nodes(ui.Col{Common: ui.Common{Key: "list"}, Gap: ui.GapXS, Children: rows}),
		})
	}

	return ui.Scroll{
		Common:  ui.Common{Key: "empty_scroll", Grow: 1},
		Variant: ui.ScrollFade,
		Children: ui.Nodes(
			ui.Col{
				Common:   ui.Common{Key: "empty_wrap", Role: "tagy.swarm.overview"},
				Gap:      ui.GapLG,
				Children: kids,
			},
		),
	}
}

// buildSwarmOverviewTabLocked renders the Agy App-grade Overview canvas:
// Goal Hero + Ring Progress, Attention Callouts, Workstream Thread Grid,
// Screenshot Timeline, and Recent Board Highlights.
func (a *App) buildSwarmOverviewTabLocked() tern.Element {
	sw := &a.swarm
	working := sw.WorkingCount()
	waiting := sw.WaitingCount()
	doneWorkers := sw.DoneWorkerCount()
	totalWorkers := 0
	for _, m := range sw.Members {
		if m.Role != "coordinator" {
			totalWorkers++
		}
	}
	completion := 0.0
	if totalWorkers > 0 {
		completion = float64(doneWorkers) / float64(totalWorkers)
	}

	// 1. Goal Hero
	goalTitle := firstNonEmptyStr(sw.Plan.Goal.Title, sw.Title, "Parallel Swarm Coordination")
	goalLine := firstNonEmptyStr(
		sw.Plan.Goal.Line,
		fmt.Sprintf("%d agents collaborating across %d board posts.", len(sw.Members), len(sw.Posts)),
	)

	var heroEyebrow []tern.Element
	if working > 0 {
		heroEyebrow = append(heroEyebrow,
			ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerOrbit},
			ui.Text{Common: ui.Common{Key: "st"}, Spans: []ui.Span{{T: "IN PROGRESS", S: "accent strong"}}},
		)
	} else if totalWorkers > 0 && doneWorkers == totalWorkers {
		heroEyebrow = append(heroEyebrow,
			ui.Icon{Common: ui.Common{Key: "ok", Tone: ui.ToneSuccess}, Name: ui.IconCheck},
			ui.Text{Common: ui.Common{Key: "st"}, Spans: []ui.Span{{T: "COMPLETE", S: "success strong"}}},
		)
	} else {
		heroEyebrow = append(heroEyebrow,
			ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneInfo}, Name: ui.IconCompass},
			ui.Text{Common: ui.Common{Key: "st"}, Spans: []ui.Span{{T: "COORDINATING", S: "info strong"}}},
		)
	}
	if !sw.CreatedAt.IsZero() {
		if age := a.liveAgeMsLocked("swarm:hero:"+sw.watchedSessionID, sw.CreatedAt); age != nil {
			heroEyebrow = append(heroEyebrow,
				ui.Text{Common: ui.Common{Key: "sep"}, Spans: []ui.Span{{T: "·", S: "dim"}}},
				ui.Elapsed{Common: ui.Common{Key: "el"}, Age: *age, Format: ui.ElapsedShort},
			)
		}
	}

	ringTone := ui.ToneAccent
	if completion >= 1.0 && totalWorkers > 0 {
		ringTone = ui.ToneSuccess
	}
	heroCard := ui.Col{
		Common: ui.Common{Key: "hero", Role: "tagy.swarm.hero"},
		Gap:    ui.GapMD,
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "top"},
				Align:  ui.AlignCenter,
				Gap:    ui.GapLG,
				Children: ui.Nodes(
					ui.Col{
						Common: ui.Common{Key: "copy", Grow: 1},
						Gap:    ui.GapXS,
						Children: ui.Nodes(
							ui.Row{Common: ui.Common{Key: "eyebrow"}, Align: ui.AlignCenter, Gap: ui.GapXS, Children: heroEyebrow},
							ui.Text{
								Common: ui.Common{Key: "gt", Role: "tagy.swarm.hero.title"},
								Spans:  []ui.Span{{T: goalTitle, S: "title strong"}},
							},
							ui.Text{
								Common: ui.Common{Key: "gl", Role: "tagy.swarm.hero.line"},
								Spans:  []ui.Span{{T: goalLine, S: "muted"}},
							},
						),
					},
					ui.Meter{
						Common: ui.Common{
							Key:   "ring",
							Tone:  ringTone,
							Title: fmt.Sprintf("%d of %d workers completed", doneWorkers, totalWorkers),
						},
						Value: &completion,
						Style: ui.MeterRing,
						Size:  ui.SizeMD,
						Label: ui.Spans(ui.Span{T: fmt.Sprintf("%.0f%%", completion*100), S: "strong"}),
						Total: ui.T(fmt.Sprintf("%d/%d", doneWorkers, totalWorkers)),
					},
				),
			},
			ui.Stats{
				Common: ui.Common{Key: "stats"},
				Items: []ui.Stat{
					{Label: ui.T("Working"), Value: ui.T(fmt.Sprintf("%d", working)), Tone: toneIfPositive(working, ui.ToneAccent, ui.ToneMuted)},
					{Label: ui.T("Waiting"), Value: ui.T(fmt.Sprintf("%d", waiting)), Tone: toneIfPositive(waiting, ui.ToneInfo, ui.ToneMuted)},
					{Label: ui.T("Completed"), Value: ui.T(fmt.Sprintf("%d", doneWorkers)), Tone: toneIfPositive(doneWorkers, ui.ToneSuccess, ui.ToneMuted)},
					{Label: ui.T("Board Posts"), Value: ui.T(fmt.Sprintf("%d", len(sw.Posts))), Sub: ui.T(fmt.Sprintf("seq #%d", sw.LatestSeq))},
				},
			},
		),
	}

	sections := []tern.Element{heroCard}

	// 2. Needs Attention callout strip (only when blockers/defects exist).
	if len(sw.Attention) > 0 {
		var alertRows []tern.Element
		for _, p := range sw.Attention {
			seq := p.Seq
			alertRows = append(alertRows, ui.Row{
				Common: ui.Common{
					Key:  fmt.Sprintf("att_%d", seq),
					Role: "tagy.swarm.attention.row",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.Tab = SwarmTabBoard
						a.swarm.TabChosenByUser = true
						a.swarm.FilterMember = ""
						a.swarm.FilterKind = SwarmFilterAll
						a.swarm.HighlightSeq = seq
						a.swarm.ExpandedPosts[seq] = true
						a.swarm.Follow = false
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Align: ui.AlignCenter,
				Gap:   ui.GapSM,
				Children: ui.Nodes(
					ui.Badge{Common: ui.Common{Key: "seq", Tone: ui.ToneWarning}, Text: fmt.Sprintf("#%d", seq)},
					ui.Text{Common: ui.Common{Key: "who"}, Spans: []ui.Span{{T: "@" + p.Agent, S: "strong"}}, Wrap: ui.WrapNone},
					ui.Text{
						Common:   ui.Common{Key: "sum", Grow: 1},
						Spans:    []ui.Span{{T: firstLineSummary(p.DisplayText, 110), S: "muted"}},
						Wrap:     ui.WrapNone,
						Truncate: ui.TruncateEnd,
					},
					ui.Text{Common: ui.Common{Key: "tm"}, Spans: []ui.Span{{T: p.Time, S: "dim mono"}}, Wrap: ui.WrapNone},
				),
			})
		}
		sections = append(sections, ui.Card{
			Common:   ui.Common{Key: "attention", Role: "tagy.swarm.attention", Tone: ui.ToneWarning},
			Head:     ui.Spans(ui.Span{T: "Needs Attention", S: "strong"}),
			Meta:     ui.T(fmt.Sprintf("%d recent findings", len(sw.Attention))),
			Icon:     ui.IconWarn,
			Children: ui.Nodes(ui.Col{Common: ui.Common{Key: "rows"}, Gap: ui.GapXS, Children: alertRows}),
		})
	}

	// 3. Workstream Threads Grid
	threadSums, unassigned := sw.ThreadSummaries()
	if len(threadSums) > 0 {
		var threadCards []tern.Element
		for idx, ts := range threadSums {
			threadCards = append(threadCards, a.buildSwarmThreadCardLocked(idx, ts))
		}
		sections = append(sections, ui.Col{
			Common: ui.Common{Key: "threads_sec"},
			Gap:    ui.GapSM,
			Children: ui.Nodes(
				ui.Row{
					Common: ui.Common{Key: "hd", Role: "tagy.swarm.section.head"},
					Align:  ui.AlignCenter,
					Gap:    ui.GapSM,
					Children: ui.Nodes(
						ui.Text{Common: ui.Common{Key: "lbl"}, Spans: []ui.Span{{T: "Workstreams", S: "strong"}}},
						ui.Text{Common: ui.Common{Key: "cnt"}, Spans: []ui.Span{{T: fmt.Sprintf("%d groups", len(threadSums)), S: "dim"}}},
					),
				},
				ui.Col{
					Common:   ui.Common{Key: "grid", Role: "tagy.swarm.threads"},
					Gap:      ui.GapMD,
					Children: threadCards,
				},
			),
		})
	}

	if len(unassigned) > 0 {
		title := "Coordination & Active Agents"
		if len(threadSums) == 0 {
			title = "Swarm Roster"
		}
		var rows []tern.Element
		for _, m := range unassigned {
			rows = append(rows, a.buildSwarmOverviewMemberRowLocked("u_"+sanitizeKey(m.Name), m))
		}
		sections = append(sections, ui.Card{
			Common:   ui.Common{Key: "unassigned", Role: "tagy.swarm.thread.card"},
			Head:     ui.Spans(ui.Span{T: title, S: "strong"}),
			Meta:     ui.T(fmt.Sprintf("%d members", len(unassigned))),
			Icon:     ui.IconUsers,
			Children: ui.Nodes(ui.Col{Common: ui.Common{Key: "list"}, Gap: ui.GapXS, Children: rows}),
		})
	}

	// 4. Screenshot Timeline (per Agy `swarm_pane` spec)
	if len(sw.Screenshots) > 0 {
		sections = append(sections, a.buildSwarmScreenshotTimelineLocked())
	}

	// 5. Recent Board Highlights
	if recentUpdates := a.buildSwarmRecentHighlightsLocked(); recentUpdates != nil {
		sections = append(sections, recentUpdates)
	}

	return ui.Scroll{
		Common:  ui.Common{Key: "ov_scroll", Grow: 1},
		Variant: ui.ScrollFade,
		Children: ui.Nodes(
			ui.Col{
				Common:   ui.Common{Key: "ov_body", Role: "tagy.swarm.overview"},
				Gap:      ui.GapLG,
				Children: sections,
			},
		),
	}
}

func (a *App) buildSwarmThreadCardLocked(idx int, ts SwarmThreadSummary) tern.Element {
	stateText := "Waiting"
	stateTone := ui.ToneMuted
	switch {
	case ts.HasBlocker:
		stateText = "Needs fix"
		stateTone = ui.ToneWarning
	case ts.WorkingCount > 0:
		stateText = fmt.Sprintf("%d working", ts.WorkingCount)
		stateTone = ui.ToneAccent
	case ts.TotalCount > 0 && ts.DoneCount == ts.TotalCount:
		stateText = "Done"
		stateTone = ui.ToneSuccess
	}

	var memberRows []tern.Element
	for _, m := range ts.Members {
		memberRows = append(memberRows, a.buildSwarmOverviewMemberRowLocked("m_"+sanitizeKey(m.Name), m))
	}

	prog := ts.Progress
	var bodyKids []tern.Element
	if ts.Thread.Goal != "" {
		bodyKids = append(bodyKids, ui.Text{
			Common: ui.Common{Key: "goal"},
			Spans:  []ui.Span{{T: ts.Thread.Goal, S: "muted"}},
		})
	}
	if ts.TotalCount > 0 {
		bodyKids = append(bodyKids, ui.Progress{
			Common: ui.Common{Key: "prog", Tone: stateTone},
			Value:  &prog,
			Label:  ui.Spans(ui.Span{T: fmt.Sprintf("%d/%d done", ts.DoneCount, ts.TotalCount), S: "dim mono"}),
		})
	}
	bodyKids = append(bodyKids, ui.Col{
		Common:   ui.Common{Key: "members"},
		Gap:      ui.GapXS,
		Children: memberRows,
	})

	return ui.Card{
		Common: ui.Common{
			Key:  fmt.Sprintf("th_%d_%s", idx, sanitizeKey(ts.Thread.ID)),
			Role: "tagy.swarm.thread.card",
		},
		Head:     ui.Spans(ui.Span{T: firstNonEmptyStr(ts.Thread.Title, ts.Thread.ID), S: "strong"}),
		Icon:     ui.IconLayers,
		End:      ui.Badge{Common: ui.Common{Key: "st", Tone: stateTone}, Text: stateText},
		Children: bodyKids,
	}
}

func (a *App) buildSwarmOverviewMemberRowLocked(key string, m SwarmMember) tern.Element {
	workerName := m.Name
	tone := swarmMemberTone(m)
	act := a.swarm.WorkerActivities[m.ConversationID]

	topKids := []tern.Element{
		ui.Avatar{
			Common:  ui.Common{Key: "av"},
			Variant: ui.AvatarSquare,
			Size:    ui.SizeXS,
			Text:    strings.ToUpper(m.Name),
			Seed:    m.Name,
			Status:  tone,
		},
		ui.Text{
			Common: ui.Common{Key: "nm"},
			Spans:  []ui.Span{{T: "@" + m.Name, S: "strong"}},
			Wrap:   ui.WrapNone,
		},
	}
	if mdl := compactSwarmModelBadge(m.Model); mdl != "" {
		topKids = append(topKids, ui.Badge{Common: ui.Common{Key: "mdl"}, Text: mdl})
	}
	if m.WorkspaceMode != "" && m.WorkspaceMode != "inherit" {
		topKids = append(topKids, ui.Badge{Common: ui.Common{Key: "ws", Tone: ui.ToneInfo}, Text: m.WorkspaceMode})
	}
	topKids = append(topKids, ui.Row{Common: ui.Common{Key: "sp", Grow: 1}})
	switch {
	case m.Status == "working":
		topKids = append(topKids, ui.Spinner{Common: ui.Common{Key: "run", Tone: ui.ToneAccent}, Style: ui.SpinnerDots})
	case m.HasDonePost:
		topKids = append(topKids, ui.Badge{Common: ui.Common{Key: "dn", Tone: ui.ToneSuccess}, Text: "done"})
	case m.HasBlocker:
		topKids = append(topKids, ui.Badge{Common: ui.Common{Key: "bk", Tone: ui.ToneWarning}, Text: "review"})
	case m.Killed:
		topKids = append(topKids, ui.Text{Common: ui.Common{Key: "kl"}, Spans: []ui.Span{{T: "retired", S: "dim"}}, Wrap: ui.WrapNone})
	default:
		topKids = append(topKids, ui.Text{Common: ui.Common{Key: "wt"}, Spans: []ui.Span{{T: m.Status, S: "dim"}}, Wrap: ui.WrapNone})
	}

	colKids := []tern.Element{
		ui.Row{Common: ui.Common{Key: "top"}, Align: ui.AlignCenter, Gap: ui.GapXS, Children: topKids},
	}
	if m.Task != "" {
		colKids = append(colKids, ui.Text{
			Common: ui.Common{Key: "task"},
			Spans:  []ui.Span{{T: m.Task, S: "muted"}},
			Lines:  2,
		})
	}

	// Live activity line (active tool from transcript.jsonl or latest board update).
	if m.Status == "working" && act != nil && act.CurrentTool != "" {
		liveLine := act.CurrentTool
		if act.CurrentTarget != "" {
			liveLine += " · " + act.CurrentTarget
		}
		colKids = append(colKids, ui.Row{
			Common: ui.Common{Key: "live"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapXS,
			Children: ui.Nodes(
				ui.Icon{Common: ui.Common{Key: "ic", Tone: ui.ToneAccent}, Name: ui.IconActivity},
				ui.Text{
					Common:   ui.Common{Key: "tx", Grow: 1},
					Spans:    []ui.Span{{T: liveLine, S: "accent mono"}},
					Wrap:     ui.WrapNone,
					Truncate: ui.TruncateEnd,
				},
			),
		})
	} else if m.LastPostLine != "" {
		colKids = append(colKids, ui.Row{
			Common: ui.Common{Key: "last"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapXS,
			Children: ui.Nodes(
				ui.Text{
					Common:   ui.Common{Key: "tx", Grow: 1},
					Spans:    []ui.Span{{T: m.LastPostLine, S: "dim"}},
					Wrap:     ui.WrapNone,
					Truncate: ui.TruncateEnd,
				},
				ui.Text{
					Common: ui.Common{Key: "tm"},
					Spans:  []ui.Span{{T: m.LastPostTime, S: "dim mono"}},
					Wrap:   ui.WrapNone,
				},
			),
		})
	}

	return ui.Col{
		Common: ui.Common{
			Key:   key,
			Role:  "tagy.swarm.thread.member",
			Title: "Inspect @" + workerName + " live activity",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.swarm.SelectedAgent = workerName
				a.swarm.Tab = SwarmTabAgents
				a.swarm.TabChosenByUser = true
				a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Gap:      ui.GapXS,
		Children: colKids,
	}
}

func (a *App) buildSwarmScreenshotTimelineLocked() tern.Element {
	sw := &a.swarm
	var cards []tern.Element
	for i, sh := range sw.Screenshots {
		idx := i
		var mediaNode tern.Element
		if sh.BlobID != "" {
			mediaNode = ui.Image{
				Common: ui.Common{Key: "img", Role: "tagy.swarm.shot.img"},
				Blob:   sh.BlobID,
				Alt:    sh.Caption,
				W:      float64(sh.Width),
				H:      float64(sh.Height),
				Path:   sh.Path,
			}
		} else {
			mediaNode = ui.Media{
				Common: ui.Common{Key: "img", Role: "tagy.swarm.shot.img"},
				Path:   sh.Path,
			}
		}
		cards = append(cards, ui.Col{
			Common: ui.Common{
				Key:   sh.ID,
				Role:  "tagy.swarm.shot.card",
				Title: "Open screenshot #" + fmt.Sprintf("%d", sh.Seq) + " full size",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.LightboxIndex = idx
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Gap: ui.GapXS,
			Children: ui.Nodes(
				mediaNode,
				ui.Text{
					Common: ui.Common{Key: "cap"},
					Spans:  []ui.Span{{T: sh.Caption, S: "strong"}},
					Lines:  2,
				},
				ui.Text{
					Common: ui.Common{Key: "meta"},
					Spans: []ui.Span{
						{T: "@" + sh.Agent, S: "accent"},
						{T: fmt.Sprintf(" · #%d · %s", sh.Seq, sh.Time), S: "dim mono"},
					},
					Wrap: ui.WrapNone,
				},
			),
		})
	}

	return ui.Col{
		Common: ui.Common{Key: "shots_sec"},
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "hd", Role: "tagy.swarm.section.head"},
				Align:  ui.AlignCenter,
				Gap:    ui.GapSM,
				Children: ui.Nodes(
					ui.Icon{Common: ui.Common{Key: "ico", Tone: ui.ToneInfo}, Name: ui.IconImage},
					ui.Text{Common: ui.Common{Key: "lbl"}, Spans: []ui.Span{{T: "Screenshot Timeline", S: "strong"}}},
					ui.Badge{Common: ui.Common{Key: "cnt"}, Text: fmt.Sprintf("%d captures", len(sw.Screenshots))},
				),
			},
			ui.Row{
				Common:   ui.Common{Key: "gallery", Role: "tagy.swarm.shots"},
				Gap:      ui.GapMD,
				Wrap:     true,
				Children: cards,
			},
		),
	}
}

func (a *App) buildSwarmRecentHighlightsLocked() tern.Element {
	sw := &a.swarm
	var recent []SwarmPost
	for i := len(sw.Posts) - 1; i >= 0 && len(recent) < 4; i-- {
		if strings.EqualFold(sw.Posts[i].Kind, "brief") {
			continue
		}
		recent = append(recent, sw.Posts[i])
	}
	if len(recent) == 0 {
		for i := len(sw.Posts) - 1; i >= 0 && len(recent) < 3; i-- {
			recent = append(recent, sw.Posts[i])
		}
	}
	if len(recent) == 0 {
		return nil
	}

	var rows []tern.Element
	for _, p := range recent {
		seq := p.Seq
		badge := tern.Element(nil)
		if p.Done {
			badge = ui.Badge{Common: ui.Common{Key: "b", Tone: ui.ToneSuccess}, Text: "done"}
		} else if p.Blocked {
			badge = ui.Badge{Common: ui.Common{Key: "b", Tone: ui.ToneWarning}, Text: "attention"}
		} else if p.Kind == "brief" {
			badge = ui.Badge{Common: ui.Common{Key: "b", Tone: ui.ToneInfo}, Text: "brief"}
		}
		headRow := []tern.Element{
			ui.Avatar{Common: ui.Common{Key: "av"}, Variant: ui.AvatarSquare, Size: ui.SizeXS, Text: strings.ToUpper(p.Agent), Seed: p.Agent},
			ui.Text{Common: ui.Common{Key: "who"}, Spans: []ui.Span{{T: "@" + p.Agent, S: "strong"}}, Wrap: ui.WrapNone},
			ui.Text{Common: ui.Common{Key: "seq"}, Spans: []ui.Span{{T: fmt.Sprintf("#%d", seq), S: "dim mono"}}, Wrap: ui.WrapNone},
		}
		if badge != nil {
			headRow = append(headRow, badge)
		}
		headRow = append(headRow,
			ui.Row{Common: ui.Common{Key: "sp", Grow: 1}},
			ui.Text{Common: ui.Common{Key: "tm"}, Spans: []ui.Span{{T: p.Time, S: "dim mono"}}, Wrap: ui.WrapNone},
		)
		rows = append(rows, ui.Col{
			Common: ui.Common{
				Key:  fmt.Sprintf("hl_%d", seq),
				Role: "tagy.swarm.highlight.row",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Tab = SwarmTabBoard
					a.swarm.TabChosenByUser = true
					a.swarm.FilterMember = ""
					a.swarm.FilterKind = SwarmFilterAll
					a.swarm.HighlightSeq = seq
					a.swarm.ExpandedPosts[seq] = true
					a.swarm.Follow = false
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Gap: ui.GapXS,
			Children: ui.Nodes(
				ui.Row{Common: ui.Common{Key: "top"}, Align: ui.AlignCenter, Gap: ui.GapXS, Children: headRow},
				ui.Text{
					Common: ui.Common{Key: "sum"},
					Spans:  []ui.Span{{T: firstLineSummary(p.DisplayText, 160), S: "muted"}},
					Lines:  2,
				},
			),
		})
	}

	return ui.Card{
		Common: ui.Common{Key: "recent_posts", Role: "tagy.swarm.thread.card"},
		Head:   ui.Spans(ui.Span{T: "Recent Board Activity", S: "strong"}),
		Icon:   ui.IconMessage,
		End: ui.Button{
			Common: ui.Common{
				Key: "all_board",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Tab = SwarmTabBoard
					a.swarm.TabChosenByUser = true
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Open Board",
			Icon:    ui.IconArrowRight,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		},
		Children: ui.Nodes(ui.Col{Common: ui.Common{Key: "rows"}, Gap: ui.GapXS, Children: rows}),
	}
}

// buildSwarmBoardTabLocked renders the modern Slack/Agy-style collaborative
// message stream with collapsible Roster sidebar, rich `ui.Message` cards,
// smart long-post folding, category/search filters, and inline Quick Reply.
func (a *App) buildSwarmBoardTabLocked() tern.Element {
	sw := &a.swarm
	vis := sw.FilteredPosts()

	// 1. Top Filter & Search Toolbar (fixed key path `board_root.toolbar.search`)
	filterKind := firstNonEmptyStr(sw.FilterKind, SwarmFilterAll)
	sidebarTitle := "Hide agents sidebar ([)"
	if sw.RosterCollapsed {
		sidebarTitle = "Show agents sidebar ([)"
	}

	toolbarKids := []tern.Element{
		ui.Button{
			Common: ui.Common{
				Key:   "toggle_roster",
				Title: sidebarTitle,
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.RosterCollapsed = !a.swarm.RosterCollapsed
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Icon:    ui.IconSidebar,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
			On:      !sw.RosterCollapsed,
		},
		ui.Tabs{
			Common: ui.Common{
				Key: "kind_filter",
				OnSelect: func(ev *tern.Select) {
					a.mu.Lock()
					a.swarm.FilterKind = ev.Item
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Variant: ui.TabsSegmented,
			Active:  filterKind,
			Items: []ui.Tab{
				{ID: SwarmFilterAll, Label: ui.T("All")},
				{ID: SwarmFilterUpdates, Label: ui.T("Updates")},
				{ID: SwarmFilterBriefs, Label: ui.T("Briefs")},
				{ID: SwarmFilterDone, Label: ui.T("Done")},
			},
		},
	}

	if sw.FilterMember != "" {
		toolbarKids = append(toolbarKids, ui.Button{
			Common: ui.Common{
				Key:   "clear_member",
				Title: "Clear agent filter",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.FilterMember = ""
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "@" + sw.FilterMember,
			Icon:    ui.IconX,
			Variant: ui.ButtonDefault,
			Size:    ui.SizeSM,
			On:      true,
		})
	}

	toolbarKids = append(toolbarKids, ui.Row{Common: ui.Common{Key: "sp", Grow: 1}})

	searchText := sw.SearchBuf.String()
	searchCursor := sw.SearchBuf.CursorUTF16()
	toolbarKids = append(toolbarKids,
		ui.Input{
			Common: ui.Common{
				Key:  "search",
				Role: "tagy.swarm.search",
				OnFocus: func(*tern.Focus) {
					a.mu.Lock()
					a.swarm.SearchFocused = true
					a.swarm.ReplyFocused = false
					a.swarm.CloseReplyMentions()
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnEdit: func(ev *tern.Edit) {
					a.mu.Lock()
					if applySingleLineNativeEdit(&a.swarm.SearchBuf, ev) {
						if ev.From != ev.To || ev.Text != "" {
							a.swarm.SearchLastNativeEdit = time.Now()
						}
						a.swarm.SearchFocused = true
						a.swarm.ReplyFocused = false
						a.swarm.CloseReplyMentions()
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnUndo: func(*tern.Undo) {
					a.mu.Lock()
					a.swarm.SearchBuf.Undo()
					a.mu.Unlock()
					a.requestRedraw()
				},
				OnAction: map[string]func(*tern.Action){
					"clear": func(*tern.Action) {
						a.mu.Lock()
						a.swarm.ClearSearchQuery()
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
			},
			Field: ui.Field{
				Text:        searchText,
				Cursor:      &searchCursor,
				Placeholder: ui.T("Filter messages…"),
				Variant:     ui.InputField,
			},
			Icon:  ui.IconSearch,
			Keys:  []string{"/"},
			Clear: searchText != "",
		},
		ui.Button{
			Common: ui.Common{
				Key:   "follow",
				Title: "Auto-scroll to latest posts (f)",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Follow = !a.swarm.Follow
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Live",
			Icon:    ui.IconArrowDown,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
			On:      sw.Follow,
		},
	)

	toolbar := ui.Row{
		Common:   ui.Common{Key: "toolbar", Role: "tagy.swarm.toolbar"},
		Align:    ui.AlignCenter,
		Gap:      ui.GapSM,
		Wrap:     true,
		Children: toolbarKids,
	}

	// 2. Center Area: Collapsible Roster Sidebar + Rich Message Stream
	streamPane := a.buildSwarmMessageStreamLocked(vis)
	var center tern.Element
	if sw.RosterCollapsed {
		center = streamPane
	} else {
		sizes := sw.SplitSizes
		if len(sizes) != 2 {
			sizes = []float64{0.25, 0.75}
		}
		center = ui.Split{
			Common: ui.Common{
				Key:  "split",
				Grow: 1,
				OnChange: func(ev *tern.Change) {
					if raw, ok := ev.Value.([]any); ok && len(raw) == 2 {
						var next []float64
						for _, x := range raw {
							if f, ok := x.(float64); ok {
								next = append(next, f)
							}
						}
						if len(next) == 2 {
							a.mu.Lock()
							a.swarm.SplitSizes = next
							a.mu.Unlock()
						}
					}
				},
			},
			Variant:  ui.SplitHairline,
			Dir:      ui.SplitRow,
			Sizes:    sizes,
			Min:      []ui.Extent{ui.Ch(24), ui.Ch(44)},
			H:        ui.Frac(1),
			Children: ui.Nodes(a.buildSwarmRosterSidebarLocked(), streamPane),
		}
	}

	// 3. Bottom Inline Quick Reply Bar (fixed key path `board_root.reply_bar.reply`)
	replyBar := a.buildSwarmQuickReplyBarLocked()
	boardKids := []tern.Element{toolbar, center}
	if mentions := a.buildSwarmReplyMentionsLocked(); mentions != nil {
		boardKids = append(boardKids, mentions)
	}
	boardKids = append(boardKids, replyBar)

	return ui.Col{
		Common:   ui.Common{Key: "board_root", Role: "tagy.swarm.board.root", Grow: 1},
		Gap:      ui.GapSM,
		Children: boardKids,
	}
}

func (a *App) buildSwarmRosterSidebarLocked() tern.Element {
	sw := &a.swarm
	var activeItems []tern.Element
	var retiredItems []tern.Element

	allSelected := sw.FilterMember == ""
	var allMark ui.Mark
	if allSelected {
		allMark = ui.MarkPick
	}
	items := []tern.Element{
		ui.Row{
			Common: ui.Common{
				Key:  "all_msgs",
				Role: "tagy.swarm.roster.item",
				Mark: allMark,
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.FilterMember = ""
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Align: ui.AlignCenter,
			Gap:   ui.GapSM,
			Children: ui.Nodes(
				ui.Icon{Common: ui.Common{Key: "ico", Tone: ui.ToneAccent}, Name: ui.IconMessage},
				ui.Text{Common: ui.Common{Key: "lbl", Grow: 1}, Spans: []ui.Span{{T: "All messages", S: "strong"}}, Wrap: ui.WrapNone},
				ui.Badge{Common: ui.Common{Key: "cnt"}, Text: fmt.Sprintf("%d", len(sw.Posts))},
			),
		},
	}

	for _, m := range sw.Members {
		el := a.buildSwarmRosterRowLocked(m)
		if m.Killed {
			retiredItems = append(retiredItems, el)
		} else {
			activeItems = append(activeItems, el)
		}
	}

	if len(activeItems) > 0 {
		items = append(items, ui.Text{
			Common: ui.Common{Key: "hd_active", Role: "tagy.swarm.roster.group"},
			Spans:  []ui.Span{{T: fmt.Sprintf("ACTIVE AGENTS · %d", len(activeItems)), S: "dim strong"}},
		})
		items = append(items, activeItems...)
	}

	if len(retiredItems) > 0 {
		chev := ui.IconChevR
		if sw.ShowRetiredRoster {
			chev = ui.IconChev
		}
		items = append(items, ui.Row{
			Common: ui.Common{
				Key:  "hd_retired",
				Role: "tagy.swarm.roster.toggle",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.ShowRetiredRoster = !a.swarm.ShowRetiredRoster
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Align: ui.AlignCenter,
			Gap:   ui.GapXS,
			Children: ui.Nodes(
				ui.Icon{Common: ui.Common{Key: "c", Tone: ui.ToneMuted}, Name: chev},
				ui.Text{
					Common: ui.Common{Key: "lbl"},
					Spans:  []ui.Span{{T: fmt.Sprintf("RETIRED · %d", len(retiredItems)), S: "dim strong"}},
				},
			),
		})
		if sw.ShowRetiredRoster {
			items = append(items, retiredItems...)
		}
	}

	return ui.Scroll{
		Common:  ui.Common{Key: "roster_scroll", Role: "tagy.swarm.roster", Grow: 1},
		Variant: ui.ScrollFade,
		Children: ui.Nodes(
			ui.Col{
				Common:   ui.Common{Key: "roster_col"},
				Gap:      ui.GapXS,
				Children: items,
			},
		),
	}
}

func (a *App) buildSwarmRosterRowLocked(m SwarmMember) tern.Element {
	sw := &a.swarm
	memberName := m.Name
	isFiltered := strings.EqualFold(sw.FilterMember, memberName)
	var mark ui.Mark
	if isFiltered {
		mark = ui.MarkPick
	}

	tone := swarmMemberTone(m)
	act := sw.WorkerActivities[m.ConversationID]

	rowTop := []tern.Element{
		ui.Avatar{
			Common:  ui.Common{Key: "av"},
			Variant: ui.AvatarSquare,
			Size:    ui.SizeXS,
			Text:    strings.ToUpper(m.Name),
			Seed:    m.Name,
			Status:  tone,
		},
		ui.Text{
			Common:   ui.Common{Key: "nm", Grow: 1},
			Spans:    []ui.Span{{T: "@" + m.Name, S: "strong"}},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
		},
	}
	switch {
	case m.Status == "working":
		rowTop = append(rowTop, ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots})
	case m.UnreadCount > 0:
		rowTop = append(rowTop, ui.Badge{Common: ui.Common{Key: "ur", Tone: ui.ToneAccent}, Text: fmt.Sprintf("%d", m.UnreadCount)})
	case m.PostCount > 0:
		rowTop = append(rowTop, ui.Text{Common: ui.Common{Key: "pc"}, Spans: []ui.Span{{T: fmt.Sprintf("%d", m.PostCount), S: "dim mono"}}, Wrap: ui.WrapNone})
	}

	rowTop = append(rowTop, ui.Button{
		Common: ui.Common{
			Key:   "insp",
			Title: "Inspect @" + memberName + " live trace",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.swarm.SelectedAgent = memberName
				a.swarm.Tab = SwarmTabAgents
				a.swarm.TabChosenByUser = true
				a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Icon:    ui.IconActivity,
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	})

	subText := ""
	subStyle := "dim"
	if m.Status == "working" && act != nil && act.CurrentTool != "" {
		subText = act.CurrentTool
		if act.CurrentTarget != "" {
			subText += " · " + act.CurrentTarget
		}
		subStyle = "accent mono"
	} else {
		metaParts := make([]string, 0, 2)
		if mdl := compactSwarmModelBadge(m.Model); mdl != "" {
			metaParts = append(metaParts, mdl)
		}
		if m.WorkspaceMode != "" && m.WorkspaceMode != "inherit" {
			metaParts = append(metaParts, m.WorkspaceMode)
		}
		if len(metaParts) > 0 {
			subText = strings.Join(metaParts, " · ")
		} else {
			subText = firstNonEmptyStr(m.Task, m.Status)
		}
	}

	return ui.Col{
		Common: ui.Common{
			Key:   "r_" + sanitizeKey(memberName),
			Role:  "tagy.swarm.roster.item",
			Mark:  mark,
			Title: "Filter board by @" + memberName + " (click again to clear)",
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				if strings.EqualFold(a.swarm.FilterMember, memberName) {
					a.swarm.FilterMember = ""
				} else {
					a.swarm.FilterMember = memberName
				}
				a.swarm.SelectedAgent = memberName
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Gap: ui.GapNone,
		Children: ui.Nodes(
			ui.Row{Common: ui.Common{Key: "top"}, Align: ui.AlignCenter, Gap: ui.GapXS, Children: rowTop},
			ui.Text{
				Common:   ui.Common{Key: "sub"},
				Spans:    []ui.Span{{T: subText, S: subStyle}},
				Wrap:     ui.WrapNone,
				Truncate: ui.TruncateEnd,
			},
		),
	}
}

func (a *App) buildSwarmMessageStreamLocked(vis []SwarmPost) tern.Element {
	sw := &a.swarm
	if len(vis) == 0 {
		var clearKids []tern.Element
		if sw.FilterMember != "" || sw.FilterKind != SwarmFilterAll || !sw.SearchBuf.Empty() {
			clearKids = append(clearKids, ui.Button{
				Common: ui.Common{
					Key: "reset_filters",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.FilterMember = ""
						a.swarm.FilterKind = SwarmFilterAll
						a.swarm.ClearSearchQuery()
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Text:    "Clear filters",
				Icon:    ui.IconFunnelX,
				Variant: ui.ButtonDefault,
				Size:    ui.SizeSM,
			})
		}
		return ui.Col{
			Common: ui.Common{Key: "stream_empty", Role: "tagy.swarm.stream", Grow: 1},
			Children: ui.Nodes(
				ui.Empty{
					CommonWithoutTitle: ui.CommonWithoutTitle{Key: "empty"},
					Icon:               new(ui.IconMessage),
					Title:              ui.T("No matching board messages"),
					Text:               ui.T("Try switching the filter or clearing your search query."),
					Children:           clearKids,
				},
			),
		}
	}

	pinned := sw.Follow
	var msgNodes []tern.Element
	for i, p := range vis {
		continued := i > 0 &&
			strings.EqualFold(vis[i-1].Agent, p.Agent) &&
			vis[i-1].Kind == p.Kind &&
			!p.Done &&
			!p.Blocked &&
			sw.HighlightSeq != p.Seq
		msgNodes = append(msgNodes, a.buildSwarmMessageCardLocked(p, continued))
	}

	return ui.Scroll{
		Common:   ui.Common{Key: "stream_scroll", Role: "tagy.swarm.stream", Grow: 1},
		Variant:  ui.ScrollFade,
		Stick:    ui.StickEnd,
		Pinned:   &pinned,
		Gap:      ui.GapMD,
		Noun:     ui.Noun{One: "post", Many: "posts"},
		Children: msgNodes,
	}
}

func (a *App) buildSwarmMessageCardLocked(p SwarmPost, continued bool) tern.Element {
	sw := &a.swarm
	seq := p.Seq
	agentName := p.Agent
	fullText := p.Text
	mem, hasMem := sw.MemberByName(agentName)
	var statusDot ui.Tone
	if hasMem {
		statusDot = swarmMemberTone(mem)
	}

	var mark ui.Mark
	if sw.HighlightSeq == seq {
		mark = ui.MarkPick
	}

	var bodyKids []tern.Element

	// Meta chip strip: kind, done/blocked badge, clickable @mentions.
	var metaChips []tern.Element
	if p.Kind == "brief" {
		metaChips = append(metaChips, ui.Badge{Common: ui.Common{Key: "k", Tone: ui.ToneInfo}, Text: "Brief"})
	}
	if p.Done {
		metaChips = append(metaChips, ui.Badge{Common: ui.Common{Key: "d", Tone: ui.ToneSuccess}, Text: "Done"})
	}
	if p.Blocked {
		metaChips = append(metaChips, ui.Badge{Common: ui.Common{Key: "b", Tone: ui.ToneWarning}, Text: "Needs attention"})
	}
	for mi, target := range p.Mentions {
		if mi >= 6 {
			metaChips = append(metaChips, ui.Badge{Common: ui.Common{Key: "more"}, Text: fmt.Sprintf("+%d", len(p.Mentions)-6)})
			break
		}
		targetName := target
		metaChips = append(metaChips, ui.Badge{
			Common: ui.Common{
				Key:   fmt.Sprintf("m_%d", mi),
				Tone:  ui.ToneAccent,
				Title: "Filter board by @" + targetName,
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					if strings.EqualFold(a.swarm.FilterMember, targetName) {
						a.swarm.FilterMember = ""
					} else {
						a.swarm.FilterMember = targetName
					}
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text: "@" + targetName,
		})
	}
	if len(metaChips) > 0 {
		bodyKids = append(bodyKids, ui.Row{
			Common:   ui.Common{Key: "meta", Role: "tagy.swarm.msg.meta"},
			Align:    ui.AlignCenter,
			Gap:      ui.GapXS,
			Wrap:     true,
			Children: metaChips,
		})
	}

	// Smart folding for verbose briefs and long reports so the live feed stays scannable.
	collapseThreshold := 14
	previewLimit := 9
	if p.Kind == "brief" {
		collapseThreshold = 7
		previewLimit = 5
	}
	expanded := sw.ExpandedPosts[seq]
	needsFold := p.LineCount > collapseThreshold || len(p.DisplayText) > 950
	renderText := p.DisplayText
	if needsFold && !expanded {
		renderText = truncateMarkdownPreview(p.DisplayText, previewLimit, 520)
	}
	if strings.TrimSpace(renderText) != "" {
		bodyKids = append(bodyKids, ui.Md{
			Common: ui.Common{Key: "md", Role: "tagy.swarm.msg.body"},
			Text:   renderText,
			Cwd:    a.cwd,
			Icons:  true,
		})
	}

	if needsFold {
		btnText := fmt.Sprintf("Show full message (%d lines)", p.LineCount)
		btnIcon := ui.IconExpand
		if expanded {
			btnText = "Collapse"
			btnIcon = ui.IconShrink
		}
		bodyKids = append(bodyKids, ui.Row{
			Common: ui.Common{Key: "fold_row"},
			Children: ui.Nodes(
				ui.Button{
					Common: ui.Common{
						Key: "fold_btn",
						OnClick: func(*tern.Action) {
							a.mu.Lock()
							if a.swarm.ExpandedPosts == nil {
								a.swarm.ExpandedPosts = make(map[int]bool)
							}
							a.swarm.ExpandedPosts[seq] = !a.swarm.ExpandedPosts[seq]
							a.mu.Unlock()
							a.requestRedraw()
						},
					},
					Text:    btnText,
					Icon:    btnIcon,
					Variant: ui.ButtonQuiet,
					Size:    ui.SizeSM,
				},
			),
		})
	}

	// Inline screenshots attached to this post.
	if len(p.Screenshots) > 0 {
		var shotKids []tern.Element
		for _, sh := range p.Screenshots {
			shotID := sh.ID
			var imgEl tern.Element
			if sh.BlobID != "" {
				imgEl = ui.Image{
					Common: ui.Common{Key: "img", Role: "tagy.swarm.msg.shot.img"},
					Blob:   sh.BlobID,
					Alt:    sh.Caption,
					W:      float64(sh.Width),
					H:      float64(sh.Height),
					Path:   sh.Path,
				}
			} else {
				imgEl = ui.Media{
					Common: ui.Common{Key: "img", Role: "tagy.swarm.msg.shot.img"},
					Path:   sh.Path,
				}
			}
			shotKids = append(shotKids, ui.Col{
				Common: ui.Common{
					Key:   sh.ID,
					Role:  "tagy.swarm.msg.shot",
					Title: "Open screenshot full size",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						for gi, gs := range a.swarm.Screenshots {
							if gs.ID == shotID {
								a.swarm.LightboxIndex = gi
								break
							}
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Gap: ui.GapXS,
				Children: ui.Nodes(
					imgEl,
					ui.Text{Common: ui.Common{Key: "cap"}, Spans: []ui.Span{{T: sh.Caption, S: "dim"}}},
				),
			})
		}
		bodyKids = append(bodyKids, ui.Row{
			Common:   ui.Common{Key: "shots"},
			Gap:      ui.GapSM,
			Wrap:     true,
			Children: shotKids,
		})
	}

	return ui.Message{
		CommonWithoutActions: ui.CommonWithoutActions{
			Key:  fmt.Sprintf("msg_%d", seq),
			Role: "tagy.swarm.msg",
			Mark: mark,
			OnAction: map[string]func(*tern.Action){
				"copy": func(*tern.Action) {
					if err := writeSystemClipboard(fullText); err != nil {
						a.pushToast("error", "Clipboard copy failed: "+err.Error())
					} else {
						a.pushToast("success", fmt.Sprintf("Copied post #%d", seq))
					}
				},
				"reply": func(*tern.Action) {
					a.mu.Lock()
					prefix := "@" + agentName + " "
					curDraft := a.swarm.ReplyDraft()
					if !strings.HasPrefix(curDraft, prefix) {
						a.swarm.SetReplyDraft(prefix + strings.TrimSpace(curDraft))
					}
					a.swarm.ReplyFocused = true
					a.swarm.SearchFocused = false
					a.swarm.CloseReplyMentions()
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
				},
				"inspect": func(*tern.Action) {
					a.mu.Lock()
					a.swarm.SelectedAgent = agentName
					a.swarm.Tab = SwarmTabAgents
					a.swarm.TabChosenByUser = true
					a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, true)
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
		},
		Variant:   ui.MessageFlat,
		Side:      ui.MessageStart,
		Author:    "@" + agentName,
		Time:      fmt.Sprintf("#%d · %s", seq, p.Time),
		Continued: continued,
		Avatar: ui.Avatar{
			Common:  ui.Common{Key: "av"},
			Variant: ui.AvatarSquare,
			Size:    ui.SizeSM,
			Text:    strings.ToUpper(agentName),
			Seed:    agentName,
			Status:  statusDot,
		},
		Actions: []ui.IconAction{
			{Act: "reply", Icon: ui.IconCornerDownRight, Title: "Reply to @" + agentName},
			{Act: "copy", Icon: ui.IconCopy, Title: "Copy post"},
			{Act: "inspect", Icon: ui.IconActivity, Title: "Inspect @" + agentName},
		},
		Children: bodyKids,
	}
}

func (a *App) buildSwarmQuickReplyBarLocked() tern.Element {
	sw := &a.swarm
	if sw.InspectSessionID != "" && sw.InspectSessionID != a.sessionID {
		targetSID := sw.InspectSessionID
		targetTitle := sw.EffectiveTitle()
		return ui.Row{
			Common: ui.Common{Key: "reply_bar", Role: "tagy.swarm.replybar"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapSM,
			Children: ui.Nodes(
				ui.Icon{Common: ui.Common{Key: "ico", Tone: ui.ToneInfo}, Name: ui.IconInfo},
				ui.Text{
					Common: ui.Common{Key: "txt", Grow: 1},
					Spans:  []ui.Span{{T: "Read-only preview of another conversation's swarm.", S: "muted"}},
				},
				ui.Button{
					Common: ui.Common{
						Key: "switch",
						OnClick: func(*tern.Action) {
							a.mu.Lock()
							a.swarm.InspectSessionID = ""
							a.closeSwarmWorkspaceLocked()
							a.mu.Unlock()
							a.requestRedraw()
							go a.JumpToSwarmSession(targetSID, targetTitle)
						},
					},
					Text:    "Switch to Session",
					Icon:    ui.IconOpen,
					Variant: ui.ButtonPrimary,
					Size:    ui.SizeSM,
				},
			),
		}
	}

	replyText := sw.ReplyBuf.String()
	replyCursor := sw.ReplyBuf.CursorUTF16()
	placeholder := "Message swarm coordinator or @worker…"
	if sw.FilterMember != "" {
		placeholder = fmt.Sprintf("Message @%s or swarm…", sw.FilterMember)
	}
	canSend := strings.TrimSpace(replyText) != ""

	var ghost string
	if sw.ReplyFocused && sw.ReplyMentionsOpen() && sw.ReplyBuf.cursor == len(sw.ReplyBuf.text) {
		idx := max(0, min(sw.ReplyMentionSel, len(sw.ReplyMentionItems)-1))
		cand := "@" + sw.ReplyMentionItems[idx].Name
		if tok, _ := sw.ReplyBuf.ActiveToken(); strings.HasPrefix(strings.ToLower(cand), strings.ToLower(tok)) && len(cand) > len(tok) {
			ghost = cand[len(tok):]
		}
	}

	return ui.Row{
		Common: ui.Common{Key: "reply_bar", Role: "tagy.swarm.replybar"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Input{
				Common: ui.Common{
					Key:  "reply",
					Grow: 1,
					OnFocus: func(*tern.Focus) {
						a.mu.Lock()
						a.swarm.ReplyFocused = true
						a.swarm.SearchFocused = false
						a.swarm.RefreshReplyMentions()
						a.forceFocus = true
						a.mu.Unlock()
						a.requestRedraw()
					},
					OnEdit: func(ev *tern.Edit) {
						a.mu.Lock()
						if applySingleLineNativeEdit(&a.swarm.ReplyBuf, ev) {
							if ev.From != ev.To || ev.Text != "" {
								a.swarm.ReplyLastNativeEdit = time.Now()
							}
							a.swarm.ReplyFocused = true
							a.swarm.SearchFocused = false
							a.swarm.ReplyMentionDismissed = false
							a.swarm.RefreshReplyMentions()
						}
						a.mu.Unlock()
						a.requestRedraw()
					},
					OnUndo: func(*tern.Undo) {
						a.mu.Lock()
						a.swarm.ReplyBuf.Undo()
						a.swarm.ReplyMentionDismissed = false
						a.swarm.RefreshReplyMentions()
						a.mu.Unlock()
						a.requestRedraw()
					},
					OnSend: func(ev *tern.Send) {
						a.mu.Lock()
						if a.swarm.ReplyFocused && a.swarm.ReplyMentionsOpen() && (ev.Text == "" || ev.Text == a.swarm.ReplyDraft()) {
							a.swarm.AcceptReplyMention()
							a.forceFocus = true
							a.mu.Unlock()
							a.requestRedraw()
							return
						}
						msg := strings.TrimSpace(firstNonEmptyStr(ev.Text, a.swarm.ReplyDraft()))
						if msg != "" {
							a.swarm.ClearReplyDraft()
							a.swarm.ReplyFocused = false
						}
						a.mu.Unlock()
						if msg != "" {
							a.requestRedraw()
							a.pushToast("info", "Sent message to swarm")
							go a.SubmitPrompt(msg)
						}
					},
					OnAction: map[string]func(*tern.Action){
						"clear": func(*tern.Action) {
							a.mu.Lock()
							a.swarm.ClearReplyDraft()
							a.mu.Unlock()
							a.requestRedraw()
						},
					},
				},
				Field: ui.Field{
					Text:        replyText,
					Cursor:      &replyCursor,
					Decor:       sw.ReplyBuf.Decor(),
					Ghost:       ghost,
					Placeholder: ui.T(placeholder),
					Sendable:    canSend,
					Variant:     ui.InputField,
				},
				Icon:  ui.IconMessage,
				Keys:  []string{"r"},
				Clear: replyText != "",
			},
			ui.Button{
				Common: ui.Common{
					Key: "send",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						msg := strings.TrimSpace(a.swarm.ReplyDraft())
						if msg != "" {
							a.swarm.ClearReplyDraft()
							a.swarm.ReplyFocused = false
						}
						a.mu.Unlock()
						if msg != "" {
							a.requestRedraw()
							a.pushToast("info", "Sent message to swarm")
							go a.SubmitPrompt(msg)
						}
					},
				},
				Text:     "Send",
				Icon:     ui.IconSend,
				Variant:  ui.ButtonPrimary,
				Size:     ui.SizeMD,
				Disabled: disabledIf(!canSend),
			},
		),
	}
}

func (a *App) buildSwarmReplyMentionsLocked() tern.Element {
	sw := &a.swarm
	if !sw.ReplyFocused || !sw.ReplyMentionsOpen() {
		return nil
	}

	selIdx := max(0, min(sw.ReplyMentionSel, len(sw.ReplyMentionItems)-1))
	rows := make([]tern.Element, 0, len(sw.ReplyMentionItems)+1)
	rows = append(rows, ui.Row{
		Common: ui.Common{Key: "head"},
		Align:  ui.AlignCenter,
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Text{
				Common: ui.Common{Key: "lbl", Grow: 1},
				Spans:  []ui.Span{{T: "Mention member", S: "dim strong"}},
			},
			ui.Text{
				Common: ui.Common{Key: "hint"},
				Spans:  []ui.Span{{T: "↑↓ select · Tab/Enter insert · Esc dismiss", S: "dim"}},
				Wrap:   ui.WrapNone,
			},
		),
	})

	for i, m := range sw.ReplyMentionItems {
		idx := i
		memberName := m.Name
		var mark ui.Mark
		if i == selIdx {
			mark = ui.MarkPick
		}
		tone := swarmMemberTone(m)
		rowKids := []tern.Element{
			ui.Avatar{
				Common:  ui.Common{Key: "av"},
				Variant: ui.AvatarSquare,
				Size:    ui.SizeXS,
				Text:    strings.ToUpper(m.Name),
				Seed:    m.Name,
				Status:  tone,
			},
			ui.Text{
				Common: ui.Common{Key: "nm"},
				Spans:  []ui.Span{{T: "@" + m.Name, S: "strong"}},
				Wrap:   ui.WrapNone,
			},
			ui.Badge{Common: ui.Common{Key: "st", Tone: tone}, Text: m.Status},
		}
		if detail := firstNonEmptyStr(m.Task, compactSwarmModelBadge(m.Model), m.Role); detail != "" {
			rowKids = append(rowKids, ui.Text{
				Common:   ui.Common{Key: "det", Grow: 1},
				Spans:    []ui.Span{{T: truncateSingleLine(detail, 72), S: "dim"}},
				Wrap:     ui.WrapNone,
				Truncate: ui.TruncateEnd,
			})
		}
		rows = append(rows, ui.Row{
			Common: ui.Common{
				Key:   "rm_" + sanitizeKey(memberName),
				Role:  "tagy.swarm.roster.item",
				Mark:  mark,
				Title: "Insert @" + memberName,
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.ReplyMentionSel = idx
					a.swarm.AcceptReplyMention()
					a.swarm.ReplyFocused = true
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Align:    ui.AlignCenter,
			Gap:      ui.GapSM,
			Children: rowKids,
		})
	}

	return ui.Col{
		Common:   ui.Common{Key: "reply_mentions", Role: "tagy.swarm.mentions"},
		Gap:      ui.GapXS,
		Children: rows,
	}
}

// buildSwarmAgentsTabLocked renders the dedicated Agents Directory + Live
// Worker Transcript Inspector (`ui.Trace{Variant: ui.TraceRail}`).
func (a *App) buildSwarmAgentsTabLocked() tern.Element {
	sw := &a.swarm
	sizes := sw.AgentSplitSizes
	if len(sizes) != 2 {
		sizes = []float64{0.34, 0.66}
	}

	// Left: Grouped Agent Directory
	var activeRows []tern.Element
	var retiredRows []tern.Element
	for _, m := range sw.Members {
		row := a.buildSwarmAgentDirectoryRowLocked(m)
		if m.Killed {
			retiredRows = append(retiredRows, row)
		} else {
			activeRows = append(activeRows, row)
		}
	}

	var leftItems []tern.Element
	if len(activeRows) > 0 {
		leftItems = append(leftItems, ui.Text{
			Common: ui.Common{Key: "g_act", Role: "tagy.swarm.roster.group"},
			Spans:  []ui.Span{{T: fmt.Sprintf("ACTIVE · %d", len(activeRows)), S: "dim strong"}},
		})
		leftItems = append(leftItems, activeRows...)
	}
	if len(retiredRows) > 0 {
		leftItems = append(leftItems, ui.Text{
			Common: ui.Common{Key: "g_ret", Role: "tagy.swarm.roster.group"},
			Spans:  []ui.Span{{T: fmt.Sprintf("RETIRED · %d", len(retiredRows)), S: "dim strong"}},
		})
		leftItems = append(leftItems, retiredRows...)
	}

	leftPane := ui.Scroll{
		Common:  ui.Common{Key: "agents_list", Role: "tagy.swarm.roster", Grow: 1},
		Variant: ui.ScrollFade,
		Children: ui.Nodes(
			ui.Col{Common: ui.Common{Key: "col"}, Gap: ui.GapXS, Children: leftItems},
		),
	}

	// Right: Selected Worker Live Inspector
	rightPane := a.buildSwarmAgentInspectorLocked()

	return ui.Split{
		Common: ui.Common{
			Key:  "agents_split",
			Grow: 1,
			OnChange: func(ev *tern.Change) {
				if raw, ok := ev.Value.([]any); ok && len(raw) == 2 {
					var next []float64
					for _, x := range raw {
						if f, ok := x.(float64); ok {
							next = append(next, f)
						}
					}
					if len(next) == 2 {
						a.mu.Lock()
						a.swarm.AgentSplitSizes = next
						a.mu.Unlock()
					}
				}
			},
		},
		Variant:  ui.SplitHairline,
		Dir:      ui.SplitRow,
		Sizes:    sizes,
		Min:      []ui.Extent{ui.Ch(28), ui.Ch(48)},
		H:        ui.Frac(1),
		Children: ui.Nodes(leftPane, rightPane),
	}
}

func (a *App) buildSwarmAgentDirectoryRowLocked(m SwarmMember) tern.Element {
	sw := &a.swarm
	memberName := m.Name
	selected := strings.EqualFold(sw.SelectedAgent, memberName)
	var mark ui.Mark
	if selected {
		mark = ui.MarkPick
	}
	tone := swarmMemberTone(m)
	act := sw.WorkerActivities[m.ConversationID]

	topRow := []tern.Element{
		ui.Avatar{
			Common:  ui.Common{Key: "av"},
			Variant: ui.AvatarSquare,
			Size:    ui.SizeSM,
			Text:    strings.ToUpper(m.Name),
			Seed:    m.Name,
			Status:  tone,
		},
		ui.Col{
			Common: ui.Common{Key: "id", Grow: 1},
			Gap:    ui.GapNone,
			Children: ui.Nodes(
				ui.Row{
					Common: ui.Common{Key: "n"},
					Align:  ui.AlignCenter,
					Gap:    ui.GapXS,
					Children: ui.Nodes(
						ui.Text{
							Common:   ui.Common{Key: "nm", Grow: 1},
							Spans:    []ui.Span{{T: "@" + m.Name, S: "strong"}},
							Wrap:     ui.WrapNone,
							Truncate: ui.TruncateEnd,
						},
						ui.Badge{Common: ui.Common{Key: "st", Tone: tone}, Text: m.Status},
					),
				},
				ui.Text{
					Common: ui.Common{Key: "meta"},
					Spans: []ui.Span{
						{T: joinNonEmptyStr(" · ", compactSwarmModelBadge(m.Model), m.WorkspaceMode, fmt.Sprintf("%d posts", m.PostCount)), S: "dim"},
					},
					Wrap:     ui.WrapNone,
					Truncate: ui.TruncateEnd,
				},
			),
		},
	}

	kids := []tern.Element{
		ui.Row{Common: ui.Common{Key: "top"}, Align: ui.AlignCenter, Gap: ui.GapSM, Children: topRow},
	}
	if m.Status == "working" && act != nil && act.CurrentTool != "" {
		toolDesc := act.CurrentTool
		if act.CurrentTarget != "" {
			toolDesc += " · " + act.CurrentTarget
		}
		kids = append(kids, ui.Row{
			Common: ui.Common{Key: "live"},
			Align:  ui.AlignCenter,
			Gap:    ui.GapXS,
			Children: ui.Nodes(
				ui.Spinner{Common: ui.Common{Key: "sp", Tone: ui.ToneAccent}, Style: ui.SpinnerDots},
				ui.Text{
					Common:   ui.Common{Key: "t", Grow: 1},
					Spans:    []ui.Span{{T: toolDesc, S: "accent mono"}},
					Wrap:     ui.WrapNone,
					Truncate: ui.TruncateEnd,
				},
			),
		})
	} else if m.Task != "" {
		kids = append(kids, ui.Text{
			Common:   ui.Common{Key: "task"},
			Spans:    []ui.Span{{T: m.Task, S: "muted"}},
			Wrap:     ui.WrapNone,
			Truncate: ui.TruncateEnd,
		})
	}

	return ui.Col{
		Common: ui.Common{
			Key:  "ag_" + sanitizeKey(memberName),
			Role: "tagy.swarm.agent.row",
			Mark: mark,
			OnClick: func(*tern.Action) {
				a.mu.Lock()
				a.swarm.SelectedAgent = memberName
				a.swarm.SyncWorkerTranscripts(a.opts.HomeDir, a.opts.BrainRoots, false)
				a.mu.Unlock()
				a.requestRedraw()
			},
		},
		Gap:      ui.GapXS,
		Children: kids,
	}
}

func (a *App) buildSwarmAgentInspectorLocked() tern.Element {
	sw := &a.swarm
	m, ok := sw.MemberByName(sw.SelectedAgent)
	if !ok && len(sw.Members) > 0 {
		m = sw.Members[0]
		ok = true
	}
	if !ok {
		return ui.Empty{
			CommonWithoutTitle: ui.CommonWithoutTitle{Key: "no_agent"},
			Icon:               new(ui.IconUser),
			Title:              ui.T("Select an agent"),
			Text:               ui.T("Choose an agent on the left to inspect its live tool trace and board posts."),
		}
	}

	memberName := m.Name
	cid := m.ConversationID
	tone := swarmMemberTone(m)
	act := sw.WorkerActivities[cid]

	// Badges
	badges := []tern.Element{
		ui.Badge{Common: ui.Common{Key: "st", Tone: tone}, Text: m.Status},
		ui.Badge{Common: ui.Common{Key: "role"}, Text: m.Role},
	}
	if mdl := compactSwarmModelBadge(m.Model); mdl != "" {
		badges = append(badges, ui.Badge{Common: ui.Common{Key: "mdl"}, Text: mdl})
	}
	if m.WorkspaceMode != "" {
		badges = append(badges, ui.Badge{Common: ui.Common{Key: "ws", Tone: ui.ToneInfo}, Text: "ws: " + m.WorkspaceMode})
	}

	// Action buttons
	actions := []tern.Element{
		ui.Button{
			Common: ui.Common{
				Key: "msg_worker",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Tab = SwarmTabBoard
					a.swarm.TabChosenByUser = true
					a.swarm.SetReplyDraft("@" + memberName + " ")
					a.swarm.ReplyFocused = true
					a.swarm.SearchFocused = false
					a.forceFocus = true
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Message @" + memberName,
			Icon:    ui.IconMessage,
			Variant: ui.ButtonDefault,
			Size:    ui.SizeSM,
		},
		ui.Button{
			Common: ui.Common{
				Key: "filter_board",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.Tab = SwarmTabBoard
					a.swarm.TabChosenByUser = true
					a.swarm.FilterMember = memberName
					a.mu.Unlock()
					a.requestRedraw()
				},
			},
			Text:    "Filter Board",
			Icon:    ui.IconFunnel,
			Variant: ui.ButtonQuiet,
			Size:    ui.SizeSM,
		},
	}
	if cid != "" && cid != a.sessionID {
		actions = append(actions, ui.Button{
			Common: ui.Common{
				Key: "open_chat",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					a.swarm.InspectSessionID = ""
					a.closeSwarmWorkspaceLocked()
					a.mu.Unlock()
					a.requestRedraw()
					go a.JumpToSwarmSession(cid, "@"+memberName)
				},
			},
			Text:    "Open Session",
			Icon:    ui.IconOpen,
			Keys:    []string{"o"},
			Variant: ui.ButtonPrimary,
			Size:    ui.SizeSM,
		})
	}

	header := ui.Col{
		Common: ui.Common{Key: "head", Role: "tagy.swarm.inspector.head"},
		Gap:    ui.GapSM,
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "id"},
				Align:  ui.AlignCenter,
				Gap:    ui.GapMD,
				Children: ui.Nodes(
					ui.Avatar{
						Common:  ui.Common{Key: "av"},
						Variant: ui.AvatarSquare,
						Size:    ui.SizeMD,
						Text:    strings.ToUpper(m.Name),
						Seed:    m.Name,
						Status:  tone,
					},
					ui.Col{
						Common: ui.Common{Key: "meta", Grow: 1},
						Gap:    ui.GapXS,
						Children: ui.Nodes(
							ui.Text{
								Common: ui.Common{Key: "nm"},
								Spans:  []ui.Span{{T: "@" + m.Name, S: "title strong"}},
							},
							ui.Row{Common: ui.Common{Key: "badges"}, Align: ui.AlignCenter, Gap: ui.GapXS, Wrap: true, Children: badges},
						),
					},
				),
			},
			ui.Row{Common: ui.Common{Key: "acts"}, Align: ui.AlignCenter, Gap: ui.GapSM, Wrap: true, Children: actions},
		),
	}

	// Telemetry Stats
	stepsStr := "—"
	ctxStr := "—"
	lastActStr := firstNonEmptyStr(m.LastPostTime, "—")
	if act != nil {
		if act.Steps > 0 {
			stepsStr = fmt.Sprintf("%d", act.Steps)
		}
		if act.ContextTokens > 0 {
			ctxStr = compactCount(act.ContextTokens) + " tok"
		}
		if act.LastActiveAt != "" {
			lastActStr = act.LastActiveAt
		}
	}
	readSeqStr := "—"
	if m.LastReadSeq > 0 {
		readSeqStr = fmt.Sprintf("#%d / #%d", m.LastReadSeq, sw.LatestSeq)
	}

	stats := ui.Stats{
		Common: ui.Common{Key: "stats"},
		Items: []ui.Stat{
			{Label: ui.T("Steps"), Value: ui.T(stepsStr)},
			{Label: ui.T("Context"), Value: ui.T(ctxStr)},
			{Label: ui.T("Board Posts"), Value: ui.T(fmt.Sprintf("%d", m.PostCount))},
			{Label: ui.T("Read Cursor"), Value: ui.T(readSeqStr), Sub: ui.T("Last active " + lastActStr)},
		},
	}

	inspectorKids := []tern.Element{header, stats}

	// Task + Worktree Info Card
	var infoPairs []ui.Pair
	if m.Task != "" {
		infoPairs = append(infoPairs, ui.Pair{K: ui.T("Task"), V: ui.T(m.Task)})
	}
	for _, th := range sw.Plan.Threads {
		if slices.ContainsFunc(th.Tasks, func(x string) bool { return strings.EqualFold(x, m.Name) }) {
			infoPairs = append(infoPairs, ui.Pair{K: ui.T("Workstream"), V: ui.Spans(ui.Span{T: th.Title, S: "strong"}, ui.Span{T: " — " + th.Goal, S: "muted"})})
			break
		}
	}
	if m.WorkspacePath != "" {
		wsPath := m.WorkspacePath
		infoPairs = append(infoPairs, ui.Pair{
			K: ui.T("Worktree"),
			V: ui.Spans(ui.Span{T: filepath.Base(wsPath) + "  (" + wsPath + ")", S: "path"}),
		})
	}
	if len(infoPairs) > 0 {
		inspectorKids = append(inspectorKids, ui.Card{
			Common:   ui.Common{Key: "info_card", Role: "tagy.swarm.thread.card"},
			Head:     ui.Spans(ui.Span{T: "Assignment & Workspace", S: "strong"}),
			Icon:     ui.IconFolderOpen,
			Children: ui.Nodes(ui.KV{Common: ui.Common{Key: "kv"}, Layout: ui.KVGrid, Items: infoPairs}),
		})
	}

	// Live Tool Trace Rail (from worker `transcript.jsonl`)
	if act != nil && len(act.RecentSteps) > 0 {
		var lines []ui.TraceLine
		for _, st := range act.RecentSteps {
			runSt := ui.Done
			if st.Status == "running" {
				runSt = ui.Running
			} else if st.Status == "error" {
				runSt = ui.Errored
			}
			var targetRich ui.Rich
			if st.Target != "" {
				targetRich = ui.T(st.Target)
			}
			var detailRich ui.Rich
			if st.Time != "" {
				detailRich = ui.Spans(ui.Span{T: fmt.Sprintf("step %d · %s", st.StepIdx, st.Time), S: "dim mono"})
			}
			lines = append(lines, ui.TraceLine{
				ID:     st.ID,
				Icon:   workerStepIcon(st.Tool),
				Title:  ui.T(prettyWorkerToolName(st.Tool)),
				Target: targetRich,
				Detail: detailRich,
				Status: runSt,
			})
		}
		traceStatus := ui.Done
		if m.Status == "working" {
			traceStatus = ui.Running
		}
		inspectorKids = append(inspectorKids, ui.Card{
			Common: ui.Common{Key: "trace_card", Role: "tagy.swarm.thread.card"},
			Head:   ui.Spans(ui.Span{T: "Live Activity Trace", S: "strong"}),
			Meta:   ui.T(fmt.Sprintf("latest %d steps", len(lines))),
			Icon:   ui.IconActivity,
			Status: traceStatus,
			Children: ui.Nodes(
				ui.Trace{
					CommonWithoutTitle: ui.CommonWithoutTitle{Key: "rail"},
					Variant:            ui.TraceRail,
					Status:             traceStatus,
					Lines:              lines,
				},
			),
		})
	} else {
		emptyMsg := "No local transcript found for this agent yet."
		if m.Status == "working" {
			emptyMsg = "Agent is starting up — live tool steps will appear here automatically."
		}
		inspectorKids = append(inspectorKids, ui.Card{
			Common: ui.Common{Key: "trace_empty", Role: "tagy.swarm.thread.card"},
			Head:   ui.Spans(ui.Span{T: "Live Activity Trace", S: "strong"}),
			Icon:   ui.IconActivity,
			Children: ui.Nodes(
				ui.Text{Common: ui.Common{Key: "tx"}, Spans: []ui.Span{{T: emptyMsg, S: "muted"}}},
			),
		})
	}

	// Latest Board Posts by this agent
	var myPosts []SwarmPost
	for i := len(sw.Posts) - 1; i >= 0 && len(myPosts) < 4; i-- {
		if strings.EqualFold(sw.Posts[i].Agent, m.Name) {
			myPosts = append(myPosts, sw.Posts[i])
		}
	}
	if len(myPosts) > 0 {
		var postRows []tern.Element
		for _, p := range myPosts {
			seq := p.Seq
			postRows = append(postRows, ui.Row{
				Common: ui.Common{
					Key:  fmt.Sprintf("mp_%d", seq),
					Role: "tagy.swarm.highlight.row",
					OnClick: func(*tern.Action) {
						a.mu.Lock()
						a.swarm.Tab = SwarmTabBoard
						a.swarm.TabChosenByUser = true
						a.swarm.FilterMember = memberName
						a.swarm.HighlightSeq = seq
						a.swarm.ExpandedPosts[seq] = true
						a.swarm.Follow = false
						a.mu.Unlock()
						a.requestRedraw()
					},
				},
				Align: ui.AlignCenter,
				Gap:   ui.GapSM,
				Children: ui.Nodes(
					ui.Badge{Common: ui.Common{Key: "s"}, Text: fmt.Sprintf("#%d", seq)},
					ui.Text{
						Common:   ui.Common{Key: "t", Grow: 1},
						Spans:    []ui.Span{{T: firstLineSummary(p.DisplayText, 110), S: "muted"}},
						Wrap:     ui.WrapNone,
						Truncate: ui.TruncateEnd,
					},
					ui.Text{Common: ui.Common{Key: "tm"}, Spans: []ui.Span{{T: p.Time, S: "dim mono"}}, Wrap: ui.WrapNone},
				),
			})
		}
		inspectorKids = append(inspectorKids, ui.Card{
			Common:   ui.Common{Key: "posts_card", Role: "tagy.swarm.thread.card"},
			Head:     ui.Spans(ui.Span{T: "Recent Board Posts", S: "strong"}),
			Meta:     ui.T(fmt.Sprintf("%d total", m.PostCount)),
			Icon:     ui.IconMessage,
			Children: ui.Nodes(ui.Col{Common: ui.Common{Key: "rows"}, Gap: ui.GapXS, Children: postRows}),
		})
	}

	return ui.Scroll{
		Common:  ui.Common{Key: "inspector_scroll", Role: "tagy.swarm.inspector", Grow: 1},
		Variant: ui.ScrollFade,
		Children: ui.Nodes(
			ui.Col{
				Common:   ui.Common{Key: "body"},
				Gap:      ui.GapMD,
				Children: inspectorKids,
			},
		),
	}
}

func (a *App) buildSwarmLightboxLocked() tern.Element {
	sw := &a.swarm
	idx := sw.LightboxIndex
	sh := sw.Screenshots[idx]
	total := len(sw.Screenshots)

	return ui.Col{
		Common: ui.Common{Key: "lightbox", Role: "tagy.swarm.lightbox", Grow: 1},
		Gap:    ui.GapMD,
		Children: ui.Nodes(
			ui.Row{
				Common: ui.Common{Key: "bar", Role: "tagy.swarm.toolbar"},
				Align:  ui.AlignCenter,
				Gap:    ui.GapSM,
				Children: ui.Nodes(
					ui.Button{
						Common: ui.Common{
							Key: "back",
							OnClick: func(*tern.Action) {
								a.mu.Lock()
								a.swarm.LightboxIndex = -1
								a.mu.Unlock()
								a.requestRedraw()
							},
						},
						Text:    "Back",
						Icon:    ui.IconBack,
						Keys:    []string{"esc"},
						Variant: ui.ButtonDefault,
						Size:    ui.SizeSM,
					},
					ui.Badge{Common: ui.Common{Key: "cnt"}, Text: fmt.Sprintf("%d / %d", idx+1, total)},
					ui.Text{
						Common: ui.Common{Key: "info", Grow: 1},
						Spans: []ui.Span{
							{T: sh.Caption, S: "strong"},
							{T: fmt.Sprintf("  ·  @%s  ·  #%d  ·  %s", sh.Agent, sh.Seq, sh.Time), S: "muted"},
						},
						Wrap:     ui.WrapNone,
						Truncate: ui.TruncateEnd,
					},
					ui.Button{
						Common: ui.Common{
							Key: "prev",
							OnClick: func(*tern.Action) {
								a.mu.Lock()
								if a.swarm.LightboxIndex > 0 {
									a.swarm.LightboxIndex--
								}
								a.mu.Unlock()
								a.requestRedraw()
							},
						},
						Icon:     ui.IconArrowLeft,
						Keys:     []string{"←"},
						Variant:  ui.ButtonQuiet,
						Size:     ui.SizeSM,
						Disabled: disabledIf(idx <= 0),
					},
					ui.Button{
						Common: ui.Common{
							Key: "next",
							OnClick: func(*tern.Action) {
								a.mu.Lock()
								if a.swarm.LightboxIndex+1 < len(a.swarm.Screenshots) {
									a.swarm.LightboxIndex++
								}
								a.mu.Unlock()
								a.requestRedraw()
							},
						},
						Icon:     ui.IconArrowRight,
						Keys:     []string{"→"},
						Variant:  ui.ButtonQuiet,
						Size:     ui.SizeSM,
						Disabled: disabledIf(idx+1 >= total),
					},
				),
			},
			ui.Col{
				Common: ui.Common{Key: "stage", Role: "tagy.swarm.lightbox.stage", Grow: 1},
				Children: ui.Nodes(
					ui.Media{
						Common: ui.Common{Key: "media", Grow: 1},
						Path:   sh.Path,
					},
				),
			},
		),
	}
}

// JumpToSwarmSession loads a worker or swarm conversation into the main chat view.
func (a *App) JumpToSwarmSession(targetSessionID, label string) {
	sid := strings.TrimSpace(targetSessionID)
	if sid == "" {
		a.pushToast("warning", "Session ID unavailable for "+firstNonEmptyStr(label, "agent"))
		return
	}
	if err := a.ensureConnectedAndLoad(a.ctx, sid); err != nil {
		a.pushToast("error", "Open session failed: "+err.Error())
		return
	}
	a.pushToast("success", "Switched to "+firstNonEmptyStr(label, shortSessionPrefix(sid)))
}

func swarmMemberTone(m SwarmMember) ui.Tone {
	switch m.Status {
	case "working":
		return ui.ToneAccent
	case "waiting":
		if m.HasBlocker {
			return ui.ToneWarning
		}
		if m.HasDonePost {
			return ui.ToneSuccess
		}
		return ui.ToneInfo
	case "stopped":
		return ui.ToneWarning
	default:
		return ui.ToneMuted
	}
}

func swarmMemberAgentState(m SwarmMember) ui.AgentState {
	switch m.Status {
	case "working":
		return ui.AgentRunning
	case "waiting":
		if m.HasDonePost {
			return ui.AgentDone
		}
		return ui.AgentIdle
	case "stopped":
		return ui.AgentParked
	case "killed":
		return ui.AgentDone
	default:
		return ui.AgentIdle
	}
}

func toneIfPositive(n int, positive, zero ui.Tone) ui.Tone {
	if n > 0 {
		return positive
	}
	return zero
}

func disabledIf(cond bool) ui.Disabled {
	if cond {
		return ui.Off
	}
	return ui.Disabled{}
}

func workerStepIcon(tool string) ui.IconName {
	switch strings.ToLower(tool) {
	case "run_command":
		return ui.IconTerminal
	case "read_file", "view_file":
		return ui.IconFile
	case "edit_file", "write_file":
		return ui.IconPen
	case "post_board", "message":
		return ui.IconMessage
	case "read_board":
		return ui.IconInbox
	case "swarm":
		return ui.IconBranch
	case "search_web", "grep_search", "find_by_name":
		return ui.IconSearch
	default:
		return ui.IconWrench
	}
}

func prettyWorkerToolName(tool string) string {
	switch strings.ToLower(tool) {
	case "run_command":
		return "Run command"
	case "read_file", "view_file":
		return "Read file"
	case "edit_file":
		return "Edit file"
	case "write_file":
		return "Write file"
	case "post_board":
		return "Post to board"
	case "read_board":
		return "Read board"
	case "message":
		return "Response"
	default:
		return strings.ReplaceAll(tool, "_", " ")
	}
}

func truncateMarkdownPreview(s string, maxLines, maxChars int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	out := strings.Join(lines, "\n")
	runes := []rune(out)
	if len(runes) > maxChars {
		out = strings.TrimRight(string(runes[:maxChars]), " \t\n") + "…"
	}
	// Close any unclosed fenced code block so Markdown rendering stays pristine.
	if strings.Count(out, "```")%2 == 1 {
		out += "\n```"
	}
	return out
}
