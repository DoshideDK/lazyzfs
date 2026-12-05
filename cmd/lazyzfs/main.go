package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/cli"
	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
	"github.com/DoshideDK/lazyzfs/internal/tm"
	"github.com/DoshideDK/lazyzfs/internal/tui"
)

const version = "0.4.0"

func main() {
	var (
		configPath         string
		cwdFile            string
		printDefaultConfig bool
		checkConfig        bool
		mockDir            string
		mockDemoDir        string
		noTUI              bool
		noElevate          bool
		showVersion        bool
		tmSidebar          bool
		tmYaziID           string
		tmTmuxSocket       string
		tmFollowCWD        bool
	)

	flag.StringVar(&configPath, "config", "", "Path to custom config.toml")
	flag.StringVar(&cwdFile, "cwd-file", "", "Write the active snapshot directory path to this file on TUI exit")
	flag.BoolVar(&printDefaultConfig, "print-default-config", false, "Print default TOML configuration and exit")
	flag.BoolVar(&checkConfig, "check-config", false, "Validate configuration and display active keybindings")
	flag.StringVar(&mockDir, "mock", "", "Run against an existing mock ZFS directory (for non-ZFS machines)")
	flag.StringVar(&mockDemoDir, "mock-demo", "", "Seed a mock ZFS sandbox at the given directory and launch TUI")
	flag.BoolVar(&noTUI, "no-tui", false, "With --mock-demo, print summary instead of launching TUI")
	flag.BoolVar(&noElevate, "no-elevate", false, "Disable automatic passwordless sudo self-elevation")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.BoolVar(&tmSidebar, "tm-sidebar", false, "Internal: launch timeline sidebar synced with Yazi (used by `lazyzfs tm`)")
	flag.StringVar(&tmYaziID, "tm-yazi-id", "", "Internal: Yazi client ID for DDS sync")
	flag.StringVar(&tmTmuxSocket, "tm-tmux-socket", "", "Internal: ephemeral tmux socket name for pane focus")
	flag.BoolVar(&tmFollowCWD, "tm-follow-cwd", false, "Internal: start TM sidebar with exit-cd enabled")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage:\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] [path]                               Launch interactive TUI (default: current directory)\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] tm [--width PCT] [--cd] [path]       Launch Time Machine mode (Timeline + embedded Yazi)\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] log [path]                           List snapshots (HEAD~N) for path\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] history [--all] <file>               Show deduplicated version history for a file\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] diff [-s ref] [path ...]             Show colored diff against a snapshot\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] restore [--hard|--soft] [-n] [...]   Restore files/dirs from a snapshot (zr equivalent)\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] commit [-m msg] [-f] [path]          Create a ZFS snapshot (zcommit equivalent)\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] drop [-m name | ref] [path]          Destroy a ZFS snapshot (zdrop equivalent)\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] path [--live|--snap-root|-s ref]     Resolve snapshot/live path for shell cd\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] step [--all] <older|newer|live>      Step to adjacent changed snapshot (for Yazi)\n")
		fmt.Fprintf(os.Stderr, "  lazyzfs [flags] init zsh                             Print zsh wrappers & completion script\n\n")
		fmt.Fprintf(os.Stderr, "Flags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if showVersion {
		fmt.Printf("lazyzfs %s\n", version)
		return
	}

	if printDefaultConfig {
		fmt.Print(config.DefaultConfigTOML())
		return
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}

	if checkConfig {
		printConfigCheck(cfg)
		return
	}

	args := flag.Args()
	subcmd := ""
	if len(args) > 0 && (cli.IsSubcommand(args[0]) || args[0] == "tm") {
		subcmd = args[0]
	}
	isMock := mockDemoDir != "" || mockDir != ""
	maybeElevate(cfg.Privilege.AutoElevate, noElevate || tmSidebar, isMock, subcmd)

	var b backend.Backend
	var defaultTarget string

	switch {
	case mockDemoDir != "":
		absDir, err := filepath.Abs(mockDemoDir)
		if err != nil {
			fatal(err)
		}
		mb, err := backend.SeedDemo(absDir)
		if err != nil {
			fatal(err)
		}
		b = mb
		defaultTarget = mb.RootDir
		if noTUI {
			printDemoSummary(mb, cfg)
			return
		}
	case mockDir != "":
		absDir, err := filepath.Abs(mockDir)
		if err != nil {
			fatal(err)
		}
		mb, err := backend.NewMockBackend(absDir, "")
		if err != nil {
			fatal(err)
		}
		b = mb
		defaultTarget = mb.RootDir
	default:
		b = backend.NewRealBackendWithPrivilege(cfg.Privilege.ZFSSudo)
	}

	svc := core.NewService(b)

	if len(args) > 0 && args[0] == "tm" {
		runTMSubcommand(svc, args[1:], defaultTarget, configPath, cwdFile, mockDir, mockDemoDir, noElevate)
		return
	}

	if len(args) > 0 && cli.IsSubcommand(args[0]) {
		code := cli.Run(svc, cfg, args, defaultTarget, os.Stdout, os.Stderr)
		if code != 0 {
			os.Exit(code)
		}
		return
	}

	target := pickTarget(args, defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		fmt.Fprintf(os.Stderr, "Hint: run inside a ZFS dataset, or try: lazyzfs --mock-demo /tmp/lazyzfs-demo\n")
		os.Exit(1)
	}

	if err := tui.RunWithConfig(svc, cfg, tc, tui.RunOptions{
		CWDFile:      cwdFile,
		TMSidebar:    tmSidebar,
		TMYaziID:     tmYaziID,
		TMTmuxSocket: tmTmuxSocket,
		TMFollowCWD:  tmFollowCWD,
	}); err != nil {
		fatal(err)
	}
}

