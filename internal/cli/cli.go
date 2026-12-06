package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
)

// IsSubcommand reports whether arg is a recognized lazyzfs CLI subcommand.
func IsSubcommand(arg string) bool {
	switch arg {
	case "log", "history", "diff", "restore", "commit", "drop", "path", "step", "complete-snaps", "init":
		return true
	default:
		return false
	}
}

// Run executes a CLI subcommand and returns an exit code (0 on success, non-zero on error).
// It never calls os.Exit so all subcommands remain directly unit-testable.
func Run(svc core.Engine, cfg *config.Config, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Error: missing subcommand")
		return 2
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "log":
		return runLog(svc, cfg, rest, defaultTarget, stdout, stderr)
	case "history":
		return runHistory(svc, cfg, rest, defaultTarget, stdout, stderr)
	case "diff":
		return runDiff(svc, cfg, rest, defaultTarget, stdout, stderr)
	case "restore":
		return runRestore(svc, cfg, rest, defaultTarget, stdout, stderr)
	case "commit":
		return runCommit(svc, rest, defaultTarget, stdout, stderr)
	case "drop":
		return runDrop(svc, rest, defaultTarget, stdout, stderr)
	case "path":
		return runPath(svc, rest, defaultTarget, stdout, stderr)
	case "step":
		return runStep(svc, rest, defaultTarget, stdout, stderr)
	case "complete-snaps":
		return runCompleteSnaps(svc, rest, defaultTarget, stdout, stderr)
	case "init":
		return runInit(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "Error: unknown subcommand %q\n", sub)
		return 2
	}
}

func runLog(svc core.Engine, cfg *config.Config, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs log [path]")
			return 0
		case "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(stderr, "Error: unknown flag %q for log\n", a)
				return 2
			}
			pos = append(pos, a)
		}
	}

	target := resolveTargetPath(firstOrEmpty(pos), defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	snaps, err := svc.ListFilteredSnapshots(context.Background(), tc)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if len(snaps) == 0 {
		fmt.Fprintf(stdout, "No snapshots found for %s (%s)\n", tc.Dataset, tc.LivePath)
		return 0
	}

	dateFmt := dateFormat(cfg)
	fmt.Fprintf(stdout, "=== Snapshot Log: %s (path: %s) ===\n", tc.Dataset, displayRel(tc.RelPath))
	for _, s := range snaps {
		fmt.Fprintf(stdout, "  %-8s  %-28s  [%s]\n",
			s.Label,
			s.Snapshot.Name,
			s.Snapshot.CreatedAt.Local().Format(dateFmt),
		)
	}
	return 0
}

func runHistory(svc core.Engine, cfg *config.Config, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	includeUnchanged := false
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs history [--all] <file>")
			return 0
		case "--all", "-a":
			includeUnchanged = true
		case "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(stderr, "Error: unknown flag %q for history\n", a)
				return 2
			}
			pos = append(pos, a)
		}
	}

	if len(pos) == 0 {
		fmt.Fprintln(stderr, "Usage: lazyzfs history [--all] <file>")
		return 2
	}

	target := resolveTargetPath(pos[0], defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	versions, err := svc.FileHistory(context.Background(), tc, tc.RelPath, includeUnchanged)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if len(versions) == 0 {
		fmt.Fprintf(stdout, "No history found for %s\n", tc.LivePath)
		return 0
	}

	dateFmt := dateFormat(cfg)
	fmt.Fprintf(stdout, "=== File History: %s (%s) ===\n", displayRel(tc.RelPath), tc.Dataset)
	for _, v := range versions {
		folded := ""
		if v.Collapsed > 0 {
			folded = fmt.Sprintf(" (+%d unchanged)", v.Collapsed)
		}
		fmt.Fprintf(stdout, "  %-8s  %-9s  %-24s  [%s]  %dB (delta %+dB)%s\n",
			v.SnapRef.Label,
			v.Status,
			v.SnapRef.Snapshot.Name,
			v.SnapRef.Snapshot.CreatedAt.Local().Format(dateFmt),
			v.Size,
			v.SizeDelta,
			folded,
		)
	}
	return 0
}

