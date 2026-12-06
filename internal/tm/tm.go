package tm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultSidebarPercent = 28
	minSidebarPercent     = 18
	maxSidebarPercent     = 50
)

// Options configures a Time Machine embedded-Yazi session (`lazyzfs tm`).
type Options struct {
	TargetPath     string
	InitialDir     string // Resolved existing directory for Yazi startup
	SelfBinary     string
	ConfigPath     string
	CWDFile        string
	MockDir        string
	SidebarPercent int
	NoElevate      bool
}

// Run launches Time Machine mode with:
//   - Left pane:  `lazyzfs --tm-sidebar` (snapshot timeline)
//   - Right pane: native `yazi --client-id <id>` (full-featured file explorer & preview)
//
// When already running inside a local tmux session ($TMUX is set), Run splits the current
// tmux window natively with zero nested tmux overhead (preserving outer passthrough, keys,
// and instant startup for zoxide/nvim/shell). Otherwise it creates an ephemeral isolated
// tmux session and tears it down cleanly on exit.
func Run(opts Options) error {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		return fmt.Errorf("tmux is required for Time Machine mode (`lazyzfs tm`), but was not found in PATH")
	}
	yaziBin, err := exec.LookPath("yazi")
	if err != nil {
		return fmt.Errorf("yazi is required for Time Machine mode (`lazyzfs tm`), but was not found in PATH")
	}
	if _, err := exec.LookPath("ya"); err != nil {
		return fmt.Errorf("ya (Yazi CLI) is required for Time Machine sync, but was not found in PATH")
	}

	selfBin := opts.SelfBinary
	if selfBin == "" {
		exe, err := os.Executable()
		if err != nil || exe == "" {
			return fmt.Errorf("resolve lazyzfs executable path: %w", err)
		}
		selfBin = exe
	}

	sidebarPct := normalizeSidebarPercent(opts.SidebarPercent)

	initialDir := opts.InitialDir
	if initialDir == "" {
		initialDir = opts.TargetPath
	}
	if initialDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			initialDir = cwd
		} else {
			initialDir = "."
		}
	}
	yaziTarget := initialDir
	if info, err := os.Stat(initialDir); err == nil && !info.IsDir() {
		initialDir = filepath.Dir(initialDir)
	}

	pid := os.Getpid()
	salt := time.Now().UnixNano() % 100000
	clientID := strconv.FormatUint(uint64(pid)*100000+uint64(salt)+1, 10)

	// Prefer native same-level tmux split when $TMUX is present to avoid nested tmux overhead.
	if os.Getenv("TMUX") != "" {
		return runInOuterTmux(opts, tmuxBin, yaziBin, selfBin, clientID, initialDir, yaziTarget, sidebarPct)
	}
	return runInEphemeralTmux(opts, tmuxBin, yaziBin, selfBin, clientID, initialDir, yaziTarget, sidebarPct, pid, salt)
}

func runInOuterTmux(opts Options, tmuxBin, yaziBin, selfBin, clientID, initialDir, yaziTarget string, sidebarPct int) error {
	currentPane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if currentPane == "" {
		out, err := exec.Command(tmuxBin, "display-message", "-p", "#{pane_id}").Output()
		if err != nil {
			return fmt.Errorf("detect current tmux pane: %w", err)
		}
		currentPane = strings.TrimSpace(string(out))
	}

	sidebarArgs := BuildSidebarArgs(opts, selfBin, clientID, "", currentPane)
	splitArgs := append([]string{
		"split-window", "-hb", "-d",
		"-t", currentPane,
		"-l", fmt.Sprintf("%d%%", sidebarPct),
		"-c", initialDir,
		"-P", "-F", "#{pane_id}",
		"--",
	}, sidebarArgs...)

	splitOut, err := exec.Command(tmuxBin, splitArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("split sidebar pane in current tmux: %w (%s)", err, strings.TrimSpace(string(splitOut)))
	}
	sidebarPane := strings.TrimSpace(string(splitOut))

	defer func() {
		if sidebarPane != "" {
			_ = exec.Command(tmuxBin, "kill-pane", "-t", sidebarPane).Run()
		}
	}()

	// When running inside a remote SSH session's tmux, disable pane-level passthrough while Yazi
	// runs so Yazi's Kitty Graphics APC probes cannot leak through SSH into a local outer tmux/title.
	if IsRemoteSSH(os.Getenv) && currentPane != "" {
		_ = exec.Command(tmuxBin, "set-option", "-pq", "-t", currentPane, "allow-passthrough", "off").Run()
		defer func() {
			_ = exec.Command(tmuxBin, "set-option", "-puq", "-t", currentPane, "allow-passthrough").Run()
		}()
	}

	// Run native Yazi directly in the current pane with full terminal & outer tmux fidelity.
	yaziArgs := BuildYaziArgs(yaziBin, clientID, "", yaziTarget)
	yaziCmd := exec.Command(yaziArgs[0], yaziArgs[1:]...)
	yaziCmd.Dir = initialDir
	yaziCmd.Stdin = os.Stdin
	yaziCmd.Stdout = os.Stdout
	yaziCmd.Stderr = os.Stderr
	return yaziCmd.Run()
}

