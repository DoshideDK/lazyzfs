package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const yaziPluginDirName = "zfs-restore.yazi"

// YaziRestorePluginScript is the Yazi Lua plugin emitted/installed by `lazyzfs init yazi`.
// Only inside real local ZFS snapshot paths (`/.zfs/snapshot/<snap>/...`) on Linux with
// `lazyzfs` available, pressing `r` confirms and restores selected/hovered items to LIVE
// via `lazyzfs restore`. Everywhere else (macOS, non-ZFS directories, remote VFS, or
// writable ZFS live directories), it falls back cleanly to Yazi's native `rename`.
const YaziRestorePluginScript = `--- @since 25.5.31
-- lazyzfs Yazi plugin: in real local ZFS read-only snapshot paths (/.zfs/snapshot/<snap>/...),
-- pressing r restores selected/hovered items to their corresponding LIVE path via
-- lazyzfs restore. On non-Linux hosts, non-ZFS directories, remote VFS paths, writable
-- ZFS live directories, or machines without lazyzfs, it falls back seamlessly to Yazi's
-- built-in rename.

local function emit(cmd, args)
	if ya.emit then
		ya.emit(cmd, args)
	elseif ya.mgr_emit then
		ya.mgr_emit(cmd, args)
	elseif ya.manager_emit then
		ya.manager_emit(cmd, args)
	end
end

local function is_local_path(path)
	return type(path) == "string" and path:sub(1, 1) == "/"
end

local function url_to_string(u)
	if type(u) == "userdata" or type(u) == "table" then
		local ok, inner = pcall(function()
			return u.url
		end)
		if ok and inner ~= nil then
			return tostring(inner)
		end
	end
	return tostring(u)
end

local function parse_zfs_snapshot_path(path)
	if not is_local_path(path) then
		return nil, nil, nil
	end
	local mountpoint, snap, rel = path:match("^(.+)/%.zfs/snapshot/([^/]+)(.*)$")
	if not mountpoint or not snap or snap == "" then
		return nil, nil, nil
	end
	return mountpoint, snap, rel or ""
end

local function is_inside_zfs_snapshot_dir(path)
	if not is_local_path(path) then
		return false
	end
	return path:find("/%.zfs/snapshot/", 1, false) ~= nil or path:match("/%.zfs/snapshot$") ~= nil
end

local function is_zfs_filesystem(path)
	if not is_local_path(path) then
		return false
	end
	local ok, output = pcall(function()
		return Command("stat"):arg("-f"):arg("-c"):arg("%T:%t"):arg(path):output()
	end)
	if not ok or not output or not output.status or not output.status.success then
		return false
	end
	local out = (output.stdout or ""):lower():gsub("^%s+", ""):gsub("%s+$", "")
	return out:match("^zfs:") ~= nil or out:match(":2fc12fc1$") ~= nil
end

local function has_lazyzfs()
	local ok, status = pcall(function()
		return Command("sh"):arg("-c"):arg("command -v lazyzfs >/dev/null 2>&1"):status()
	end)
	return ok and status ~= nil and status.success == true
end

local collect_state = ya.sync(function()
	local tab = cx.active
	local targets = {}
	for _, u in pairs(tab.selected) do
		local s = url_to_string(u)
		if s ~= "" then
			targets[#targets + 1] = s
		end
	end

	if #targets == 0 then
		local h = tab.current.hovered
		if h then
			local s = url_to_string(h)
			if s ~= "" then
				targets[1] = s
			end
		end
	end

	return targets, tostring(tab.current.cwd)
end)

local function fallback_rename()
	emit("rename", { cursor = "before_ext" })
end

local function notify(msg, level, timeout)
	ya.notify({
		title = "lazyzfs",
		content = msg,
		level = level or "info",
		timeout = timeout or 5,
	})
end

local function format_confirm_body(targets, snap_name, mode)
	local lines = {
		string.format("Snapshot: @%s", snap_name),
		string.format("Mode:     %s%s", string.upper(mode), mode == "hard" and " (with --delete)" or " (keep extra live files)"),
		"",
	}

	local max_show = 3
	if #targets == 1 then
		local mp, _, rel = parse_zfs_snapshot_path(targets[1])
		local live = (mp or "") .. (rel or "")
		lines[#lines + 1] = "Target -> LIVE:"
		lines[#lines + 1] = "  " .. live
	else
		lines[#lines + 1] = string.format("Targets (%d selected) -> LIVE:", #targets)
		for i = 1, math.min(#targets, max_show) do
			local mp, _, rel = parse_zfs_snapshot_path(targets[i])
			local live = (mp or "") .. (rel or "")
			lines[#lines + 1] = "  " .. live
		end
		if #targets > max_show then
			lines[#lines + 1] = string.format("  ... and %d more", #targets - max_show)
		end
	end

	lines[#lines + 1] = ""
	lines[#lines + 1] = "A pre-restore safety snapshot will be created automatically."
	return table.concat(lines, "\n")
end

return {
	entry = function(_, job)
		if ya.target_os and ya.target_os() ~= "linux" then
			return fallback_rename()
		end

		local mode = "hard"
		if job and job.args and job.args[1] then
			local arg = tostring(job.args[1]):lower()
			if arg == "soft" or arg == "hard" then
				mode = arg
			end
		end

		local targets, cwd = collect_state()

		-- Only activate inside real local ZFS snapshot directories with lazyzfs available.
		if not is_inside_zfs_snapshot_dir(cwd) or not is_zfs_filesystem(cwd) or not has_lazyzfs() then
			return fallback_rename()
		end

		if #targets == 0 then
			return notify("No file or directory selected to restore.", "warn", 3)
		end

		local snap_targets = {}
		local first_snap = nil
		for _, p in ipairs(targets) do
			local _, snap = parse_zfs_snapshot_path(p)
			if snap then
				snap_targets[#snap_targets + 1] = p
				if not first_snap then
					first_snap = snap
				end
			end
		end

		if #snap_targets == 0 then
			return notify("Selected item is not inside a ZFS snapshot.", "warn", 3)
		end

		emit("escape", { visual = true })

		local ok = ya.confirm({
			pos = { "center", w = 72, h = 14 },
			title = string.format("Restore to LIVE (%s)?", string.upper(mode)),
			body = ui.Text(format_confirm_body(snap_targets, first_snap, mode)):wrap(ui.Wrap.YES),
		})
		if not ok then
			return
		end

		local cmd = Command("lazyzfs"):arg("restore"):arg("--" .. mode):arg("--")
		for _, p in ipairs(snap_targets) do
			cmd = cmd:arg(p)
		end

		local output, err = cmd:output()
		if not output then
			return notify("Failed to run lazyzfs: " .. tostring(err), "error", 8)
		end
		if not output.status.success then
			local detail = output.stderr
			if not detail or detail == "" then
				detail = output.stdout
			end
			detail = (detail or ("exit code " .. tostring(output.status.code))):gsub("^%s+", ""):gsub("%s+$", "")
			if #detail > 260 then
				detail = detail:sub(1, 260) .. "..."
			end
			return notify("Restore failed: " .. detail, "error", 8)
		end

		emit("escape", { select = true })
		notify(
			string.format("Restored %d item(s) from @%s to LIVE (%s).", #snap_targets, first_snap, mode),
			"info",
			5
		)
	end,
}
`

