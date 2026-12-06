--!strict
-- tern-agy host half: asynchronously checks and builds the `tagy` Go binary
-- into `tern.plugin.data/bin` without blocking Tern's Luau callback budgets,
-- and shares build status + resolved executable paths with window VMs via `tern.kv`.

local IS_WINDOWS = tern.runtime.os == "windows"
local IS_IOS = tern.runtime.os == "ios"
local EXE_SUFFIX = if IS_WINDOWS then ".exe" else ""
local PATH_SEP = if IS_WINDOWS then ";" else ":"

local BIN_DIR = tern.plugin.data .. "/bin"
local SHIM_DIR = tern.plugin.data .. "/shims"
local TAGY_EXE = BIN_DIR .. "/tagy" .. EXE_SUFFIX
local TMP_BUILD_EXE = BIN_DIR .. "/tagy.next" .. EXE_SUFFIX
local SHIM_AGY_EXE = SHIM_DIR .. "/agy" .. EXE_SUFFIX
local INSTALL_CMD_FILE = BIN_DIR .. "/install-tagy.cmd"
local STAMP_FILE = BIN_DIR .. "/build-stamp.txt"

local function fileExistsSafe(p: string): boolean
	if IS_IOS then
		return false
	end
	local ok, exists = pcall(tern.fs.exists, p)
	return ok and exists == true
end

local building = false
local unloaded = false
local cachedTagyPath: string? = if fileExistsSafe(TAGY_EXE) then TAGY_EXE else nil
local cachedShimReady = fileExistsSafe(SHIM_AGY_EXE)
local cachedAgyPath: string? = nil
local cachedAgyVersion: string? = nil
local lastStatusState = "checking"
local lastStatusDetail = "Checking tagy build…"

local function probeAgyVersionAsync(agyBin: string?)
	if IS_IOS or unloaded or agyBin == nil or agyBin == "" then
		return
	end
	pcall(function(): boolean
		tern.process.run({ agyBin, "--version" }, { timeout_ms = 5000 }, function(res: ProcessResult)
			if res.status == 0 then
				local ver = string.match(res.stdout or "", "([%d]+%.[%d]+%.[%d]+[%w%-%.]*)")
				if ver ~= nil and ver ~= "" then
					cachedAgyVersion = ver
				end
			end
		end)
		return true
	end)
end

-- Ensures arbitrary process output (such as localized CP936/GBK error text from
-- Windows `cmd.exe` or system tools) is strictly valid UTF-8 before handing it
-- to Tern's Rust `WidgetView` / `tern.kv` bindings, which reject non-UTF-8 Lua
-- byte strings with `a widget view's 'title' is a string`.
local function sanitizeUtf8(raw: string?): string
	if type(raw) ~= "string" or raw == "" then
		return ""
	end
	local s = string.gsub(raw, "\r\n", "\n")
	s = string.gsub(s, "\r", "\n")
	if utf8.len(s) ~= nil then
		return s
	end
	local out: { string } = {}
	local idx = 1
	local n = #s
	while idx <= n do
		local okLen, invalidPos = utf8.len(s, idx, n)
		if okLen ~= nil then
			table.insert(out, string.sub(s, idx, n))
			break
		end
		local badAt = if type(invalidPos) == "number" and invalidPos >= idx then invalidPos else idx
		if badAt > idx then
			table.insert(out, string.sub(s, idx, badAt - 1))
		end
		table.insert(out, "?")
		idx = badAt + 1
	end
	return table.concat(out, "")
end

local function setBuildState(state: string, binPath: string?, agyPath: string?, detail: string?)
	local cleanDetail = sanitizeUtf8(detail)
	lastStatusState = state
	lastStatusDetail = cleanDetail
	cachedTagyPath = binPath
	cachedAgyPath = agyPath
	pcall(tern.kv.set, "build_state", {
		state = state,
		bin = binPath or "",
		agy = agyPath or "",
		detail = cleanDetail,
		updated_ms = math.floor(tern.now()),
	})
	pcall(tern.chrome.refresh)
end

local function isAbsoluteDir(dir: string): boolean
	if dir == "" then
		return false
	end
	if string.sub(dir, 1, 1) == "/" then
		return true
	end
	if IS_WINDOWS then
		if string.match(dir, "^%a:[/\\]") ~= nil or string.sub(dir, 1, 2) == "\\\\" then
			return true
		end
	end
	return false
end

