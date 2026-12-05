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

	confPath := filepath.Join(tmpDir, "tmux.conf")
	if err := os.WriteFile(confPath, []byte(BuildTmuxConf()), 0o600); err != nil {
		return fmt.Errorf("write ephemeral tmux.conf: %w", err)
	}

	sidebarArgs := BuildSidebarArgs(opts, selfBin, clientID, socketName)
	yaziArgs := BuildYaziArgs(yaziBin, clientID, opts.CWDFile, initialDir)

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

// BuildTmuxConf returns an isolated tmux configuration that never intercepts outer tmux
// prefixes or Alt+h/j/k/l navigation keys, hides the status bar, eliminates Esc delay,
// enables truecolor + Kitty/Sixel passthrough, and binds F6 to toggle left/right focus.
func BuildTmuxConf() string {
	return strings.Join([]string{
		"# Ephemeral lazyzfs Time Machine layout configuration",
		"set -g prefix None",
		"unbind-key -a",
		"set -g status off",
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
		// Enable passthrough on tmux >= 3.3 so Yazi Kitty/Sixel image previews & OSC52 pass through.
		`if-shell -b '[ "$(tmux -V | sed -E "s/[^0-9.]//g" | awk -F. "{print \$1*100+\$2}")" -ge 303 ]' 'set -g allow-passthrough on'`,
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

// FocusRightPane moves focus inside the ephemeral tmux session to the right-hand Yazi pane.
func FocusRightPane(tmuxSocket string) error {
	if tmuxSocket == "" {
		return nil
	}
	cmd := exec.Command("tmux", "-L", tmuxSocket, "select-pane", "-R")
	cmd.Env = StripEnvKey(os.Environ(), "TMUX")
	return cmd.Run()
}

type yaCDPayload struct {
	URL string `json:"url"`
}

// ParseYaSubCDLine parses one stdout line from `ya sub cd`, formatted as:
//
//	cd,<timestamp>,<sender_id>,{"tab":1,"url":"/path/to/dir"}
//
// It returns (url, true) only when the event kind is "cd", sender_id matches wantClientID
// (or wantClientID is empty), and a non-empty URL is present.
func ParseYaSubCDLine(line, wantClientID string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", false
	}
	parts := strings.SplitN(line, ",", 4)
	if len(parts) != 4 {
		return "", false
	}
	if strings.TrimSpace(parts[0]) != "cd" {
		return "", false
	}
	senderID := strings.TrimSpace(parts[2])
	if wantClientID != "" && senderID != wantClientID {
		return "", false
	}
	var payload yaCDPayload
	if err := json.Unmarshal([]byte(parts[3]), &payload); err != nil {
		return "", false
	}
	if payload.URL == "" {
		return "", false
	}
	return payload.URL, true
}

// WatchYaziCD subscribes to `ya sub cd` and invokes onCD whenever the target Yazi instance
// changes directory. It exits cleanly when ctx is canceled or `ya` is unavailable.
func WatchYaziCD(ctx context.Context, clientID string, onCD func(dir string)) {
	if clientID == "" || onCD == nil {
		return
	}
	yaBin, err := exec.LookPath("ya")
	if err != nil {
		return
	}

	cmd := exec.CommandContext(ctx, yaBin, "sub", "cd")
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
		if dir, ok := ParseYaSubCDLine(scanner.Text(), clientID); ok {
			onCD(dir)
		}
	}
	_ = cmd.Wait()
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
