package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk/zfs-tui/internal/backend"
	"github.com/dk/zfs-tui/internal/config"
	"github.com/dk/zfs-tui/internal/core"
	"github.com/dk/zfs-tui/internal/tui"
)

const version = "0.2.0-beta"

func main() {
	var (
		configPath         string
		printDefaultConfig bool
		checkConfig        bool
		mockDir            string
		mockDemoDir        string
		noTUI              bool
		showVersion        bool
	)

	flag.StringVar(&configPath, "config", "", "Path to custom config.toml")
	flag.BoolVar(&printDefaultConfig, "print-default-config", false, "Print default TOML configuration and exit")
	flag.BoolVar(&checkConfig, "check-config", false, "Validate configuration and display active keybindings")
	flag.StringVar(&mockDir, "mock", "", "Run against an existing mock ZFS directory (for non-ZFS machines)")
	flag.StringVar(&mockDemoDir, "mock-demo", "", "Seed a mock ZFS sandbox at the given directory and launch TUI")
	flag.BoolVar(&noTUI, "no-tui", false, "With --mock-demo, print summary instead of launching TUI")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage:\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] [path]               Launch interactive TUI on path (default: current directory)\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] log [path]           List snapshots (HEAD~N) for path\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] history <file>       Show deduplicated version history for a file\n")
		fmt.Fprintf(os.Stderr, "  ztui [flags] diff [-s ref] [path] Show colored diff against a snapshot\n\n")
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
		b = backend.NewRealBackend()
	}

	svc := core.NewService(b)
	args := flag.Args()

	// Dispatch lightweight CLI subcommands.
	if len(args) > 0 {
		switch args[0] {
		case "log":
			runLogCmd(svc, cfg, pickTarget(args[1:], defaultTarget))
			return
		case "history":
			if len(args) < 2 {
				fatal(fmt.Errorf("usage: ztui history <file>"))
			}
			runHistoryCmd(svc, cfg, args[1])
			return
		case "diff":
			runDiffCmd(svc, cfg, args[1:], defaultTarget)
			return
		}
	}

	target := pickTarget(args, defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		fmt.Fprintf(os.Stderr, "Hint: run inside a ZFS dataset, or try: ztui --mock-demo /tmp/ztui-demo\n")
		os.Exit(1)
	}

	if err := tui.Run(svc, cfg, tc); err != nil {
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

func runLogCmd(svc *core.Service, cfg *config.Config, target string) {
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fatal(err)
	}
	snaps, err := svc.ListFilteredSnapshots(context.Background(), tc)
	if err != nil {
		fatal(err)
	}
	if len(snaps) == 0 {
		fmt.Printf("No snapshots found for %s (%s)\n", tc.Dataset, tc.LivePath)
		return
	}
	fmt.Printf("=== Snapshot Log: %s (path: %s) ===\n", tc.Dataset, displayRel(tc.RelPath))
	for _, s := range snaps {
		fmt.Printf("  %-8s  %-28s  [%s]\n", s.Label, s.Snapshot.Name, s.Snapshot.CreatedAt.Local().Format(cfg.UI.DateFormat))
	}
}

func runHistoryCmd(svc *core.Service, cfg *config.Config, target string) {
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fatal(err)
	}
	versions, err := svc.FileHistory(context.Background(), tc, tc.RelPath, false)
	if err != nil {
		fatal(err)
	}
	if len(versions) == 0 {
		fmt.Printf("No history found for %s\n", tc.LivePath)
		return
	}
	fmt.Printf("=== File History: %s (%s) ===\n", displayRel(tc.RelPath), tc.Dataset)
	for _, v := range versions {
		folded := ""
		if v.Collapsed > 0 {
			folded = fmt.Sprintf(" (+%d unchanged)", v.Collapsed)
		}
		fmt.Printf("  %-8s  %-9s  %-24s  [%s]  %dB (delta %+dB)%s\n",
			v.SnapRef.Label,
			v.Status,
			v.SnapRef.Snapshot.Name,
			v.SnapRef.Snapshot.CreatedAt.Local().Format(cfg.UI.DateFormat),
			v.Size,
			v.SizeDelta,
			folded,
		)
	}
}

func runDiffCmd(svc *core.Service, cfg *config.Config, args []string, fallback string) {
	fs := flag.NewFlagSet("diff", flag.ExitOnError)
	snapRef := fs.String("s", "HEAD", "Snapshot reference (HEAD, HEAD~N, or snapshot name)")
	_ = fs.Parse(args)

	target := pickTarget(fs.Args(), fallback)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fatal(err)
	}
	snaps, err := svc.ListFilteredSnapshots(context.Background(), tc)
	if err != nil {
		fatal(err)
	}
	chosen, err := core.ResolveHeadRef(snaps, *snapRef)
	if err != nil {
		fatal(err)
	}

	if tc.IsDir {
		entries, usedFallback, err := svc.DiffDirectory(context.Background(), tc, chosen.Snapshot.Name, "")
		if err != nil {
			fatal(err)
		}
		mode := "zfs diff"
		if usedFallback {
			mode = "walk fallback"
		}
		fmt.Printf("=== Diff (%s): @%s -> LIVE (%s) ===\n", mode, chosen.Snapshot.Name, displayRel(tc.RelPath))
		if len(entries) == 0 {
			fmt.Println("  (identical)")
			return
		}
		for _, e := range entries {
			fmt.Printf("  %s  %s\n", e.Kind, e.RelPath)
		}
		return
	}

	res, err := svc.RenderFileDiff(context.Background(), chosen.SnapPath, tc.LivePath, core.DiffModeUnified, cfg.Tools.DiffRenderer)
	if err != nil {
		fatal(err)
	}
	if res.Identical {
		fmt.Printf("Identical: @%s vs LIVE (%s)\n", chosen.Snapshot.Name, displayRel(tc.RelPath))
		return
	}
	fmt.Print(res.Content)
	if !strings.HasSuffix(res.Content, "\n") {
		fmt.Println()
	}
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

func displayRel(rel string) string {
	if rel == "" {
		return "/"
	}
	return rel
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