var (
	reSectionHeader = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*(?:#.*)?$`)
	reSingleRKey    = regexp.MustCompile(`on\s*=\s*(?:"r"|'r'|\[\s*(?:"r"|'r')\s*\])`)
	rePrependStart  = regexp.MustCompile(`^\s*prepend_keymap\s*=\s*\[`)
)

// YaziKeymapEntry returns the single TOML inline-table line for binding `r` to zfs-restore
// on Linux. It guards plugin invocation in shell so shared dotfiles never attempt to load
// zfs-restore.yazi in non-ZFS directories or machines without lazyzfs/plugin installed.
func YaziKeymapEntry(mode string) string {
	pluginCmd := "ya emit plugin zfs-restore"
	desc := "Rename (or hard-restore to LIVE in ZFS snapshots)"
	if mode == "soft" {
		pluginCmd = "ya emit plugin zfs-restore soft"
		desc = "Rename (or soft-restore to LIVE in ZFS snapshots)"
	}
	runCmd := fmt.Sprintf(
		`shell -- case "$PWD" in */.zfs/snapshot|*/.zfs/snapshot/*) case "$(stat -f -c "%%T:%%t" "$PWD" 2>/dev/null)" in zfs:*|*:2fc12fc1|*:2FC12FC1) if command -v lazyzfs >/dev/null 2>&1 && [ -f "${YAZI_CONFIG_HOME:-$HOME/.config/yazi}/plugins/zfs-restore.yazi/main.lua" ]; then %s; exit 0; fi ;; esac ;; esac; ya emit rename --cursor=before_ext`,
		pluginCmd,
	)
	return fmt.Sprintf(`{ on = "r", for = "linux", run = '%s', desc = "%s" }`, runCmd, desc)
}

// YaziKeymapEntries returns the full set of TOML inline-table lines to bind `r`:
// Linux gets the ZFS-guarded dispatcher, while macOS and Windows explicitly retain
// Yazi's native rename (because a `for = "linux"` prepend_keymap entry still shadows
// the built-in `r` binding on non-Linux hosts unless paired with OS fallbacks).
func YaziKeymapEntries(mode string) []string {
	return []string{
		YaziKeymapEntry(mode),
		`{ on = "r", for = "macos", run = "rename --cursor=before_ext", desc = "Rename selected file(s)" }`,
		`{ on = "r", for = "windows", run = "rename --cursor=before_ext", desc = "Rename selected file(s)" }`,
	}
}

func formatKeymapEntries(indent string, entries []string, trailingComma bool) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		line := indent + e
		if trailingComma || i < len(entries)-1 {
			line += ","
		}
		out[i] = line
	}
	return out
}