func runTMSubcommand(svc core.Engine, args []string, defaultTarget, configPath, cwdFile, mockDir, mockDemoDir string, noElevate bool) {
	sidebarPct := tm.DefaultSidebarPercent
	followCWD := false
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: lazyzfs tm [--width PCT] [--cd] [path]")
			fmt.Println("  Launch Time Machine mode with left snapshot timeline and right embedded Yazi.")
			fmt.Println("  By default, exiting leaves your shell directory unchanged; pass --cd or click [cd:off] in the sidebar to follow Yazi's directory on exit.")
			fmt.Println("  Focus switch: F6 (or Tab/Enter from timeline, or mouse click).")
			return
		case a == "--cd":
			followCWD = true
		case a == "-w" || a == "--width":
			if i+1 >= len(args) {
				fatal(fmt.Errorf("%s requires a percentage (18-50)", a))
			}
			i++
			v, err := strconv.Atoi(args[i])
			if err != nil {
				fatal(fmt.Errorf("invalid width %q: %w", args[i], err))
			}
			sidebarPct = v
		case strings.HasPrefix(a, "--width="):
			v, err := strconv.Atoi(strings.TrimPrefix(a, "--width="))
			if err != nil {
				fatal(fmt.Errorf("invalid width %q: %w", a, err))
			}
			sidebarPct = v
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fatal(fmt.Errorf("unknown flag %q for tm", a))
		default:
			pos = append(pos, a)
		}
	}

	target := pickTarget(pos, defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		fmt.Fprintf(os.Stderr, "Hint: run inside a ZFS dataset, or try: lazyzfs --mock-demo /tmp/lazyzfs-demo tm\n")
		os.Exit(1)
	}

	initialDir := tc.LivePath
	if tc.InitialSnap != "" {
		initialDir = core.SnapshotTargetPath(tc.Mountpoint, tc.InitialSnap, tc.RelPath)
	}
	effectiveMockDir := mockDir
	if effectiveMockDir == "" && mockDemoDir != "" {
		effectiveMockDir = tc.Mountpoint
	}

	if err := tm.Run(tm.Options{
		TargetPath:     target,
		InitialDir:     initialDir,
		ConfigPath:     configPath,
		CWDFile:        cwdFile,
		MockDir:        effectiveMockDir,
		SidebarPercent: sidebarPct,
		NoElevate:      noElevate,
		FollowCWD:      followCWD,
	}); err != nil {
		fatal(err)
	}
}

func pickTarget(args []string, fallback string) string {
	if len(args) > 0 && args[0] != "" {
		return args[0]
	}
	if fallback != "" {
		return fallback
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return cwd
}

func printConfigCheck(cfg *config.Config) {
	fmt.Println("Configuration is valid.")
	fmt.Printf("  Explorer:     %s\n", strings.Join(cfg.Tools.Explorer, " "))
	fmt.Printf("  Difftool:     %s\n", strings.Join(cfg.Tools.Difftool, " "))
	fmt.Printf("  DiffRenderer: %s\n", cfg.Tools.DiffRenderer)
	fmt.Printf("  RestoreMode:  %s (auto_snapshot_before=%v)\n\n", cfg.Restore.DefaultMode, cfg.Restore.AutoSnapshotBefore)
	fmt.Println("Active Keybindings (Snapshots + Global):")
	for _, item := range cfg.Keymap.HelpItems(config.ScopeSnapshots, config.ScopeGlobal) {
		fmt.Printf("  %-18s %-16s %s\n", strings.Join(item.Keys, ", "), item.ShortDesc, item.LongDesc)
	}
}

func printDemoSummary(mb *backend.MockBackend, cfg *config.Config) {
	snaps, err := mb.ListSnapshots(mb.Dataset)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Seeded mock ZFS dataset [%s] at %s\n\n", mb.Dataset, mb.RootDir)
	fmt.Println("Snapshots (newest -> oldest):")
	for i, s := range snaps {
		ref := "HEAD"
		if i > 0 {
			ref = fmt.Sprintf("HEAD~%d", i)
		}
		fmt.Printf("  %-7s  %-24s  [%s]\n", ref, s.Name, s.CreatedAt.Local().Format(cfg.UI.DateFormat))
	}
	if len(snaps) > 0 {
		diffs, err := mb.DiffSnapshots(mb.Dataset, snaps[0].Name, "")
		if err == nil {
			fmt.Printf("\nChanges since HEAD (%s -> LIVE):\n", snaps[0].Name)
			for _, d := range diffs {
				fmt.Printf("  %s  %s\n", d.Kind, d.RelPath)
			}
		}
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
