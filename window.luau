--!strict
-- tern-agy window half: registers Command Palette actions that open `tagy`
-- explicitly inside Tern Agent Blocks (Guardrail 2), shows build status in
-- window chrome, and coordinates lazy/post-build launches within the 50ms budget.

local IS_IOS = tern.runtime.os == "ios"
local IS_WINDOWS = tern.runtime.os == "windows"
local EXE_SUFFIX = if IS_WINDOWS then ".exe" else ""
local DEFAULT_TAGY_EXE = tern.plugin.data .. "/bin/tagy" .. EXE_SUFFIX

type BuildState = {
	state: string,
	bin: string,
	agy: string,
	detail: string,
	updated_ms: number,
}

local cachedState: BuildState? = nil
local cachedAtMs = -10000

local function fileExistsSafe(p: string): boolean
	if IS_IOS or p == "" then
		return false
	end
	local ok, exists = pcall(tern.fs.exists, p)
	return ok and exists == true
end

local function readBuildState(force: boolean): BuildState?
	local now = tern.now()
	if not force and cachedState ~= nil and (now - cachedAtMs) < 800 then
		return cachedState
	end
	cachedAtMs = now
	local ok, raw = pcall(tern.kv.get, "build_state")
	if ok and type(raw) == "table" then
		cachedState = {
			state = tostring(raw.state or ""),
			bin = tostring(raw.bin or ""),
			agy = tostring(raw.agy or ""),
			detail = tostring(raw.detail or ""),
			updated_ms = tonumber(raw.updated_ms) or 0,
		}
		return cachedState
	end
	return cachedState
end

local function posixQuote(s: string): string
	return "'" .. string.gsub(s, "'", "'\\''") .. "'"
end

local function psSingleQuote(s: string): string
	return "'" .. string.gsub(s, "'", "''") .. "'"
end

local function cmdDoubleQuote(s: string): string
	return '"' .. string.gsub(s, '"', '\\"') .. '"'
end

-- Formats a shell-safe command line for launching `tagy --agent-block` across
-- PowerShell (`pwsh`/`powershell`), `cmd.exe`, and POSIX shells (`zsh`/`bash`/`fish`).
local function formatLaunchCommand(cx: WindowCx, binPath: string, extraFlags: string): string
	local flags = " --agent-block"
	if extraFlags ~= "" then
		flags = flags .. " " .. extraFlags
	end

	local cleanPath = string.gsub(binPath, "\\", "/")
	if not IS_WINDOWS then
		return posixQuote(cleanPath) .. flags
	end

	-- When the executable path has no whitespace or shell metacharacters, run it
	-- directly without `& '...'` so Tern recognizes `tagy.exe` as the pane's program!
	if string.match(cleanPath, "^[%w%._%-:/]+$") ~= nil then
		return cleanPath .. flags
	end

	local okShell, shellPref = pcall(function()
		return cx.settings:get("shell")
	end)
	local shellLower = if okShell and type(shellPref) == "string" then string.lower(shellPref) else ""
	if string.find(shellLower, "cmd.exe", 1, true) ~= nil or shellLower == "cmd" then
		return cmdDoubleQuote(cleanPath) .. flags
	end
	return "& " .. psSingleQuote(cleanPath) .. flags
end

local function focusedWorkingDir(cx: WindowCx): string
	local focused = cx.session:focused()
	if focused ~= nil then
		local info = cx.session:pane(focused)
		if info ~= nil and info.cwd ~= nil and info.cwd ~= "" then
			return info.cwd
		end
	end
	return tern.getenv("HOME") or tern.getenv("USERPROFILE") or "."
end