// MergeYaziKeymapTOML safely and idempotently merges the zfs-restore `r` keybinding into an
// existing Yazi keymap.toml while preserving all comments, formatting, and existing bindings.
// status is one of: "created", "inserted", "updated", "unchanged".
func MergeYaziKeymapTOML(existing, mode string, force bool) (string, string, error) {
	if mode == "" {
		mode = "hard"
	}
	entries := YaziKeymapEntries(mode)
	entry := entries[0]

	if strings.TrimSpace(existing) == "" {
		out := "[mgr]\n\nprepend_keymap = [\n" + strings.Join(formatKeymapEntries("  ", entries, true), "\n") + "\n]\n"
		return out, "created", nil
	}

	hasTrailingNL := strings.HasSuffix(existing, "\n")
	lines := strings.Split(strings.TrimSuffix(existing, "\n"), "\n")

	// 1. If zfs-restore is already bound, update in place and ensure non-Linux rename fallbacks exist (idempotent).
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(line, "plugin zfs-restore") {
			indent := leadingWhitespace(line)
			hasComma := strings.HasSuffix(strings.TrimRight(stripTOMLComment(line), " \t"), ",")
			wantFirst := indent + entry
			if hasComma {
				wantFirst += ","
			}

			// Determine missing OS fallback entries (macos / windows) in the same section.
			secStart, secEnd := findTOMLSection(lines, "mgr")
			if secStart < 0 {
				secStart, secEnd = findTOMLSection(lines, "manager")
			}
			if secStart < 0 {
				secStart, secEnd = 0, len(lines)
			}
			var missing []string
			for _, fb := range entries[1:] {
				platform := `for = "macos"`
				if strings.Contains(fb, `for = "windows"`) {
					platform = `for = "windows"`
				}
				found := false
				for j := secStart; j < secEnd; j++ {
					code := stripTOMLComment(lines[j])
					if reSingleRKey.MatchString(code) && strings.Contains(code, platform) {
						found = true
						break
					}
				}
				if !found {
					missing = append(missing, fb)
				}
			}

			if line == wantFirst && len(missing) == 0 {
				return existing, "unchanged", nil
			}
			if len(missing) > 0 && !strings.HasSuffix(wantFirst, ",") {
				wantFirst += ","
			}
			lines[i] = wantFirst
			if len(missing) > 0 {
				insert := formatKeymapEntries(indent, missing, hasComma)
				out := make([]string, 0, len(lines)+len(insert))
				out = append(out, lines[:i+1]...)
				out = append(out, insert...)
				out = append(out, lines[i+1:]...)
				lines = out
			}
			return joinLines(lines, hasTrailingNL), "updated", nil
		}
	}

	// 2. Locate [mgr] (or legacy [manager]) section bounds [secStart, secEnd).
	secStart, secEnd := findTOMLSection(lines, "mgr")
	if secStart < 0 {
		secStart, secEnd = findTOMLSection(lines, "manager")
	}

	if secStart < 0 {
		// No [mgr] section yet: append cleanly at end of file.
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines,
			"[mgr]",
			"prepend_keymap = [",
		)
		lines = append(lines, formatKeymapEntries("  ", entries, true)...)
		lines = append(lines, "]")
		return joinLines(lines, true), "inserted", nil
	}

	// 3. Check if user already explicitly bound single-key `r` inside [mgr].
	for i := secStart + 1; i < secEnd; i++ {
		code := stripTOMLComment(lines[i])
		if reSingleRKey.MatchString(code) {
			if !force {
				return existing, "unchanged", fmt.Errorf(
					"keymap.toml already has a custom binding for key \"r\" on line %d; re-run with --force to replace it",
					i+1,
				)
			}
			indent := leadingWhitespace(lines[i])
			hasComma := strings.HasSuffix(strings.TrimRight(code, " \t"), ",")
			repl := formatKeymapEntries(indent, entries, hasComma)
			out := make([]string, 0, len(lines)-1+len(repl))
			out = append(out, lines[:i]...)
			out = append(out, repl...)
			out = append(out, lines[i+1:]...)
			return joinLines(out, hasTrailingNL), "updated", nil
		}
	}

	// 4. Find `prepend_keymap = [` inside [mgr].
	pkStart := -1
	for i := secStart + 1; i < secEnd; i++ {
		if rePrependStart.MatchString(lines[i]) {
			pkStart = i
			break
		}
	}

	if pkStart < 0 {
		// Section exists without prepend_keymap: insert right after the section header.
		insert := []string{
			"",
			"prepend_keymap = [",
		}
		insert = append(insert, formatKeymapEntries("  ", entries, true)...)
		insert = append(insert, "]")
		out := make([]string, 0, len(lines)+len(insert))
		out = append(out, lines[:secStart+1]...)
		out = append(out, insert...)
		out = append(out, lines[secStart+1:]...)
		return joinLines(out, hasTrailingNL), "inserted", nil
	}

	// 5. Find the matching closing `]` of prepend_keymap.
	closeIdx, sameLineClose := findArrayCloseLine(lines, pkStart, secEnd)
	if closeIdx < 0 {
		return existing, "unchanged", fmt.Errorf("malformed prepend_keymap array in keymap.toml (missing closing ']')")
	}

	if sameLineClose {
		// Handle single-line form: `prepend_keymap = []` or `prepend_keymap = [ { ... } ]`.
		line := lines[pkStart]
		openPos := strings.IndexByte(line, '[')
		closePos := strings.LastIndexByte(line, ']')
		inner := strings.TrimSpace(line[openPos+1 : closePos])
		prefix := line[:openPos+1]
		suffix := line[closePos:]
		var repl []string
		if inner == "" {
			repl = append([]string{prefix}, formatKeymapEntries("  ", entries, true)...)
			repl = append(repl, suffix)
		} else {
			if !strings.HasSuffix(inner, ",") {
				inner += ","
			}
			repl = append([]string{prefix, "  " + inner}, formatKeymapEntries("  ", entries, true)...)
			repl = append(repl, suffix)
		}
		out := make([]string, 0, len(lines)+len(repl))
		out = append(out, lines[:pkStart]...)
		out = append(out, repl...)
		out = append(out, lines[pkStart+1:]...)
		return joinLines(out, hasTrailingNL), "inserted", nil
	}

	// Multi-line prepend_keymap array: detect indentation from existing entries and ensure
	// the last non-comment item has a trailing comma before appending our entries.
	indent := "  "
	lastItemIdx := -1
	for i := closeIdx - 1; i > pkStart; i-- {
		code := strings.TrimSpace(stripTOMLComment(lines[i]))
		if code == "" {
			continue
		}
		if lastItemIdx < 0 {
			lastItemIdx = i
			if ws := leadingWhitespace(lines[i]); ws != "" {
				indent = ws
			}
		}
	}
	if lastItemIdx >= 0 {
		codePart := stripTOMLComment(lines[lastItemIdx])
		trimmedCode := strings.TrimRight(codePart, " \t")
		if trimmedCode != "" && !strings.HasSuffix(trimmedCode, ",") && !strings.HasSuffix(trimmedCode, "[") {
			// Insert comma before any trailing comment.
			commentPart := lines[lastItemIdx][len(codePart):]
			lines[lastItemIdx] = trimmedCode + "," + commentPart
		}
	}

	newLines := formatKeymapEntries(indent, entries, true)
	out := make([]string, 0, len(lines)+len(newLines))
	out = append(out, lines[:closeIdx]...)
	out = append(out, newLines...)
	out = append(out, lines[closeIdx:]...)
	return joinLines(out, hasTrailingNL), "inserted", nil
}

