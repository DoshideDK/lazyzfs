package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk/zfs-tui/internal/backend"
	"github.com/dk/zfs-tui/internal/config"
)

const version = "0.1.0-m0"

func main() {
	var (
		configPath         string
		printDefaultConfig bool
		checkConfig        bool
		mockDemoDir        string
		showVersion        bool
	)

	flag.StringVar(&configPath, "config", "", "Path to custom config.toml")
	flag.BoolVar(&printDefaultConfig, "print-default-config", false, "Print default TOML configuration and exit")
	flag.BoolVar(&checkConfig, "check-config", false, "Validate configuration and display active keybindings")
	flag.StringVar(&mockDemoDir, "mock-demo", "", "Seed a mock ZFS sandbox at the given directory and inspect it")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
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
		fmt.Println("Configuration is valid.")
		fmt.Printf("  Explorer:     %s\n", strings.Join(cfg.Tools.Explorer, " "))
		fmt.Printf("  Difftool:     %s\n", strings.Join(cfg.Tools.Difftool, " "))
		fmt.Printf("  DiffRenderer: %s\n", cfg.Tools.DiffRenderer)
		fmt.Printf("  RestoreMode:  %s (auto_snapshot_before=%v)\n\n", cfg.Restore.DefaultMode, cfg.Restore.AutoSnapshotBefore)
		fmt.Println("Active Keybindings (Snapshots + Global):")
		for _, item := range cfg.Keymap.HelpItems(config.ScopeSnapshots, config.ScopeGlobal) {
			fmt.Printf("  %-14s %-16s %s\n", strings.Join(item.Keys, ", "), item.ShortDesc, item.LongDesc)
		}
		return
	}

	if mockDemoDir != "" {
		absDir, err := filepath.Abs(mockDemoDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error resolving path: %v\n", err)
			os.Exit(1)
		}
		mb, err := backend.SeedDemo(absDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error seeding demo: %v\n", err)
			os.Exit(1)
		}
		snaps, err := mb.ListSnapshots(mb.Dataset)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error listing snapshots: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Seeded mock ZFS dataset [%s] at %s\n\n", mb.Dataset, mb.RootDir)
		fmt.Println("Snapshots (newest -> oldest):")
		for i, s := range snaps {
			ref := "HEAD"
			if i > 0 {
				ref = fmt.Sprintf("HEAD~%d", i)
			}
			fmt.Printf("  %-7s  %-24s  [%s]\n", ref, s.Name, s.CreatedAt.Format(cfg.UI.DateFormat))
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
		return
	}

	fmt.Printf("ztui %s (Milestone 0 foundation ready)\n", version)
	fmt.Println("Try:")
	fmt.Println("  ztui --print-default-config")
	fmt.Println("  ztui --check-config")
	fmt.Println("  ztui --mock-demo ./.mock-demo")
}
