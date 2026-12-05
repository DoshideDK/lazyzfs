package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk/zfs-tui/internal/backend"
	"github.com/dk/zfs-tui/internal/cli"
	"github.com/dk/zfs-tui/internal/config"
	"github.com/dk/zfs-tui/internal/core"
	"github.com/dk/zfs-tui/internal/timemachine"
	"github.com/dk/zfs-tui/internal/tui"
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
		timelinePane       bool
		yaziID             uint64
		showVersion        bool
	)

	flag.StringVar(&configPath, "config", "", "Path to custom config.toml")
	flag.StringVar(&cwdFile, "cwd-file", "", "Write the active snapshot directory path to this file on TUI exit")
	flag.BoolVar(&printDefaultConfig, "print-default-config", false, "Print default TOML configuration and exit")
	flag.BoolVar(&checkConfig, "check-config", false, "Validate configuration and display active keybindings")
	flag.StringVar(&mockDir, "mock", "", "Run against an existing mock ZFS directory (for non-ZFS machines)")
	flag.StringVar(&mockDemoDir, "mock-demo", "", "Seed a mock ZFS sandbox at the given directory and launch TUI")
	flag.BoolVar(&noTUI, "no-tui", false, "With --mock-demo, print summary instead of launching TUI")
	flag.BoolVar(&noElevate, "no-elevate", false, "Disable automatic passwordless sudo self-elevation")
	flag.BoolVar(&timelinePane, "timeline-pane", false, "Internal: run compact Time Machine timeline pane paired with Yazi")
	flag.Uint64Var(&yaziID, "yazi-id", 0, "Internal: numeric Yazi client ID for DDS synchronization")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage:\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] [path]                               Launch interactive TUI (default: current directory)\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] time-machine [path]                  Launch side-by-side Timeline + live Yazi (alias: tm)\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] log [path]                           List snapshots (HEAD~N) for path\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] history [--all] <file>               Show deduplicated version history for a file\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] diff [-s ref] [path ...]             Show colored diff against a snapshot\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] restore [--hard|--soft] [-n] [...]   Restore files/dirs from a snapshot (zr equivalent)\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] commit [-m msg] [-f] [path]          Create a ZFS snapshot (zcommit equivalent)\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] drop [-m name | ref] [path]          Destroy a ZFS snapshot (zdrop equivalent)\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] path [--live|--snap-root|-s ref]     Resolve snapshot/live path for shell cd\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] init zsh                             Print zsh wrappers & completion script\n\n")
		fmt.Fprintf(os.Stderr, "Flags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if showVersion {
		fmt.Printf("ztui %s\n", version)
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
	if len(args) > 0 && cli.IsSubcommand(args[0]) {
		subcmd = args[0]
	}
	isMock := mockDemoDir != "" || mockDir != ""
	maybeElevate(cfg.Privilege.AutoElevate, noElevate || timelinePane, isMock, subcmd)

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

	// Time Machine mode: tmux split with Timeline pane (left) + live native Yazi (right).
	if len(args) > 0 && (args[0] == "time-machine" || args[0] == "tm") {
		target := pickTarget(args[1:], defaultTarget)
		if err := timemachine.Launch(timemachine.LaunchOptions{
			TargetDir:   target,
			ConfigPath:  configPath,
			MockDir:     mockDir,
			AutoElevate: cfg.Privilege.AutoElevate && !noElevate && !isMock,
		}); err != nil {
			fatal(err)
		}
		return
	}

	// Internal Timeline pane launched by `ztui time-machine`.
	if timelinePane {
		target := pickTarget(args, defaultTarget)
		if err := tui.RunTimeline(svc, cfg, target, yaziID); err != nil {
			fatal(err)
		}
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
		fmt.Fprintf(os.Stderr, "Hint: run inside a ZFS dataset, or try: ztui --mock-demo /tmp/ztui-demo\n")
		os.Exit(1)
	}

	if err := tui.RunWithOptions(svc, cfg, tc, cwdFile); err != nil {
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
