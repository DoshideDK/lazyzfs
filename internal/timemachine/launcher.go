package timemachine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// LaunchOptions configures launching the tmux + Yazi Time Machine layout.
type LaunchOptions struct {
	TargetDir   string // Initial directory to open in Yazi & Timeline
	ConfigPath  string // Optional --config path forwarded to the timeline pane
	MockDir     string // Optional --mock path forwarded to the timeline pane
	PaneWidth   int    // Left timeline pane percentage width (default 28)
	AutoElevate bool   // Elevate both panes symmetrically via passwordless sudo so they share the same Yazi DDS socket
}

// GenerateClientID returns a positive, globally unique numeric client ID for `yazi --client-id`.
func GenerateClientID() uint64 {
	// Combine unix nanoseconds and PID to avoid collisions across rapid launches.
	id := uint64(time.Now().UnixNano()%900_000_000) + 100_000_000 + uint64(os.Getpid()%997)
	return id
}

// CheckDependencies verifies that tmux, yazi, and ya are available in PATH.
func CheckDependencies() error {
	for _, bin := range []string{"tmux", "yazi", "ya"} {
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Errorf("time-machine mode requires %q in PATH: %w", bin, err)
		}
	}
	return nil
}

// Launch starts the side-by-side Time Machine workspace:
//   - Left pane (~28%): `ztui --timeline-pane --yazi-id <id> ...`
//   - Right pane (~72%): `yazi --client-id <id> <targetDir>`
//
// If already inside tmux, it opens a new tmux window in the current session so the user's
// existing panes are untouched. If outside tmux, it creates a lightweight temporary tmux
// session with status bar hidden that exits cleanly when either pane closes.
func Launch(opts LaunchOptions) error {
	if err := CheckDependencies(); err != nil {
		return err
	}

	targetDir := opts.TargetDir
	if targetDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		targetDir = cwd
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(absTarget); err == nil && !info.IsDir() {
		absTarget = filepath.Dir(absTarget)
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve ztui executable: %w", err)
	}

	width := opts.PaneWidth
	if width < 15 || width > 60 {
		width = 28
	}

	clientID := GenerateClientID()
	yaziBin, err := exec.LookPath("yazi")
	if err != nil {
		return fmt.Errorf("locate yazi: %w", err)
	}

	timelineCmd := buildTimelineCommand(exePath, clientID, absTarget, opts)
	yaziCmd := fmt.Sprintf("%s --client-id %d %s", shellQuote(yaziBin), clientID, shellQuote(absTarget))

	// Elevate both panes symmetrically when auto_elevate is enabled and passwordless sudo is available,
	// so tmux stays on the user's session socket while both panes share the same root Yazi DDS socket.
	if opts.AutoElevate && os.Geteuid() != 0 && canPasswordlessSudo() {
		prefix := buildSudoEnvPrefix(os.Getenv("HOME"), os.Getenv("PATH"))
		timelineCmd = prefix + " ZTUI_ELEVATED=1 " + timelineCmd
		yaziCmd = prefix + " " + yaziCmd
	}

	if os.Getenv("TMUX") != "" {
		return launchInCurrentTmux(absTarget, timelineCmd, yaziCmd, width)
	}
	return launchStandaloneTmux(absTarget, timelineCmd, yaziCmd, width, clientID)
}

func buildTimelineCommand(exePath string, clientID uint64, absTarget string, opts LaunchOptions) string {
	parts := []string{shellQuote(exePath), "--timeline-pane", "--yazi-id", strconv.FormatUint(clientID, 10)}
	if opts.ConfigPath != "" {
		parts = append(parts, "--config", shellQuote(opts.ConfigPath))
	}
	if opts.MockDir != "" {
		parts = append(parts, "--mock", shellQuote(opts.MockDir))
	}
	parts = append(parts, shellQuote(absTarget))
	return strings.Join(parts, " ")
}

func launchInCurrentTmux(absTarget, timelineCmd, yaziCmd string, width int) error {
	// Open a dedicated window in the current tmux session and capture the immutable pane ID (%N),
	// which works regardless of user base-index, pane-base-index, or rename hooks.
	winName := "time-machine"
	out, err := exec.Command("tmux", "new-window", "-P", "-F", "#{pane_id}", "-n", winName, "-c", absTarget, timelineCmd).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux new-window: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	leftPaneID := strings.TrimSpace(string(out))

	// Split horizontally to the right for native Yazi (100 - width percent).
	rightPct := 100 - width
	if out, err := exec.Command("tmux", "split-window", "-h", "-t", leftPaneID, "-p", strconv.Itoa(rightPct), "-c", absTarget, yaziCmd).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux split-window: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// Focus left timeline pane initially so user can immediately scroll snapshots.
	_ = exec.Command("tmux", "select-pane", "-t", leftPaneID).Run()
	return nil
}

func launchStandaloneTmux(absTarget, timelineCmd, yaziCmd string, width int, clientID uint64) error {
	session := fmt.Sprintf("ztm-%d", clientID)
	rightPct := 100 - width

	// Create detached session and capture immutable session_id ($N) and pane_id (%M).
	// Using IDs avoids breakage from user session-created rename hooks or pane-base-index != 0.
	out, err := exec.Command("tmux", "new-session", "-d", "-P", "-F", "#{session_id}\t#{pane_id}", "-s", session, "-c", absTarget, timelineCmd).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux new-session: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "\t")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("unexpected tmux new-session output: %q", strings.TrimSpace(string(out)))
	}
	sessionID, leftPaneID := parts[0], parts[1]

	// Hide tmux status bar and enable mouse so it feels like a single native TUI app.
	_ = exec.Command("tmux", "set-option", "-t", sessionID, "status", "off").Run()
	_ = exec.Command("tmux", "set-option", "-t", sessionID, "mouse", "on").Run()

	// Split right pane for native Yazi.
	if out, err := exec.Command("tmux", "split-window", "-h", "-t", leftPaneID, "-p", strconv.Itoa(rightPct), "-c", absTarget, yaziCmd).CombinedOutput(); err != nil {
		_ = exec.Command("tmux", "kill-session", "-t", sessionID).Run()
		return fmt.Errorf("tmux split-window: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	// Focus left timeline pane initially.
	_ = exec.Command("tmux", "select-pane", "-t", leftPaneID).Run()

	// Attach interactively to the temporary session.
	attach := exec.Command("tmux", "attach-session", "-t", sessionID)
	attach.Stdin = os.Stdin
	attach.Stdout = os.Stdout
	attach.Stderr = os.Stderr
	err = attach.Run()

	// Clean up session if still lingering.
	_ = exec.Command("tmux", "kill-session", "-t", sessionID).Run()
	return err
}

func canPasswordlessSudo() bool {
	sudoPath, err := exec.LookPath("sudo")
	if err != nil {
		return false
	}
	return exec.Command(sudoPath, "-n", "true").Run() == nil
}

func buildSudoEnvPrefix(home, pathEnv string) string {
	parts := []string{"sudo", "-n", "-E", "env"}
	if home != "" {
		parts = append(parts, "HOME="+shellQuote(home))
	}
	if pathEnv != "" {
		parts = append(parts, "PATH="+shellQuote(pathEnv))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
