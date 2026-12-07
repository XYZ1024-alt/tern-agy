package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// RunBangShellCommand executes a local `!<command>` directly inside the active
// workspace without consuming an LLM turn, binding the child process via
// `pathutil.BindKillOnClose`, rendering live output in a native `ui.Tool` card,
// and allowing `Esc` / `Ctrl+C` interruption.
func (a *App) RunBangShellCommand(rawCmd string) {
	cmdLine := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rawCmd), "!"))
	if cmdLine == "" {
		return
	}

	now := time.Now()
	cmdCtx, cmdCancel := context.WithCancel(a.ctx)

	a.mu.Lock()
	a.seqCounter++
	tid := fmt.Sprintf("t%d", a.seqCounter)
	toolEntry := &ToolEntry{
		ID:         tid + "_bang",
		Name:       "run_command",
		Title:      cmdLine,
		Kind:       "execute",
		Status:     "in_progress",
		Target:     cmdLine,
		TargetKind: ui.TargetCommand,
		Command:    cmdLine,
		StartedAt:  now,
	}
	turn := &ConversationTurn{
		ID: tid,
		User: &TurnItem{
			ID:        tid + "_u",
			Kind:      ItemUser,
			Text:      "!" + cmdLine,
			StartedAt: now,
		},
		Items: []*TurnItem{{
			ID:        tid + "_it",
			Kind:      ItemTool,
			StartedAt: now,
			Tool:      toolEntry,
		}},
	}
	a.turns = append(a.turns, turn)
	a.running = true
	a.turnStart = now
	a.localCmdCancel = cmdCancel
	a.lastAct = Activity{State: "working"}
	cwd := a.cwd
	a.mu.Unlock()
	a.requestRedraw()

	go func() {
		defer cmdCancel()
		cmd := buildPlatformShellCommand(cmdCtx, cwd, cmdLine)
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw

		const maxBangOutputBytes = 2 * 1024 * 1024 // 2 MiB output cap
		var outBuf bytes.Buffer
		truncated := false
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			chunk := make([]byte, 4096)
			var lastFlush time.Time
			for {
				n, rErr := pr.Read(chunk)
				if n > 0 {
					if outBuf.Len() < maxBangOutputBytes {
						rem := maxBangOutputBytes - outBuf.Len()
						if n > rem {
							outBuf.Write(chunk[:rem])
							truncated = true
						} else {
							outBuf.Write(chunk[:n])
						}
					} else {
						truncated = true
					}
					if time.Since(lastFlush) >= 24*time.Millisecond {
						snapshot := outBuf.String()
						if truncated {
							snapshot += "\n… [output truncated at 2 MiB]"
						}
						a.mu.Lock()
						toolEntry.setOutput(snapshot)
						a.mu.Unlock()
						a.requestRedraw()
						lastFlush = time.Now()
					}
				}
				if rErr != nil {
					return
				}
			}
		}()

		err := cmd.Start()
		if err == nil {
			_ = pathutil.BindKillOnClose(cmd.Process)
			err = cmd.Wait()
		}
		_ = pw.Close()
		<-readDone
		_ = pr.Close()

		ended := time.Now()
		finalOut := outBuf.String()
		if truncated {
			finalOut += "\n… [output truncated at 2 MiB]"
		}

		exitCode := 0
		status := "completed"
		aborted := false
		if err != nil {
			if errors.Is(cmdCtx.Err(), context.Canceled) {
				status = "cancelled"
				aborted = true
			} else {
				status = "failed"
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) {
					exitCode = exitErr.ExitCode()
				} else {
					exitCode = 1
					if finalOut == "" {
						finalOut = err.Error()
					}
				}
			}
		}

		a.mu.Lock()
		toolEntry.setOutput(finalOut)
		toolEntry.Status = status
		toolEntry.EndedAt = ended
		toolEntry.ExitCode = &exitCode
		turn.Footer = &TurnFooter{
			Duration: ended.Sub(now),
			Aborted:  aborted,
		}
		a.localCmdCancel = nil
		a.running = false
		if status == "failed" {
			a.lastAct = Activity{State: "idle"}
		} else {
			a.lastAct = Activity{State: "done"}
		}

		var nextTurn *ConversationTurn
		var nextItem *queuedPrompt
		if !aborted {
			nextTurn, nextItem = a.dequeueNextPromptLocked()
		}
		a.mu.Unlock()
		a.requestRedraw()
		go a.probeGitBranchAsync()

		if nextTurn != nil && nextItem != nil {
			go a.executeTurn(nextTurn, nextItem.Text, nextItem.Images)
		}
	}()
}

func buildPlatformShellCommand(ctx context.Context, cwd, cmdLine string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		if pwsh, err := exec.LookPath("pwsh.exe"); err == nil {
			cmd = pathutil.BackgroundCommandContext(ctx, pwsh, "-NoLogo", "-NoProfile", "-Command", cmdLine)
		} else {
			cmd = pathutil.BackgroundCommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-Command", cmdLine)
		}
	} else {
		sh := firstNonEmptyStr(os.Getenv("SHELL"), "/bin/sh")
		cmd = pathutil.BackgroundCommandContext(ctx, sh, "-c", cmdLine)
	}
	cmd.Dir = filepath.Clean(cwd)
	pathutil.ConfigureProcessGroup(cmd)
	return cmd
}