// InstallYaziOptions configures `lazyzfs init yazi --install`.
type InstallYaziOptions struct {
	ConfigDir string
	Mode      string // "hard" (default) or "soft"
	Force     bool
}

// InstallYaziResult reports what InstallYaziPlugin wrote.
type InstallYaziResult struct {
	PluginPath   string
	KeymapPath   string
	KeymapStatus string
}

// ResolveYaziConfigDir returns the Yazi config directory (explicit > $YAZI_CONFIG_HOME > ~/.config/yazi).
func ResolveYaziConfigDir(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if env := strings.TrimSpace(os.Getenv("YAZI_CONFIG_HOME")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "yazi"), nil
}

// InstallYaziPlugin installs plugins/zfs-restore.yazi/main.lua and safely updates keymap.toml.
func InstallYaziPlugin(opts InstallYaziOptions) (InstallYaziResult, error) {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = "hard"
	}
	if mode != "hard" && mode != "soft" {
		return InstallYaziResult{}, fmt.Errorf("invalid restore mode %q (expected hard or soft)", opts.Mode)
	}

	cfgDir, err := ResolveYaziConfigDir(opts.ConfigDir)
	if err != nil {
		return InstallYaziResult{}, err
	}

	pluginDir := filepath.Join(cfgDir, "plugins", yaziPluginDirName)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		return InstallYaziResult{}, fmt.Errorf("create yazi plugin directory %q: %w", pluginDir, err)
	}
	pluginPath := filepath.Join(pluginDir, "main.lua")
	if err := os.WriteFile(pluginPath, []byte(YaziRestorePluginScript), 0o644); err != nil {
		return InstallYaziResult{}, fmt.Errorf("write yazi plugin %q: %w", pluginPath, err)
	}

	keymapPath := filepath.Join(cfgDir, "keymap.toml")
	var existing string
	if data, err := os.ReadFile(keymapPath); err == nil {
		existing = string(data)
	} else if !os.IsNotExist(err) {
		return InstallYaziResult{}, fmt.Errorf("read %q: %w", keymapPath, err)
	}

	updated, status, err := MergeYaziKeymapTOML(existing, mode, opts.Force)
	if err != nil {
		return InstallYaziResult{PluginPath: pluginPath, KeymapPath: keymapPath}, err
	}
	if status != "unchanged" {
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			return InstallYaziResult{}, fmt.Errorf("create yazi config directory %q: %w", cfgDir, err)
		}
		if err := os.WriteFile(keymapPath, []byte(updated), 0o644); err != nil {
			return InstallYaziResult{}, fmt.Errorf("write %q: %w", keymapPath, err)
		}
	}

	return InstallYaziResult{
		PluginPath:   pluginPath,
		KeymapPath:   keymapPath,
		KeymapStatus: status,
	}, nil
}