-- Guardrail 2: Always open `tagy --agent-block` so `tagy` opens its TSP chat
-- surface with `Chat: true` inside a native Tern Agent Block.
local function launchInAgentBlock(cx: WindowCx, how: "tab" | "split" | "replace_if_alone", extraFlags: string)
	local st = readBuildState(true)
	local override = tern.getenv("TAGY_BIN")
	local binPath = ""
	if override ~= nil and override ~= "" and fileExistsSafe(override) then
		binPath = override
	elseif st ~= nil and st.bin ~= "" and fileExistsSafe(st.bin) then
		binPath = st.bin
	elseif fileExistsSafe(DEFAULT_TAGY_EXE) then
		binPath = DEFAULT_TAGY_EXE
	end

	if binPath == "" then
		if st ~= nil and st.state == "error" then
			cx:toast("error", "Antigravity (tagy) build failed", st.detail)
			return
		end
		cx:toast("info", "Building Antigravity (tagy)…", "Go compilation is running in the background; opening automatically once ready.")
		local attempts = 0
		local function waitAndOpen()
			attempts += 1
			local latest = readBuildState(true)
			if latest ~= nil and latest.state == "ready" and (fileExistsSafe(latest.bin) or fileExistsSafe(DEFAULT_TAGY_EXE)) then
				tern.timer(10, function(freshCx: WindowCx?)
					local targetCx = freshCx or cx
					pcall(launchInAgentBlock, targetCx, how, extraFlags)
				end)
				return
			end
			if latest ~= nil and latest.state == "error" then
				tern.timer(10, function(freshCx: WindowCx?)
					local targetCx = freshCx or cx
					pcall(function()
						targetCx:toast("error", "Antigravity (tagy) build failed", latest.detail)
					end)
				end)
				return
			end
			if attempts < 300 then
				tern.timer(400, function()
					waitAndOpen()
				end)
			end
		end
		tern.timer(400, function()
			waitAndOpen()
		end)
		return
	end

	local cwd = focusedWorkingDir(cx)
	local cmd = formatLaunchCommand(cx, binPath, extraFlags)

	local focused = cx.session:focused()
	if how == "split" and focused ~= nil then
		cx.layout:split(focused, "right", { cwd = cwd, command = cmd })
	else
		cx.layout:new_tab({ cwd = cwd, command = cmd })
	end
end

-- Set crisp sparkle icon on `agy` and `tagy` tabs and panes.
pcall(tern.chrome.program_icon, "agy", "sparkle")
pcall(tern.chrome.program_icon, "agy.exe", "sparkle")
pcall(tern.chrome.program_icon, "tagy", "sparkle")
pcall(tern.chrome.program_icon, "tagy.exe", "sparkle")

-- Show non-intrusive build status in the window status strip while compiling or on failure.
tern.chrome.status(function(_pane: StatusPaneInfo): { StatusSegment }?
	local st = readBuildState(false)
	if st == nil then
		return nil
	end
	if st.state == "building" then
		return {
			{
				text = "Building tagy…",
				icon = "sparkle",
				tone = "accent",
			},
		}
	elseif st.state == "error" then
		return {
			{
				text = "tagy build error",
				icon = "x-circle",
				tone = "error",
				command = "plugin.agy.rebuild",
			},
		}
	end
	return nil
end)

local COMMANDS: { { id: string, title: string, run: (cx: WindowCx) -> () } } = {
	{
		id = "new-chat",
		title = "Antigravity: New Chat",
		run = function(cx: WindowCx)
			launchInAgentBlock(cx, "tab", "")
		end,
	},
	{
		id = "split-chat",
		title = "Antigravity: Split Chat",
		run = function(cx: WindowCx)
			launchInAgentBlock(cx, "split", "")
		end,
	},
	{
		id = "resume-last",
		title = "Antigravity: Resume Last Chat",
		run = function(cx: WindowCx)
			launchInAgentBlock(cx, "split", "--continue")
		end,
	},
	{
		id = "rebuild",
		title = "Antigravity: Rebuild Binary",
		run = function(cx: WindowCx)
			cachedState = nil
			pcall(tern.kv.set, "rebuild_request", math.floor(tern.now()))
			cx:toast("info", "Rebuilding tagy binary…", "Background `go build` queued; existing panes keep running uninterrupted.")
		end,
	},
}

for _, def in COMMANDS do
	local handler = def.run
	tern.command({
		id = def.id,
		title = def.title,
		icon = "sparkle",
		group = "Antigravity",
		available = function(_cx: WindowCx): boolean
			return not IS_IOS
		end,
		run = function(cx: WindowCx)
			handler(cx)
		end,
	})
end
