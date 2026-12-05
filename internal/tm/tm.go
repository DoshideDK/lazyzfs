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

// Run launches an isolated, status-bar-free, prefix-free tmux session containing:
//   - Left pane:  `lazyzfs --tm-sidebar` (snapshot timeline)
//   - Right pane: native `yazi --client-id <id>` (full-featured file explorer & preview)
//
// Both panes stay synchronized via Yazi DDS (`ya emit-to` / `ya sub cd`), and exiting
// either pane tears down the ephemeral tmux server cleanly.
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
	rightPct := 100 - sidebarPct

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
	socketName := fmt.Sprintf("lazyzfs-tm-%d-%d", pid, salt)

	tmpDir, err := os.MkdirTemp("", "lazyzfs-tm-*")
	if err != nil {
		return fmt.Errorf("create temp dir for tm session: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	inMultiplexer := IsInsideMultiplexer(os.Getenv)
	confPath := filepath.Join(tmpDir, "tmux.conf")
	if err := os.WriteFile(confPath, []byte(BuildTmuxConfWithNested(inMultiplexer)), 0o600); err != nil {
		return fmt.Errorf("write ephemeral tmux.conf: %w", err)
	}

	sidebarArgs := BuildSidebarArgs(opts, selfBin, clientID, socketName)
	// Do not pass --cwd-file to Yazi directly so pressing 'q' leaves the parent shell's cwd unchanged.
	// Pressing 'Q' from either pane forwards to the sidebar, which writes CWDFile and exits.
	yaziArgs := BuildYaziArgs(yaziBin, clientID, "", yaziTarget)

	sidebarCmd := ShellJoin(sidebarArgs)
	yaziCmd := ShellJoin(yaziArgs)

	cleanEnv := StripEnvKey(os.Environ(), "TMUX")

	// Always tear down the ephemeral tmux server on exit to avoid orphan sessions.
	defer func() {
		killCmd := exec.Command(tmuxBin, "-L", socketName, "kill-server")
		killCmd.Env = cleanEnv
		_ = killCmd.Run()
	}()

	// 1. Start detached session with left timeline sidebar.
	newSess := exec.Command(
		tmuxBin, "-L", socketName, "-f", confPath,
		"new-session", "-d", "-s", "tm", "-c", initialDir, sidebarCmd,
	)
	newSess.Env = cleanEnv
	if out, err := newSess.CombinedOutput(); err != nil {
		return fmt.Errorf("start ephemeral tmux session: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// 2. Split right pane with native Yazi.
	split := exec.Command(
		tmuxBin, "-L", socketName,
		"split-window", "-h", "-t", "tm:0", "-p", strconv.Itoa(rightPct),
		"-c", initialDir, yaziCmd,
	)
	split.Env = cleanEnv
	if out, err := split.CombinedOutput(); err != nil {
		return fmt.Errorf("split yazi pane: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// 3. Focus left timeline pane initially so user can immediately travel with j/k.
	focusLeft := exec.Command(tmuxBin, "-L", socketName, "select-pane", "-t", "tm:0.0")
	focusLeft.Env = cleanEnv
	_ = focusLeft.Run()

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

// BuildTmuxConf returns an isolated tmux configuration assuming a direct terminal (non-nested).
func BuildTmuxConf() string {
	return BuildTmuxConfWithNested(false)
}

// BuildTmuxConfWithNested returns an isolated tmux configuration that never intercepts outer tmux
// prefixes or Alt+h/j/k/l navigation keys, hides the status bar, eliminates Esc delay,
// disables terminal/window title mutations, and only enables allow-passthrough when not nested
// inside an outer tmux/screen (preventing raw Kitty APC probe sequences from leaking into outer tmux).
func BuildTmuxConfWithNested(nested bool) string {
	passthroughLine := `if-shell -b '[ "$(tmux -V | sed -E "s/[^0-9.]//g" | awk -F. "{print \$1*100+\$2}")" -ge 303 ]' 'set -g allow-passthrough on'`
	if nested {
		passthroughLine = `if-shell -b '[ "$(tmux -V | sed -E "s/[^0-9.]//g" | awk -F. "{print \$1*100+\$2}")" -ge 303 ]' 'set -g allow-passthrough off'`
	}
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
		// [ / ] step to older / newer snapshot from either pane (even while browsing inside Yazi).
		"bind-key -n [ send-keys -t tm:0.0 j",
		"bind-key -n ] send-keys -t tm:0.0 k",
		// Q quits Time Machine from either pane and writes the active directory to CWDFile (shell cds on exit).
		"bind-key -n Q send-keys -t tm:0.0 Q",
		// Only enable passthrough when NOT nested inside an outer tmux/screen so Yazi's Kitty APC probes
		// never leak as raw text/title garbage into an outer tmux session.
		passthroughLine,
		// Exiting either pane cleanly closes the entire Time Machine session.
		`set-hook -g pane-exited "kill-server"`,
		"",
	}, "\n")
}

// BuildSidebarArgs builds the argv for the left-hand lazyzfs timeline sidebar process.
// It always passes --no-elevate so the sidebar runs under the same UID as Yazi and can
// communicate over Yazi's DDS socket (while zfs diff/snapshot still use zfs_sudo="auto").
func BuildSidebarArgs(opts Options, selfBin, clientID, tmuxSocket string) []string {
	args := []string{
		selfBin,
		"--no-elevate",
		"--tm-sidebar",
		"--tm-yazi-id", clientID,
		"--tm-tmux-socket", tmuxSocket,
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

// FocusRightPane moves focus inside the ephemeral tmux session to the right-hand Yazi pane.
func FocusRightPane(tmuxSocket string) error {
	if tmuxSocket == "" {
		return nil
	}
	cmd := exec.Command("tmux", "-L", tmuxSocket, "select-pane", "-R")
	cmd.Env = StripEnvKey(os.Environ(), "TMUX")
	return cmd.Run()
}

// YaziEventKind identifies a subscribed Yazi DDS event type.
type YaziEventKind string

const (
	YaziEventCD    YaziEventKind = "cd"
	YaziEventHover YaziEventKind = "hover"
)

// YaziEvent represents a parsed DDS event from `ya sub cd,hover`.
type YaziEvent struct {
	Kind YaziEventKind
	URL  string
}

type yaURLPayload struct {
	URL string `json:"url"`
}

// ParseYaSubEventLine parses one stdout line from `ya sub cd,hover`, formatted as:
//
//	cd,<timestamp>,<sender_id>,{"tab":1,"url":"/path/to/dir"}
//	hover,<timestamp>,<sender_id>,{"tab":1,"url":"/path/to/dir/file.txt"}
//
// Events with null/empty URLs (e.g. transient hover=null during directory switches),
// mismatched sender_id, or unrecognized kinds return (YaziEvent{}, false).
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
	return YaziEvent{Kind: kind, URL: payload.URL}, true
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
// instance changes directory or hovers a file. If `ya sub` exits before ctx is canceled (for
// example because Yazi hasn't created its DDS socket yet on startup), it retries with a short
// backoff until ctx is canceled.
func WatchYaziEvents(ctx context.Context, clientID string, onEvent func(YaziEvent)) {
	if clientID == "" || onEvent == nil {
		return
	}
	yaBin, err := exec.LookPath("ya")
	if err != nil {
		return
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

		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for scanner.Scan() {
			if ctx.Err() != nil {
				break
			}
			if ev, ok := ParseYaSubEventLine(scanner.Text(), clientID); ok {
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