func runInitYazi(args []string, stdout, stderr io.Writer) int {
	install := false
	pluginOnly := false
	force := false
	mode := "hard"
	configDir := ""

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs init yazi [--install] [--config-dir DIR] [--mode hard|soft] [--force] [--plugin]")
			fmt.Fprintln(stdout, "  Without --install, prints the Yazi plugin and keymap.toml snippet.")
			fmt.Fprintln(stdout, "  With --install, writes plugins/zfs-restore.yazi/main.lua and safely updates keymap.toml.")
			return 0
		case a == "--install":
			install = true
		case a == "--plugin":
			pluginOnly = true
		case a == "--force":
			force = true
		case a == "--hard":
			mode = "hard"
		case a == "--soft":
			mode = "soft"
		case a == "--mode":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "Error: --mode requires hard or soft")
				return 2
			}
			i++
			mode = args[i]
		case strings.HasPrefix(a, "--mode="):
			mode = strings.TrimPrefix(a, "--mode=")
		case a == "--config-dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "Error: --config-dir requires a directory path")
				return 2
			}
			i++
			configDir = args[i]
		case strings.HasPrefix(a, "--config-dir="):
			configDir = strings.TrimPrefix(a, "--config-dir=")
		default:
			fmt.Fprintf(stderr, "Error: unknown flag %q for init yazi\n", a)
			return 2
		}
	}

	if pluginOnly {
		_, _ = io.WriteString(stdout, YaziRestorePluginScript)
		return 0
	}

	if install {
		res, err := InstallYaziPlugin(InstallYaziOptions{
			ConfigDir: configDir,
			Mode:      mode,
			Force:     force,
		})
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Installed Yazi plugin: %s\n", res.PluginPath)
		fmt.Fprintf(stdout, "Updated Yazi keymap:   %s (%s)\n", res.KeymapPath, res.KeymapStatus)
		return 0
	}

	fmt.Fprintln(stdout, "# 1. Run `lazyzfs init yazi --install` to install automatically, or configure manually:")
	fmt.Fprintln(stdout, "# 2. Save plugin to ~/.config/yazi/plugins/zfs-restore.yazi/main.lua:")
	fmt.Fprintln(stdout, "#    lazyzfs init yazi --plugin > ~/.config/yazi/plugins/zfs-restore.yazi/main.lua")
	fmt.Fprintln(stdout, "# 3. Add to [mgr].prepend_keymap in ~/.config/yazi/keymap.toml:")
	for _, line := range formatKeymapEntries("  ", YaziKeymapEntries(mode), true) {
		fmt.Fprintln(stdout, line)
	}
	return 0
}