func runDiff(svc core.Engine, cfg *config.Config, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	snapRef := "HEAD"
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs diff [-s SNAP] [path ...]")
			return 0
		case a == "-s" || a == "--snap":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "Error: %s requires a snapshot argument\n", a)
				return 2
			}
			i++
			snapRef = args[i]
		case strings.HasPrefix(a, "-s="):
			snapRef = strings.TrimPrefix(a, "-s=")
		case strings.HasPrefix(a, "--snap="):
			snapRef = strings.TrimPrefix(a, "--snap=")
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for diff\n", a)
			return 2
		default:
			pos = append(pos, a)
		}
	}

	targets := pos
	if len(targets) == 0 {
		targets = []string{""}
	}

	ctx := context.Background()
	for _, rawTarget := range targets {
		target := resolveTargetPath(rawTarget, defaultTarget)
		tc, err := svc.ResolveContext(target)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		snaps, err := svc.ListFilteredSnapshots(ctx, tc)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		chosen, err := core.ResolveHeadRef(snaps, snapRef)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}

		if tc.IsDir {
			entries, usedFallback, err := svc.DiffDirectory(ctx, tc, chosen.Snapshot.Name, "")
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 1
			}
			mode := "zfs diff"
			if usedFallback {
				mode = "walk fallback"
			}
			fmt.Fprintf(stdout, "=== Diff (%s): @%s -> LIVE (%s) ===\n", mode, chosen.Snapshot.Name, displayRel(tc.RelPath))
			if len(entries) == 0 {
				fmt.Fprintln(stdout, "  (identical)")
				continue
			}
			for _, e := range entries {
				fmt.Fprintf(stdout, "  %s  %s\n", e.Kind, e.RelPath)
			}
			continue
		}

		res, err := svc.RenderFileDiff(ctx, chosen.SnapPath, tc.LivePath, core.DiffModeUnified, cfg.Tools.DiffRenderer)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		if res.Identical {
			fmt.Fprintf(stdout, "Identical: @%s vs LIVE (%s)\n", chosen.Snapshot.Name, displayRel(tc.RelPath))
			continue
		}
		fmt.Fprint(stdout, res.Content)
		if !strings.HasSuffix(res.Content, "\n") {
			fmt.Fprintln(stdout)
		}
	}
	return 0
}