func runInEphemeralTmux(opts Options, tmuxBin, yaziBin, selfBin, clientID, initialDir, yaziTarget string, sidebarPct, pid int, salt int64) error {
	rightPct := 100 - sidebarPct
	socketName := fmt.Sprintf("lazyzfs-tm-%d-%d", pid, salt)

	tmpDir, err := os.MkdirTemp("", "lazyzfs-tm-*")
	if err != nil {
		return fmt.Errorf("create temp dir for tm session: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	disablePassthrough := ShouldDisablePassthrough(os.Getenv)
	confPath := filepath.Join(tmpDir, "tmux.conf")
	if err := os.WriteFile(confPath, []byte(BuildTmuxConfWithNested(disablePassthrough)), 0o600); err != nil {
		return fmt.Errorf("write ephemeral tmux.conf: %w", err)
	}

	sidebarArgs := BuildSidebarArgs(opts, selfBin, clientID, socketName, "tm:0.1")
	// Do not pass --cwd-file to Yazi directly so pressing 'q' leaves the parent shell's cwd unchanged.
	// Pressing 'Q' from either pane forwards to the sidebar, which writes CWDFile and exits.
	// When nested/SSH, unset TMUX/TMUX_PANE for Yazi so Yazi does NOT run `tmux set -p allow-passthrough on`
	// and unwrap Kitty Graphics APC probes into the outer tmux as garbage window titles.
	yaziArgs := BuildYaziLaunchArgs(yaziBin, clientID, "", yaziTarget, disablePassthrough)

	cleanEnv := StripEnvKey(os.Environ(), "TMUX")

	// Always tear down the ephemeral tmux server on exit to avoid orphan sessions.
	defer func() {
		killCmd := exec.Command(tmuxBin, "-L", socketName, "kill-server")
		killCmd.Env = cleanEnv
		_ = killCmd.Run()
	}()

	// 1. Start detached session with left timeline sidebar (pass argv directly to skip $SHELL -c).
	newSessArgs := append([]string{
		"-L", socketName, "-f", confPath,
		"new-session", "-d", "-s", "tm", "-c", initialDir, "--",
	}, sidebarArgs...)
	newSess := exec.Command(tmuxBin, newSessArgs...)
	newSess.Env = cleanEnv
	if out, err := newSess.CombinedOutput(); err != nil {
		return fmt.Errorf("start ephemeral tmux session: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// 2. Split right pane with native Yazi (pass argv directly to skip $SHELL -c).
	splitArgs := append([]string{
		"-L", socketName,
		"split-window", "-h", "-t", "tm:0", "-p", strconv.Itoa(rightPct),
		"-c", initialDir, "--",
	}, yaziArgs...)
	split := exec.Command(tmuxBin, splitArgs...)
	split.Env = cleanEnv
	if out, err := split.CombinedOutput(); err != nil {
		return fmt.Errorf("split yazi pane: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// 3. Focus right Yazi pane initially (Yazi-centric workflow; [/] still step snapshots).
	focusRight := exec.Command(tmuxBin, "-L", socketName, "select-pane", "-t", "tm:0.1")
	focusRight.Env = cleanEnv
	_ = focusRight.Run()

	// 4. Attach interactively; blocks until either pane exits (pane-exited hook kills server).
	attach := exec.Command(tmuxBin, "-L", socketName, "attach-session", "-t", "tm")
	attach.Env = cleanEnv
	attach.Stdin = os.Stdin
	attach.Stdout = os.Stdout
	attach.Stderr = os.Stderr
	if err := attach.Run(); err != nil {
		// When pane-exited triggers kill-server, tmux attach may exit cleanly or with status 0/1.
		// Only propagate errors if the session never ran properly.
		if _, statErr := os.Stat(confPath); statErr != nil {
			return fmt.Errorf("attach tm session: %w", err)
		}
	}
	return nil
}

// IsInsideMultiplexer reports whether the current process is already running inside an outer
// tmux or GNU screen session (including over SSH where $TMUX is unset but $TERM is tmux-*/screen-*).
func IsInsideMultiplexer(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if getenv("TMUX") != "" || getenv("STY") != "" {
		return true
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	return strings.HasPrefix(term, "tmux") || strings.HasPrefix(term, "screen")
}

// IsRemoteSSH reports whether the current process is running inside an SSH session.
func IsRemoteSSH(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != "" || getenv("SSH_CLIENT") != ""
}

// ShouldDisablePassthrough reports whether tmux allow-passthrough must be kept OFF to prevent
// Yazi's Kitty Graphics APC probes (\x1b_Gi=...,a=q,...\x1b\\) from leaking into an outer tmux
// or SSH terminal title.
func ShouldDisablePassthrough(getenv func(string) string) bool {
	return IsInsideMultiplexer(getenv) || IsRemoteSSH(getenv)
}

// BuildTmuxConf returns an isolated tmux configuration assuming a direct terminal (non-nested).
func BuildTmuxConf() string {
	return BuildTmuxConfWithNested(false)
}

// BuildTmuxConfWithNested returns an isolated tmux configuration that never intercepts outer tmux
// prefixes or Alt+h/j/k/l navigation keys, hides the status bar, eliminates Esc delay,
// disables terminal/window title mutations, enables extended-keys, and only intercepts [ / ] / Q
// when focus is on the sidebar or Yazi itself (passing them through inside nvim, fzf, zoxide, or
// subshells).
//
// CRITICAL: When nested inside an outer tmux/screen or running over SSH, allow-passthrough MUST
// be set OFF synchronously (`set -gq allow-passthrough off`, NEVER async `if-shell -b` which races
// against fast Yazi startup). Otherwise inner tmux unwraps Yazi's DCS tmux passthrough into raw
// Kitty Graphics APC sequences (`\x1b_Gi=...,a=q,...\x1b\\`), leaking garbage into window titles.
func BuildTmuxConfWithNested(nested bool) string {
	passthroughLine := `set -gq allow-passthrough on`
	if nested {
		passthroughLine = `set -gq allow-passthrough off`
	}
	extendedKeysLine := `set -sq extended-keys on`
	extendedKeysFmtLine := `set -gq extended-keys-format csi-u`
	yaziOrSidebarCond := `#{||:#{==:#{pane_index},0},#{==:#{pane_current_command},yazi}}`
	return strings.Join([]string{
		"# Ephemeral lazyzfs Time Machine layout configuration",
		"set -g prefix None",
		"unbind-key -a",
		"set -g status off",
		"set -g set-titles off",
		"set -g allow-rename off",
		"set -g automatic-rename off",
		"set -sg escape-time 0",
		"set -g mouse on",
		"set -g focus-events on",
		`set -g default-terminal "tmux-256color"`,
		`set -ga terminal-overrides ",*:Tc"`,
		`set -g pane-border-style "fg=colour238"`,
		`set -g pane-active-border-style "fg=colour39"`,
		// F6 switches focus between left Timeline and right Yazi without colliding with Alt+hjkl or outer prefix.
		"bind-key -n F6 select-pane -t :.+",
		// [ / ] step to older / newer snapshot only when focus is on sidebar or Yazi (never hijack nvim/fzf/shell).
		fmt.Sprintf("bind-key -n [ if-shell -F '%s' 'send-keys -t tm:0.0 j' 'send-keys ['", yaziOrSidebarCond),
		fmt.Sprintf("bind-key -n ] if-shell -F '%s' 'send-keys -t tm:0.0 k' 'send-keys ]'", yaziOrSidebarCond),
		// Q quits Time Machine and writes CWDFile only when focus is on sidebar or Yazi.
		fmt.Sprintf("bind-key -n Q if-shell -F '%s' 'send-keys -t tm:0.0 Q' 'send-keys Q'", yaziOrSidebarCond),
		// Synchronous passthrough setting: OFF whenever nested or over SSH to prevent Kitty APC leaks.
		passthroughLine,
		extendedKeysLine,
		extendedKeysFmtLine,
		// Exiting either pane cleanly closes the entire Time Machine session.
		`set-hook -g pane-exited "kill-server"`,
		"",
	}, "\n")
}

// BuildSidebarArgs builds the argv for the left-hand lazyzfs timeline sidebar process.
// It always passes --no-elevate so the sidebar runs under the same UID as Yazi and can
// communicate over Yazi's DDS socket (while zfs diff/snapshot still use zfs_sudo="auto").
func BuildSidebarArgs(opts Options, selfBin, clientID, tmuxSocket, tmuxPane string) []string {
	args := []string{
		selfBin,
		"--no-elevate",
		"--tm-sidebar",
		"--tm-yazi-id", clientID,
	}
	if tmuxSocket != "" {
		args = append(args, "--tm-tmux-socket", tmuxSocket)
	}
	if tmuxPane != "" {
		args = append(args, "--tm-tmux-pane", tmuxPane)
	}
	if opts.ConfigPath != "" {
		args = append(args, "--config", opts.ConfigPath)
	}
	if opts.MockDir != "" {
		args = append(args, "--mock", opts.MockDir)
	}
	if opts.CWDFile != "" {
		args = append(args, "--cwd-file", opts.CWDFile)
	}
	if opts.TargetPath != "" {
		args = append(args, opts.TargetPath)
	}
	return args
}

// BuildYaziArgs builds the argv for the right-hand native Yazi instance.
func BuildYaziArgs(yaziBin, clientID, cwdFile, initialDir string) []string {
	args := []string{yaziBin, "--client-id", clientID}
	if cwdFile != "" {
		args = append(args, "--cwd-file", cwdFile)
	}
	if initialDir != "" {
		args = append(args, initialDir)
	}
	return args
}

// BuildYaziLaunchArgs builds the argv for launching Yazi inside the ephemeral tmux pane.
// When unsetTMUX is true (nested tmux/screen or remote SSH), it prefixes `env -u TMUX -u TMUX_PANE`
// so Yazi cannot override our `allow-passthrough off` via `tmux set -p allow-passthrough on` and
// leak raw Kitty Graphics APC probes (\x1b_Gi=...,a=q,...\x1b\\) into the outer tmux title.
func BuildYaziLaunchArgs(yaziBin, clientID, cwdFile, initialDir string, unsetTMUX bool) []string {
	base := BuildYaziArgs(yaziBin, clientID, cwdFile, initialDir)
	if !unsetTMUX {
		return base
	}
	return append([]string{"env", "-u", "TMUX", "-u", "TMUX_PANE"}, base...)
}

// EmitYaziCD sends a DDS `cd` command to the target Yazi instance without restarting it.
func EmitYaziCD(ctx context.Context, clientID, targetDir string) error {
	if clientID == "" || targetDir == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "ya", "emit-to", clientID, "cd", targetDir)
	return cmd.Run()
}

// EmitYaziReveal sends a DDS `reveal` command to the target Yazi instance so it navigates to
// targetPath's parent directory and keeps the cursor hovered precisely on targetPath.
func EmitYaziReveal(ctx context.Context, clientID, targetPath string) error {
	if clientID == "" || targetPath == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "ya", "emit-to", clientID, "reveal", targetPath)
	return cmd.Run()
}

// EmitYaziQuit sends a DDS `quit` command to the target Yazi instance.
func EmitYaziQuit(ctx context.Context, clientID string) error {
	if clientID == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "ya", "emit-to", clientID, "quit")
	return cmd.Run()
}

// FocusRightPane moves focus to the right-hand Yazi pane in either an ephemeral or outer tmux session.
func FocusRightPane(tmuxSocket, tmuxPane string) error {
	var args []string
	if tmuxSocket != "" {
		args = append(args, "-L", tmuxSocket)
	}
	if tmuxPane != "" {
		args = append(args, "select-pane", "-t", tmuxPane)
	} else {
		args = append(args, "select-pane", "-R")
	}
	cmd := exec.Command("tmux", args...)
	if tmuxSocket != "" {
		cmd.Env = StripEnvKey(os.Environ(), "TMUX")
	}
	return cmd.Run()
}

// PaneInfo holds lightweight metadata about the right-hand tmux pane.
type PaneInfo struct {
	PID            int
	CurrentCommand string
	CurrentPath    string
}

// QueryTmuxPane queries the right-hand tmux pane's PID, foreground command, and current path.
func QueryTmuxPane(ctx context.Context, tmuxSocket, tmuxPane string) (PaneInfo, error) {
	if tmuxPane == "" && tmuxSocket == "" {
		return PaneInfo{}, fmt.Errorf("no tmux pane target")
	}
	target := tmuxPane
	if target == "" {
		target = "tm:0.1"
	}
	var args []string
	if tmuxSocket != "" {
		args = append(args, "-L", tmuxSocket)
	}
	args = append(args, "display-message", "-p", "-t", target, "#{pane_pid}\t#{pane_current_command}\t#{pane_current_path}")
	cmd := exec.CommandContext(ctx, "tmux", args...)
	if tmuxSocket != "" {
		cmd.Env = StripEnvKey(os.Environ(), "TMUX")
	}
	out, err := cmd.Output()
	if err != nil {
		return PaneInfo{}, err
	}
	parts := strings.SplitN(strings.TrimRight(string(out), "\r\n"), "\t", 3)
	if len(parts) < 3 {
		return PaneInfo{}, fmt.Errorf("unexpected tmux display-message output: %q", string(out))
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	return PaneInfo{
		PID:            pid,
		CurrentCommand: strings.TrimSpace(parts[1]),
		CurrentPath:    strings.TrimSpace(parts[2]),
	}, nil
}

// CountPaneYaziProcesses counts how many `yazi` processes exist in the process tree rooted at
// rootPID by reading Linux /proc directly (zero subprocess overhead).
func CountPaneYaziProcesses(rootPID int) int {
	if rootPID <= 0 {
		return 0
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	children := make(map[int][]int)
	comm := make(map[int]string)

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		pComm, ppid, ok := parseProcStat(string(data))
		if !ok {
			continue
		}
		comm[pid] = pComm
		children[ppid] = append(children[ppid], pid)
	}

	count := 0
	queue := []int{rootPID}
	visited := make(map[int]bool)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		if comm[cur] == "yazi" {
			count++
		}
		queue = append(queue, children[cur]...)
	}
	return count
}

func parseProcStat(stat string) (comm string, ppid int, ok bool) {
	l := strings.IndexByte(stat, '(')
	r := strings.LastIndexByte(stat, ')')
	if l < 0 || r <= l || r+2 >= len(stat) {
		return "", 0, false
	}
	comm = stat[l+1 : r]
	fields := strings.Fields(stat[r+2:])
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, false
	}
	return comm, ppid, true
}

// YaziEventKind identifies a subscribed Yazi DDS or pane tracking event type.
type YaziEventKind string

const (
	YaziEventCD      YaziEventKind = "cd"
	YaziEventHover   YaziEventKind = "hover"
	YaziEventPaneCWD YaziEventKind = "pane_cwd"
)

// YaziEvent represents a parsed DDS event from `ya sub cd,hover` or a tmux pane cwd update.
type YaziEvent struct {
	Kind     YaziEventKind
	SenderID string
	URL      string
}

type yaURLPayload struct {
	URL string `json:"url"`
}

// ParseYaSubEventLine parses one stdout line from `ya sub cd,hover`, formatted as:
//
//	cd,<timestamp>,<sender_id>,{"tab":1,"url":"/path/to/dir"}
//	hover,<timestamp>,<sender_id>,{"tab":1,"url":"/path/to/dir/file.txt"}
//
// When wantClientID is non-empty, events from other sender IDs are ignored.
// Events with null/empty URLs or unrecognized kinds return (YaziEvent{}, false).
func ParseYaSubEventLine(line, wantClientID string) (YaziEvent, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return YaziEvent{}, false
	}
	parts := strings.SplitN(line, ",", 4)
	if len(parts) != 4 {
		return YaziEvent{}, false
	}
	kind := YaziEventKind(strings.TrimSpace(parts[0]))
	if kind != YaziEventCD && kind != YaziEventHover {
		return YaziEvent{}, false
	}
	senderID := strings.TrimSpace(parts[2])
	if wantClientID != "" && senderID != wantClientID {
		return YaziEvent{}, false
	}
	var payload yaURLPayload
	if err := json.Unmarshal([]byte(parts[3]), &payload); err != nil {
		return YaziEvent{}, false
	}
	if payload.URL == "" {
		return YaziEvent{}, false
	}
	return YaziEvent{Kind: kind, SenderID: senderID, URL: payload.URL}, true
}

// ParseYaSubCDLine parses one stdout line from `ya sub cd`.
func ParseYaSubCDLine(line, wantClientID string) (string, bool) {
	ev, ok := ParseYaSubEventLine(line, wantClientID)
	if !ok || ev.Kind != YaziEventCD {
		return "", false
	}
	return ev.URL, true
}

// WatchYaziEvents subscribes to `ya sub cd,hover` and invokes onEvent whenever the target Yazi
// instance changes directory or hovers a file.
func WatchYaziEvents(ctx context.Context, clientID string, onEvent func(YaziEvent)) {
	WatchYaziEventsWithPane(ctx, clientID, "", "", onEvent)
}

// WatchYaziEventsWithPane subscribes to `ya sub cd,hover` for the primary Yazi clientID AND
// seamlessly accepts events from child `yazi` instances spawned inside the right-hand tmux pane
// (e.g., Yazi -> `!` shell -> nested `yazi`), while ignoring unrelated Yazi instances in other
// terminals. When the right pane is running a shell (not Yazi), it also polls the pane's current
// working directory so `cd` inside a subshell keeps the snapshot timeline synced.
func WatchYaziEventsWithPane(ctx context.Context, primaryClientID, tmuxSocket, tmuxPane string, onEvent func(YaziEvent)) {
	if primaryClientID == "" || onEvent == nil {
		return
	}
	yaBin, err := exec.LookPath("ya")
	if err != nil {
		return
	}

	// Optional lightweight poller for subshell cwd changes (only emits when pane is not in yazi).
	if tmuxPane != "" || tmuxSocket != "" {
		go watchPaneShellCWD(ctx, tmuxSocket, tmuxPane, onEvent)
	}

	for {
		if ctx.Err() != nil {
			return
		}
		cmd := exec.CommandContext(ctx, yaBin, "sub", "cd,hover")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return
		}
		cmd.Stderr = io.Discard
		if err := cmd.Start(); err != nil {
			return
		}

		// Subscribe without static clientID filter when we have tmuxPane so we can dynamically
		// detect child yazi instances running inside the right pane's process tree.
		filterID := primaryClientID
		if tmuxPane != "" || tmuxSocket != "" {
			filterID = ""
		}

		var acceptedChildID string
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for scanner.Scan() {
			if ctx.Err() != nil {
				break
			}
			ev, ok := ParseYaSubEventLine(scanner.Text(), filterID)
			if !ok {
				continue
			}
			if ev.SenderID == primaryClientID {
				acceptedChildID = ""
				onEvent(ev)
				continue
			}
			// Different sender: only accept if the right pane currently hosts a child yazi process.
			if ev.SenderID == acceptedChildID {
				onEvent(ev)
				continue
			}
			qCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			info, qErr := QueryTmuxPane(qCtx, tmuxSocket, tmuxPane)
			cancel()
			if qErr == nil && CountPaneYaziProcesses(info.PID) >= 2 {
				acceptedChildID = ev.SenderID
				onEvent(ev)
			}
		}
		_ = cmd.Wait()

		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func watchPaneShellCWD(ctx context.Context, tmuxSocket, tmuxPane string, onEvent func(YaziEvent)) {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()

	var lastShellPath string
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			qCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			info, err := QueryTmuxPane(qCtx, tmuxSocket, tmuxPane)
			cancel()
			if err != nil || info.CurrentPath == "" {
				continue
			}
			// Only emit pane_cwd when the user is in a subshell/non-yazi command (no child yazi).
			if info.CurrentCommand == "yazi" || CountPaneYaziProcesses(info.PID) >= 2 {
				lastShellPath = ""
				continue
			}
			clean := filepath.Clean(info.CurrentPath)
			if clean != lastShellPath {
				lastShellPath = clean
				onEvent(YaziEvent{Kind: YaziEventPaneCWD, URL: clean})
			}
		}
	}
}

// WatchYaziCD subscribes to `ya sub cd` and invokes onCD whenever the target Yazi instance
// changes directory.
func WatchYaziCD(ctx context.Context, clientID string, onCD func(dir string)) {
	if onCD == nil {
		return
	}
	WatchYaziEvents(ctx, clientID, func(ev YaziEvent) {
		if ev.Kind == YaziEventCD {
			onCD(ev.URL)
		}
	})
}

// ShellJoin quotes each argument safely for POSIX sh execution (used by tmux command strings).
func ShellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == '/' || c == ':' || c == '=' || c == '@' || c == '+') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// StripEnvKey returns a copy of env with all entries matching key=... removed.
func StripEnvKey(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func normalizeSidebarPercent(pct int) int {
	if pct <= 0 {
		return DefaultSidebarPercent
	}
	if pct < minSidebarPercent {
		return minSidebarPercent
	}
	if pct > maxSidebarPercent {
		return maxSidebarPercent
	}
	return pct
}