func findTOMLSection(lines []string, name string) (int, int) {
	start := -1
	for i, line := range lines {
		m := reSectionHeader.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		sec := strings.TrimSpace(m[1])
		if start >= 0 {
			return start, i
		}
		if sec == name {
			start = i
		}
	}
	if start >= 0 {
		return start, len(lines)
	}
	return -1, -1
}

func findArrayCloseLine(lines []string, startLine, endLine int) (int, bool) {
	depth := 0
	inSingle := false
	inDouble := false
	escaped := false

	for i := startLine; i < endLine; i++ {
		line := lines[i]
		for j := 0; j < len(line); j++ {
			ch := line[j]
			if escaped {
				escaped = false
				continue
			}
			if inDouble {
				if ch == '\\' {
					escaped = true
				} else if ch == '"' {
					inDouble = false
				}
				continue
			}
			if inSingle {
				if ch == '\'' {
					inSingle = false
				}
				continue
			}
			switch ch {
			case '#':
				j = len(line) // skip rest of comment line
			case '"':
				inDouble = true
			case '\'':
				inSingle = true
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					return i, i == startLine
				}
			}
		}
	}
	return -1, false
}

func stripTOMLComment(line string) string {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func leadingWhitespace(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

func joinLines(lines []string, trailingNL bool) string {
	out := strings.Join(lines, "\n")
	if trailingNL {
		out += "\n"
	}
	return out
}