func runRestore(svc core.Engine, cfg *config.Config, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	mode := core.RestoreSoft
	if cfg.Restore.DefaultMode == string(core.RestoreHard) {
		mode = core.RestoreHard
	}

	snapRef := "HEAD"
	snapExplicit := false
	dryRun := false
	printOnly := false
	noSnap := false
	useSudo := cfg.Privilege.RestoreSudo && os.Geteuid() != 0

	var beforeSep []string
	var afterSep []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs restore [--hard|--soft|--mixed] [-s SNAP] [-n|--dry] [-p] [--no-snap] [--sudo] [SNAP] [-- paths...]")
			return 0
		case a == "--hard":
			mode = core.RestoreHard
		case a == "--soft" || a == "--mixed":
			mode = core.RestoreSoft
		case a == "-s" || a == "--snap":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "Error: %s requires a snapshot argument\n", a)
				return 2
			}
			i++
			snapRef = args[i]
			snapExplicit = true
		case strings.HasPrefix(a, "-s="):
			snapRef = strings.TrimPrefix(a, "-s=")
			snapExplicit = true
		case strings.HasPrefix(a, "--snap="):
			snapRef = strings.TrimPrefix(a, "--snap=")
			snapExplicit = true
		case a == "-n" || a == "--dry" || a == "--dry-run":
			dryRun = true
		case a == "-p" || a == "--print":
			printOnly = true
		case a == "--no-snap":
			noSnap = true
		case a == "--sudo":
			useSudo = true
		case a == "--no-sudo":
			useSudo = false
		case a == "--":
			afterSep = append(afterSep, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for restore\n", a)
			return 2
		default:
			beforeSep = append(beforeSep, a)
		}
	}

	ctx := context.Background()
	var targets []string

	if !snapExplicit && len(beforeSep) > 0 {
		first := beforeSep[0]
		liveCandidate := resolveTargetPath(first, defaultTarget)
		_, lstatErr := os.Lstat(liveCandidate)
		liveExists := lstatErr == nil

		snapMatches := false
		if baseTC, err := svc.ResolveContext(resolveTargetPath("", defaultTarget)); err == nil {
			if baseSnaps, err := svc.ListFilteredSnapshots(ctx, baseTC); err == nil {
				if _, err := core.ResolveHeadRef(baseSnaps, first); err == nil {
					snapMatches = true
				}
			}
		}

		if snapMatches && liveExists {
			fmt.Fprintf(stderr, "Error: ambiguous argument %q matches both a snapshot and a live path; use -s %s or -- %s to disambiguate\n", first, first, first)
			return 2
		}
		if snapMatches || (isHeadRef(first) && !liveExists) {
			snapRef = first
			snapExplicit = true
			targets = append(targets, beforeSep[1:]...)
			targets = append(targets, afterSep...)
		} else {
			targets = append(targets, beforeSep...)
			targets = append(targets, afterSep...)
		}
	} else {
		targets = append(targets, beforeSep...)
		targets = append(targets, afterSep...)
	}

	if len(targets) == 0 {
		targets = []string{""}
	}

	preSnapped := make(map[string]bool)

	for _, rawTarget := range targets {
		target := resolveTargetPath(rawTarget, defaultTarget)
		tc, err := svc.ResolveContext(target)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		snaps, err := svc.ListFilteredSnapshots(ctx, tc)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		effectiveSnapRef := snapRef
		if !snapExplicit && tc.InitialSnap != "" {
			effectiveSnapRef = tc.InitialSnap
		}
		chosen, err := core.ResolveHeadRef(snaps, effectiveSnapRef)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}

		isDir := tc.IsDir
		if info, err := os.Lstat(chosen.SnapPath); err == nil {
			isDir = info.IsDir()
		}

		if printOnly {
			fmt.Fprintf(stdout, "snap: %s\nlive: %s\n", chosen.SnapPath, tc.LivePath)
			continue
		}

		opts := core.RestoreOptions{
			Dataset:            tc.Dataset,
			SnapName:           chosen.Snapshot.Name,
			SnapPath:           chosen.SnapPath,
			LivePath:           tc.LivePath,
			IsDir:              isDir,
			Mode:               mode,
			DryRun:             dryRun,
			AutoSnapshotBefore: cfg.Restore.AutoSnapshotBefore && !noSnap && !preSnapped[tc.Dataset],
			SnapshotPrefix:     cfg.Restore.SnapshotPrefix,
			UseSudo:            useSudo,
		}

		if dryRun {
			res, err := svc.DryRunRestore(ctx, opts)
			if err != nil {
				fmt.Fprintf(stderr, "Error: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "Command: %s\n", strings.Join(res.Command, " "))
			if res.Output != "" {
				fmt.Fprint(stdout, res.Output)
				if !strings.HasSuffix(res.Output, "\n") {
					fmt.Fprintln(stdout)
				}
			}
			continue
		}

		res, err := svc.ExecuteRestore(ctx, opts)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		if res.PreRestoreSnap != "" {
			preSnapped[tc.Dataset] = true
			fmt.Fprintf(stdout, "Pre-restore snapshot: %s@%s\n", tc.Dataset, res.PreRestoreSnap)
		}
		fmt.Fprintf(stdout, "Restored (%s): %s -> %s\n", mode, chosen.SnapPath, tc.LivePath)
		if res.Output != "" {
			fmt.Fprint(stdout, res.Output)
			if !strings.HasSuffix(res.Output, "\n") {
				fmt.Fprintln(stdout)
			}
		}
	}

	return 0
}