local function splitPathEnv(raw: string): { string }
	local out: { string } = {}
	local pattern = if IS_WINDOWS then "[^;]+" else "[^:]+"
	for entry in string.gmatch(raw, pattern) do
		local cleaned = entry
		if IS_WINDOWS then
			cleaned = string.gsub(cleaned, '^"(.*)"$', "%1")
		end
		if isAbsoluteDir(cleaned) then
			table.insert(out, cleaned)
		end
	end
	return out
end

local function homeDir(): string
	return tern.getenv("HOME") or tern.getenv("USERPROFILE") or ""
end

local function isInsidePluginData(p: string): boolean
	local cleanP = string.gsub(p, "\\", "/")
	local cleanData = string.gsub(tern.plugin.data, "\\", "/")
	local normP = string.lower(cleanP)
	local normData = string.lower(cleanData)
	return string.sub(normP, 1, #normData) == normData
end

-- Explicitly probe $PATH plus standard GUI-fallback locations required by Guardrail 3:
-- ~/.local/go/bin, /usr/local/go/bin, ~/go/bin, /opt/homebrew/bin, ~/.local/bin,
-- and common Windows Go / Antigravity installation directories.
local function findExecutable(baseName: string, envOverrideName: string, extraDirs: { string }, skipPluginData: boolean): string?
	local override = tern.getenv(envOverrideName)
	if override ~= nil and override ~= "" and tern.fs.exists(override) then
		if not (skipPluginData and isInsidePluginData(override)) then
			return override
		end
	end

	local binName = baseName .. EXE_SUFFIX
	local candidates: { string } = {}
	for _, dir in splitPathEnv(tern.getenv("PATH") or "") do
		if not (skipPluginData and isInsidePluginData(dir)) then
			table.insert(candidates, dir .. "/" .. binName)
		end
	end
	for _, dir in extraDirs do
		if dir ~= "" and not (skipPluginData and isInsidePluginData(dir)) then
			table.insert(candidates, dir .. "/" .. binName)
		end
	end

	for _, candidate in candidates do
		local ok, exists = pcall(tern.fs.exists, candidate)
		if ok and exists then
			return candidate
		end
	end
	return nil
end

local function locateGo(): string?
	local home = homeDir()
	local goroot = tern.getenv("GOROOT") or ""
	local localApp = tern.getenv("LOCALAPPDATA") or ""
	local extras: { string } = {}

	if goroot ~= "" then
		table.insert(extras, goroot .. "/bin")
	end
	if home ~= "" then
		table.insert(extras, home .. "/.local/go/bin")
		table.insert(extras, home .. "/go/bin")
		table.insert(extras, home .. "/.local/bin")
	end
	if IS_WINDOWS then
		table.insert(extras, "C:/Program Files/Go/bin")
		if localApp ~= "" then
			table.insert(extras, localApp .. "/Programs/Go/bin")
		end
	else
		table.insert(extras, "/usr/local/go/bin")
		table.insert(extras, "/opt/homebrew/bin")
		table.insert(extras, "/usr/local/bin")
		table.insert(extras, "/usr/bin")
	end
	return findExecutable("go", "TAGY_GO_BIN", extras, false)
end

local function locateAgy(): string?
	local home = homeDir()
	local localApp = tern.getenv("LOCALAPPDATA") or ""
	local extras: { string } = {}

	if IS_WINDOWS then
		if localApp ~= "" then
			table.insert(extras, localApp .. "/agy/bin")
			table.insert(extras, localApp .. "/Programs/Antigravity/bin")
			table.insert(extras, localApp .. "/Programs/agy/bin")
		end
		if home ~= "" then
			table.insert(extras, home .. "/AppData/Local/agy/bin")
			table.insert(extras, home .. "/.local/bin")
			table.insert(extras, home .. "/go/bin")
		end
	else
		if home ~= "" then
			table.insert(extras, home .. "/.local/bin")
			table.insert(extras, home .. "/.antigravity/bin")
			table.insert(extras, home .. "/go/bin")
			table.insert(extras, home .. "/.local/go/bin")
		end
		table.insert(extras, "/opt/homebrew/bin")
		table.insert(extras, "/usr/local/bin")
		table.insert(extras, "/usr/local/go/bin")
		table.insert(extras, "/usr/bin")
	end
	return findExecutable("agy", "TAGY_AGY_BIN", extras, true)
end

local function collectGoSources(relDir: string, acc: { string })
	local fullDir = tern.plugin.dir .. "/" .. relDir
	local ok, entries = pcall(tern.fs.list, fullDir)
	if not ok or type(entries) ~= "table" then
		return
	end
	for _, entry in entries do
		local relPath = relDir .. "/" .. entry
		if string.sub(entry, -3) == ".go" then
			table.insert(acc, relPath)
		elseif string.find(entry, ".", 1, true) == nil then
			collectGoSources(relPath, acc)
		end
	end
end

local function computeSourceStamp(): string
	local tracked: { string } = { "plugin.toml", "go.mod", "go.sum" }
	collectGoSources("cmd", tracked)
	collectGoSources("internal", tracked)
	table.sort(tracked)

	local parts: { string } = { tern.runtime.os }
	for _, rel in tracked do
		local full = tern.plugin.dir .. "/" .. rel
		if tern.fs.exists(full) then
			local content = tern.fs.read(full, 4 * 1024 * 1024)
			table.insert(parts, rel .. ":" .. tern.sha256(content))
		end
	end
	return tern.sha256(table.concat(parts, "\n"))
end

local function summarizeBuildFailure(out: string): string
	local lines: { string } = {}
	for line in string.gmatch(out, "[^\r\n]+") do
		local trimmed = string.gsub(line, "^%s+", "")
		if trimmed ~= "" then
			table.insert(lines, trimmed)
			if #lines >= 6 then
				break
			end
		end
	end
	if #lines == 0 then
		return "Unknown go build error"
	end
	return table.concat(lines, "\n")
end

local function ensureBinaryAsync(forceRebuild: boolean)
	if IS_IOS or unloaded or building then
		return
	end

	local agyPath = locateAgy()
	if cachedAgyVersion == nil then
		probeAgyVersionAsync(agyPath)
	end
	local okStamp, currentStamp = pcall(computeSourceStamp)
	if not okStamp then
		setBuildState("error", nil, agyPath, "Failed to inspect Go sources: " .. tostring(currentStamp))
		return
	end

	if not forceRebuild and not tern.fs.exists(TMP_BUILD_EXE) and tern.fs.exists(TAGY_EXE) and tern.fs.exists(SHIM_AGY_EXE) and tern.fs.exists(STAMP_FILE) then
		local okRead, savedStamp = pcall(tern.fs.read, STAMP_FILE, 1024)
		if okRead and savedStamp == currentStamp then
			cachedShimReady = true
			setBuildState("ready", TAGY_EXE, agyPath, "tagy is up to date")
			return
		end
	end

	local goBin = locateGo()
	if goBin == nil then
		setBuildState(
			"error",
			nil,
			agyPath,
			"Go toolchain (`go`) not found in PATH or standard locations (~/.local/go/bin, /usr/local/go/bin, C:/Program Files/Go/bin)."
		)
		return
	end

	local okMkdir, mkdirErr = pcall(function(): boolean
		tern.fs.mkdir(BIN_DIR)
		tern.fs.mkdir(SHIM_DIR)
		return true
	end)
	if not okMkdir then
		setBuildState("error", nil, agyPath, "Cannot create plugin bin directory: " .. tostring(mkdirErr))
		return
	end

	building = true
	setBuildState("building", nil, agyPath, "Building tagy Go binary…")

	local goDir = string.match(goBin, "^(.+)[/\\][^/\\]+$") or ""
	local pathParts: { string } = {}
	if goDir ~= "" then
		table.insert(pathParts, goDir)
	end
	local inheritedPath = tern.getenv("PATH") or ""
	if inheritedPath ~= "" then
		table.insert(pathParts, inheritedPath)
	end
	if not IS_WINDOWS then
		table.insert(pathParts, "/opt/homebrew/bin")
		table.insert(pathParts, "/usr/local/bin")
		table.insert(pathParts, "/usr/bin")
		table.insert(pathParts, "/bin")
	end

	local envVars: { [string]: string } = {
		PATH = table.concat(pathParts, PATH_SEP),
	}

	local argv: { string } = { goBin, "build", "-trimpath", "-o", TMP_BUILD_EXE, "./cmd/tagy" }
	local started, spawnErr = pcall(function(): boolean
		tern.process.run(
			argv,
			{
				cwd = tern.plugin.dir,
				env = envVars,
				timeout_ms = 300000,
			},
			function(res: ProcessResult)
				if unloaded then
					building = false
					return
				end
				if res.timed_out then
					building = false
					setBuildState("error", nil, agyPath, "go build timed out after 5 minutes")
					return
				end
				if res.status ~= 0 then
					building = false
					local stderr = sanitizeUtf8(res.stderr)
					local stdout = sanitizeUtf8(res.stdout)
					local combined = if stderr ~= "" then stderr else stdout
					tern.log.error("tagy build failed:\n" .. combined)
					setBuildState("error", nil, agyPath, summarizeBuildFailure(combined))
					return
				end
				if not tern.fs.exists(TMP_BUILD_EXE) then
					building = false
					setBuildState("error", nil, agyPath, "go build exited 0 but binary is missing at " .. TMP_BUILD_EXE)
					return
				end

				-- Atomically install both `bin/tagy` and `shims/agy` from the single build output,
				-- renaming any running `.exe` aside to a timestamped `.old.<ms>` path via an env-driven
				-- batch file on Windows so live sessions and MSVCRT quote escaping never block updates.
				local installArgv: { string }
				local installEnv: { [string]: string } = {}
				if IS_WINDOWS then
					local winScript = string.gsub(INSTALL_CMD_FILE, "/", "\\")
					local stampSuffix = tostring(math.floor(tern.now()))
					local winBinDir = string.gsub(BIN_DIR, "/", "\\")
					local winShimDir = string.gsub(SHIM_DIR, "/", "\\")
					local winTagy = string.gsub(TAGY_EXE, "/", "\\")
					local winShim = string.gsub(SHIM_AGY_EXE, "/", "\\")
					local winTmp = string.gsub(TMP_BUILD_EXE, "/", "\\")
					local batchBody = table.concat({
						"@echo off",
						"chcp 65001 >nul",
						'del /f /q "%TAGY_BIN_DIR%\\*.old*" "%TAGY_SHIM_DIR%\\*.old*" >nul 2>nul',
						'if exist "%TAGY_DST%" move /y "%TAGY_DST%" "%TAGY_OLD_DST%" >nul',
						'if exist "%TAGY_SHIM%" move /y "%TAGY_SHIM%" "%TAGY_OLD_SHIM%" >nul',
						'copy /y "%TAGY_TMP%" "%TAGY_DST%" >nul || exit /b 1',
						'move /y "%TAGY_TMP%" "%TAGY_SHIM%" >nul || exit /b 1',
						'del /f /q "%TAGY_OLD_DST%" "%TAGY_OLD_SHIM%" >nul 2>nul',
						"exit /b 0",
						"",
					}, "\r\n")
					local okWriteScript, writeScriptErr = pcall(tern.fs.write, INSTALL_CMD_FILE, batchBody)
					if not okWriteScript then
						building = false
						setBuildState("error", TAGY_EXE, agyPath, "Failed to write installer script: " .. tostring(writeScriptErr))
						return
					end
					installEnv = {
						TAGY_BIN_DIR = winBinDir,
						TAGY_SHIM_DIR = winShimDir,
						TAGY_TMP = winTmp,
						TAGY_DST = winTagy,
						TAGY_SHIM = winShim,
						TAGY_OLD_DST = winTagy .. ".old." .. stampSuffix,
						TAGY_OLD_SHIM = winShim .. ".old." .. stampSuffix,
					}
					installArgv = { "cmd.exe", "/d", "/c", winScript }
				else
					installArgv = { "/bin/sh", "-c", 'cp -f "$1" "$2" && mv -f "$1" "$3"', "sh", TMP_BUILD_EXE, TAGY_EXE, SHIM_AGY_EXE }
				end

				local okInstall = pcall(function(): boolean
					tern.process.run(
						installArgv,
						{
							cwd = tern.plugin.dir,
							env = installEnv,
							timeout_ms = 15000,
						},
						function(instRes: ProcessResult)
							building = false
							if unloaded then
								return
							end
							if instRes.status ~= 0 or tern.fs.exists(TMP_BUILD_EXE) or not tern.fs.exists(TAGY_EXE) then
								local stderr = sanitizeUtf8(instRes.stderr)
								local stdout = sanitizeUtf8(instRes.stdout)
								local detail = if stderr ~= "" then stderr else stdout
								tern.log.error("tagy install failed (exit " .. tostring(instRes.status) .. "):\n" .. detail)
								setBuildState("error", TAGY_EXE, agyPath, "Failed to install rebuilt binary: " .. summarizeBuildFailure(detail))
								return
							end
							cachedShimReady = tern.fs.exists(SHIM_AGY_EXE)
							pcall(tern.fs.write, STAMP_FILE, currentStamp)
							local freshAgy = locateAgy()
							probeAgyVersionAsync(freshAgy)
							setBuildState("ready", TAGY_EXE, freshAgy, "tagy ready")
						end
					)
					return true
				end)
				if not okInstall then
					building = false
					setBuildState("error", TAGY_EXE, agyPath, "Failed to launch binary installer")
				end
			end
		)
		return true
	end)

	if not started then
		building = false
		setBuildState("error", nil, agyPath, "Failed to start `go build`: " .. tostring(spawnErr))
	end
end

-- Host widget: surfaces build progress or errors across attached windows.
tern.chrome.widget("status", {
	name = "Antigravity Build",
	description = "Shows background build status of the tagy frontend binary",
	icon = "sparkle",
	render = function(_pane: StatusPaneInfo?): WidgetView?
		local cleanTitle = sanitizeUtf8(lastStatusDetail)
		local tooltip: string? = if cleanTitle ~= "" then cleanTitle else nil
		if lastStatusState == "building" then
			return {
				text = "Building tagy…",
				icon = "sparkle",
				tone = "accent",
				title = tooltip,
			}
		elseif lastStatusState == "error" then
			return {
				text = "tagy build failed",
				icon = "x-circle",
				tone = "error",
				title = tooltip,
				command = "plugin.agy.rebuild",
			}
		end
		return nil
	end,
})

-- Fast, zero-I/O spawn hook (<0.1ms):
-- 1. Prepends Tern-only `shims` + `bin` directories to pane PATH so typing `agy`
--    inside any Tern shell opens the native UI directly (just like `omp`), without
--    touching external terminals, user shell profiles, or the real `agy` binary.
-- 2. Passes resolved TAGY_AGY_BIN, TAGY_AGY_VERSION, and TAGY_BIN to panes.
-- 3. Rewrites Command Palette `<tagy> --agent-block` launches to exec directly.
tern.on("spawn", function(spec: SpawnSpec): SpawnSpec?
	if cachedTagyPath ~= nil and cachedTagyPath ~= "" then
		spec.env["TAGY_BIN"] = cachedTagyPath
	end
	if cachedAgyPath ~= nil and cachedAgyPath ~= "" then
		spec.env["TAGY_AGY_BIN"] = cachedAgyPath
	end
	if cachedAgyVersion ~= nil and cachedAgyVersion ~= "" then
		spec.env["TAGY_AGY_VERSION"] = cachedAgyVersion
	end
	if cachedShimReady and tern.getenv("TAGY_NO_SHIM") ~= "1" then
		local shimEntry = if IS_WINDOWS then string.gsub(SHIM_DIR, "/", "\\") else SHIM_DIR
		local binEntry = if IS_WINDOWS then string.gsub(BIN_DIR, "/", "\\") else BIN_DIR
		local pathKey = if IS_WINDOWS then "Path" else "PATH"
		local basePath = ""
		for k, v in spec.env do
			if string.lower(k) == "path" then
				if basePath == "" and v ~= "" then
					basePath = v
				end
				spec.env[k] = nil
			end
		end
		if basePath == "" then
			basePath = tern.getenv("PATH") or tern.getenv("Path") or ""
		end
		local prefix = shimEntry .. PATH_SEP .. binEntry
		if basePath ~= "" then
			if string.sub(string.lower(basePath), 1, #prefix) == string.lower(prefix) then
				spec.env[pathKey] = basePath
			else
				spec.env[pathKey] = prefix .. PATH_SEP .. basePath
			end
		else
			spec.env[pathKey] = prefix
		end
	end

	if cachedTagyPath ~= nil and cachedTagyPath ~= "" and #spec.args > 0 then
		local lastArg = spec.args[#spec.args]
		if string.find(lastArg, "%-%-agent%-block") ~= nil and string.find(lastArg, "tagy") ~= nil then
			local directArgs: { string } = { "--agent-block" }
			if string.find(lastArg, "%-%-continue") ~= nil then
				table.insert(directArgs, "--continue")
			end
			spec.program = cachedTagyPath
			spec.args = directArgs
		end
	end
	return spec
end)

tern.on("unload", function()
	unloaded = true
end)

-- Watch for explicit rebuild requests sent by `window.luau` via `tern.kv`.
local function pollRebuildRequests()
	if unloaded or IS_IOS then
		return
	end
	local ok, req = pcall(tern.kv.get, "rebuild_request")
	if ok and req ~= nil then
		pcall(tern.kv.set, "rebuild_request", nil)
		ensureBinaryAsync(true)
	end
	tern.timer(1500, function()
		pollRebuildRequests()
	end)
end

-- Defer initial source scan + async build off the synchronous load path (Guardrail 3).
pcall(tern.fs.mkdir, tern.plugin.data)
tern.timer(15, function()
	ensureBinaryAsync(false)
	pollRebuildRequests()
end)