func runCommit(svc core.Engine, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	var msg string
	force := false
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs commit [-m \"message\"] [-f] [path]")
			return 0
		case a == "-m" || a == "--message":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "Error: %s requires a message argument\n", a)
				return 2
			}
			i++
			msg = args[i]
		case strings.HasPrefix(a, "-m="):
			msg = strings.TrimPrefix(a, "-m=")
		case strings.HasPrefix(a, "--message="):
			msg = strings.TrimPrefix(a, "--message=")
		case a == "-f" || a == "--force":
			force = true
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for commit\n", a)
			return 2
		default:
			pos = append(pos, a)
		}
	}

	var snapName string
	if msg == "" {
		snapName = time.Now().Local().Format("20060102_150405")
	} else {
		snapName = sanitizeSnapName(msg)
		if snapName == "" {
			fmt.Fprintf(stderr, "Error: snapshot name %q contains no valid characters\n", msg)
			return 2
		}
	}

	target := resolveTargetPath(firstOrEmpty(pos), defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	err = svc.CreateSnapshot(tc.Dataset, snapName)
	if errors.Is(err, backend.ErrSnapExists) && force {
		if derr := svc.DestroySnapshot(tc.Dataset, snapName); derr != nil {
			fmt.Fprintf(stderr, "Error: destroy existing snapshot %s@%s: %v\n", tc.Dataset, snapName, derr)
			return 1
		}
		err = svc.CreateSnapshot(tc.Dataset, snapName)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Created snapshot: %s@%s\n", tc.Dataset, snapName)
	return 0
}

func runDrop(svc core.Engine, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	var snapRef string
	snapExplicit := false
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs drop [-m name | SNAP] [path]")
			return 0
		case a == "-m" || a == "--name":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "Error: %s requires a snapshot name\n", a)
				return 2
			}
			i++
			snapRef = args[i]
			snapExplicit = true
		case strings.HasPrefix(a, "-m="):
			snapRef = strings.TrimPrefix(a, "-m=")
			snapExplicit = true
		case strings.HasPrefix(a, "--name="):
			snapRef = strings.TrimPrefix(a, "--name=")
			snapExplicit = true
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for drop\n", a)
			return 2
		default:
			pos = append(pos, a)
		}
	}

	var targetArg string
	if snapExplicit {
		targetArg = firstOrEmpty(pos)
	} else {
		if len(pos) == 0 {
			fmt.Fprintln(stderr, "Usage: lazyzfs drop [-m name | SNAP] [path]")
			return 2
		}
		snapRef = pos[0]
		if len(pos) > 1 {
			targetArg = pos[1]
		}
	}

	target := resolveTargetPath(targetArg, defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	snaps, err := svc.ListFilteredSnapshots(ctx, tc)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	chosen, err := core.ResolveHeadRef(snaps, snapRef)
	if err != nil && tc.RelPath != "" && !isHeadRef(snapRef) {
		rootTC := tc
		rootTC.RelPath = ""
		if rootSnaps, rerr := svc.ListFilteredSnapshots(ctx, rootTC); rerr == nil {
			chosen, err = core.ResolveHeadRef(rootSnaps, snapRef)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	if err := svc.DestroySnapshot(tc.Dataset, chosen.Snapshot.Name); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Destroyed snapshot: %s@%s\n", tc.Dataset, chosen.Snapshot.Name)
	return 0
}

func runPath(svc core.Engine, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	modeLive := false
	modeSnapRoot := false
	snapRef := "HEAD"
	snapExplicit := false
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs path [--live | --snap-root | -s SNAP] [path]")
			return 0
		case a == "--live":
			modeLive = true
		case a == "--snap-root":
			modeSnapRoot = true
		case a == "-s" || a == "--snap":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "Error: %s requires a snapshot argument\n", a)
				return 2
			}
			i++
			snapRef = args[i]
			snapExplicit = true
		case strings.HasPrefix(a, "-s="):
			snapRef = strings.TrimPrefix(a, "-s=")
			snapExplicit = true
		case strings.HasPrefix(a, "--snap="):
			snapRef = strings.TrimPrefix(a, "--snap=")
			snapExplicit = true
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "Error: unknown flag %q for path\n", a)
			return 2
		default:
			pos = append(pos, a)
		}
	}

	if modeLive && modeSnapRoot {
		fmt.Fprintln(stderr, "Error: --live and --snap-root cannot be combined")
		return 2
	}

	if modeSnapRoot {
		target := resolveTargetPath(firstOrEmpty(pos), defaultTarget)
		tc, err := svc.ResolveContext(target)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, filepath.Join(tc.Mountpoint, ".zfs", "snapshot"))
		return 0
	}

	if modeLive {
		target := resolveTargetPath(firstOrEmpty(pos), defaultTarget)
		tc, err := svc.ResolveContext(target)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		out := tc.LivePath
		if _, err := os.Stat(out); err != nil {
			out = tc.Mountpoint
		}
		fmt.Fprintln(stdout, out)
		return 0
	}

	ctx := context.Background()
	var targetArg string
	switch {
	case snapExplicit:
		targetArg = firstOrEmpty(pos)
	case len(pos) >= 2:
		snapRef = pos[0]
		targetArg = pos[1]
	case len(pos) == 1:
		candidate := pos[0]
		liveCandidate := resolveTargetPath(candidate, defaultTarget)
		_, lstatErr := os.Lstat(liveCandidate)
		liveExists := lstatErr == nil

		snapMatches := false
		if !liveExists {
			if baseTC, err := svc.ResolveContext(resolveTargetPath("", defaultTarget)); err == nil {
				if baseSnaps, err := svc.ListFilteredSnapshots(ctx, baseTC); err == nil {
					if _, err := core.ResolveHeadRef(baseSnaps, candidate); err == nil {
						snapMatches = true
					}
				}
			}
		}

		if (isHeadRef(candidate) && !liveExists) || snapMatches {
			snapRef = candidate
		} else {
			targetArg = candidate
		}
	}

	target := resolveTargetPath(targetArg, defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	snaps, err := svc.ListFilteredSnapshots(ctx, tc)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	chosen, err := core.ResolveHeadRef(snaps, snapRef)
	if err != nil && tc.RelPath != "" {
		rootTC := tc
		rootTC.RelPath = ""
		if rootSnaps, rerr := svc.ListFilteredSnapshots(ctx, rootTC); rerr == nil {
			chosen, err = core.ResolveHeadRef(rootSnaps, snapRef)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	snapPath := core.SnapshotTargetPath(tc.Mountpoint, chosen.Snapshot.Name, tc.RelPath)
	if _, err := os.Lstat(snapPath); err != nil {
		snapPath = core.SnapshotTargetPath(tc.Mountpoint, chosen.Snapshot.Name, "")
	}
	fmt.Fprintln(stdout, snapPath)
	return 0
}

func runCompleteSnaps(svc core.Engine, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs complete-snaps [path]")
			return 0
		case "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(stderr, "Error: unknown flag %q for complete-snaps\n", a)
				return 2
			}
			pos = append(pos, a)
		}
	}

	target := resolveTargetPath(firstOrEmpty(pos), defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	snaps, err := svc.ListFilteredSnapshots(context.Background(), tc)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	for _, s := range snaps {
		fmt.Fprintf(stdout, "%s\t%s\n", s.Label, s.Snapshot.Name)
	}
	return 0
}

func runInit(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: lazyzfs init <zsh|yazi>")
		return 2
	}
	switch args[0] {
	case "zsh":
		fmt.Fprint(stdout, ZshInitScript)
		return 0
	case "yazi":
		return runInitYazi(args[1:], stdout, stderr)
	case "-h", "--help":
		fmt.Fprintln(stdout, "Usage: lazyzfs init <zsh|yazi>")
		return 0
	default:
		fmt.Fprintf(stderr, "Error: unsupported init target %q (supported: zsh, yazi)\n", args[0])
		return 2
	}
}

func sanitizeSnapName(msg string) string {
	var b strings.Builder
	b.Grow(len(msg))
	for _, r := range msg {
		if unicode.IsSpace(r) {
			b.WriteByte('_')
			continue
		}
		if (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == ':' || r == '~' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isHeadRef(s string) bool {
	if s == "HEAD" {
		return true
	}
	if !strings.HasPrefix(s, "HEAD~") {
		return false
	}
	numStr := strings.TrimPrefix(s, "HEAD~")
	if numStr == "" {
		return false
	}
	n, err := strconv.Atoi(numStr)
	return err == nil && n >= 0
}

func resolveTargetPath(raw, defaultTarget string) string {
	if raw == "" {
		if defaultTarget != "" {
			return defaultTarget
		}
		cwd, err := os.Getwd()
		if err != nil {
			return "."
		}
		return cwd
	}
	if filepath.IsAbs(raw) {
		return raw
	}
	if defaultTarget != "" {
		return filepath.Join(defaultTarget, raw)
	}
	return raw
}

func firstOrEmpty(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func displayRel(rel string) string {
	if rel == "" {
		return "/"
	}
	return rel
}

func dateFormat(cfg *config.Config) string {
	if cfg != nil && cfg.UI.DateFormat != "" {
		return cfg.UI.DateFormat
	}
	return "2006-01-02 15:04"
}


// runStep implements `lazyzfs step [--all] <older|newer|live> [path]` for native Yazi Time Machine navigation.
// By default it deduplicates snapshots recursively for the target cwd (skipping unchanged snapshots);
// pass --all to step through every snapshot without deduplication.
// Output format (tab-separated): <target_dir>\t<label>\t<snap_name>\t<dataset>
// Exit code 3 indicates a timeline boundary (already at LIVE or oldest snapshot).
func runStep(svc core.Engine, args []string, defaultTarget string, stdout, stderr io.Writer) int {
	includeAll := false
	var pos []string
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: lazyzfs step [--all] <older|newer|live> [path]")
			return 0
		case "--all":
			includeAll = true
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		fmt.Fprintln(stdout, "Usage: lazyzfs step [--all] <older|newer|live> [path]")
		return 2
	}

	dir := strings.ToLower(pos[0])
	if dir != "older" && dir != "newer" && dir != "live" {
		fmt.Fprintf(stderr, "Error: step direction must be older, newer, or live (got %q)\n", pos[0])
		return 2
	}

	target := resolveTargetPath(firstOrEmpty(pos[1:]), defaultTarget)
	tc, err := svc.ResolveContext(target)
	if err != nil {
		fmt.Fprintf(stderr, "Not on a ZFS dataset: %v\n", err)
		return 1
	}

	if dir == "live" {
		if tc.InitialSnap == "" {
			fmt.Fprintln(stderr, "Already at LIVE")
			return 3
		}
		liveDir := nearestExistingDir(tc.LivePath, tc.Mountpoint)
		fmt.Fprintf(stdout, "%s\tLIVE\t\t%s\n", liveDir, tc.Dataset)
		return 0
	}

	ctx := context.Background()
	allSnaps, err := svc.ListFilteredSnapshots(ctx, tc)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if len(allSnaps) == 0 {
		fmt.Fprintf(stderr, "No snapshots found for %s\n", tc.Dataset)
		return 3
	}

	// Build full index map (0 = newest .. N-1 = oldest) so we can step cleanly even if
	// the user is currently inside a folded/deduplicated snapshot.
	snapRank := make(map[string]int, len(allSnaps))
	for i, s := range allSnaps {
		snapRank[s.Snapshot.Name] = i
	}

	snaps := allSnaps
	if !includeAll {
		versions, histErr := svc.FileHistory(ctx, tc, tc.RelPath, false)
		if histErr == nil && len(versions) > 0 {
			dedup := make([]core.SnapRef, 0, len(versions))
			for _, v := range versions {
				if v.Exists {
					dedup = append(dedup, v.SnapRef)
				}
			}
			if len(dedup) > 0 {
				snaps = dedup
			}
		}
	}

	// Current rank in full timeline: -1 = LIVE, 0..N-1 = snapshot index (larger = older).
	curRank := -1
	if tc.InitialSnap != "" {
		if r, ok := snapRank[tc.InitialSnap]; ok {
			curRank = r
		}
	}

	var chosen *core.SnapRef
	if dir == "older" {
		// Pick the first deduplicated snapshot strictly older than curRank.
		for i := range snaps {
			r := snapRank[snaps[i].Snapshot.Name]
			if r > curRank {
				chosen = &snaps[i]
				break
			}
		}
		if chosen == nil {
			fmt.Fprintln(stderr, "Already at oldest snapshot")
			return 3
		}
	} else { // newer
		if curRank <= -1 {
			fmt.Fprintln(stderr, "Already at LIVE")
			return 3
		}
		// Pick the oldest-among-newer deduplicated snapshot (closest strictly newer than curRank).
		for i := len(snaps) - 1; i >= 0; i-- {
			r := snapRank[snaps[i].Snapshot.Name]
			if r < curRank {
				chosen = &snaps[i]
				break
			}
		}
		if chosen == nil {
			liveDir := nearestExistingDir(tc.LivePath, tc.Mountpoint)
			fmt.Fprintf(stdout, "%s\tLIVE\t\t%s\n", liveDir, tc.Dataset)
			return 0
		}
	}

	snapRoot := filepath.Join(tc.Mountpoint, ".zfs", "snapshot", chosen.Snapshot.Name)
	snapDir := nearestExistingDir(chosen.SnapPath, snapRoot)
	fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", snapDir, chosen.Label, chosen.Snapshot.Name, tc.Dataset)
	return 0
}

func nearestExistingDir(target, floor string) string {
	cur := filepath.Clean(target)
	floor = filepath.Clean(floor)
	for {
		if info, err := os.Stat(cur); err == nil {
			if info.IsDir() {
				return cur
			}
			return filepath.Dir(cur)
		}
		if cur == floor || len(cur) <= len(floor) {
			return floor
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return floor
		}
		cur = parent
	}
}
