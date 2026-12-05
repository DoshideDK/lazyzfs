package core

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

const defaultPreRestorePrefix = "pre-restore_"

// BuildRestoreCommand constructs the exact rsync argument slice for a restore or dry-run.
// It avoids -z for fast local ZFS I/O and enforces trailing-slash semantics for directories.
func BuildRestoreCommand(opts RestoreOptions) []string {
	args := make([]string, 0, 8)
	if opts.UseSudo {
		args = append(args, "sudo")
	}
	args = append(args, "rsync", "-a", "--itemize-changes")
	if opts.IsDir {
		args = append(args, "--exclude=.zfs")
	}
	if opts.Mode == RestoreHard {
		args = append(args, "--delete")
	}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}

	src := opts.SnapPath
	dst := opts.LivePath
	if opts.IsDir {
		src = strings.TrimRight(src, "/") + "/"
		dst = strings.TrimRight(dst, "/") + "/"
	}
	args = append(args, src, dst)
	return args
}

// DryRunRestore previews a restore operation using rsync --dry-run without modifying any files.
func DryRunRestore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if _, err := os.Lstat(opts.SnapPath); err != nil {
		return RestoreResult{}, fmt.Errorf("validate snapshot source %s: %w", opts.SnapPath, err)
	}

	opts.DryRun = true
	cmdArgs := BuildRestoreCommand(opts)

	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	out, err := cmd.CombinedOutput()
	res := RestoreResult{
		Command: cmdArgs,
		Output:  string(out),
	}
	if err != nil {
		return res, fmt.Errorf("dry-run rsync restore: %w (output: %s)", err, strings.TrimSpace(res.Output))
	}
	return res, nil
}

// ExecuteRestore performs an rsync restore from snapshot to live.
// When AutoSnapshotBefore is enabled (and not in DryRun mode), it first creates a safety snapshot.
func ExecuteRestore(ctx context.Context, b backend.Backend, opts RestoreOptions) (RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if _, err := os.Lstat(opts.SnapPath); err != nil {
		return RestoreResult{}, fmt.Errorf("validate snapshot source %s: %w", opts.SnapPath, err)
	}

	if opts.DryRun {
		return DryRunRestore(ctx, opts)
	}

	var res RestoreResult

	// Create safety snapshot before mutating live data.
	if opts.AutoSnapshotBefore && b != nil && opts.Dataset != "" {
		prefix := opts.SnapshotPrefix
		if prefix == "" {
			prefix = defaultPreRestorePrefix
		}
		snapName := prefix + time.Now().UTC().Format("20060102_150405")
		if err := b.CreateSnapshot(opts.Dataset, snapName); err != nil {
			return RestoreResult{}, fmt.Errorf("create pre-restore snapshot %s@%s: %w", opts.Dataset, snapName, err)
		}
		res.PreRestoreSnap = snapName
	}

	// Ensure target directory exists before invoking rsync.
	targetDir := filepath.Dir(opts.LivePath)
	if opts.IsDir {
		targetDir = opts.LivePath
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return res, fmt.Errorf("ensure restore target dir %s: %w", targetDir, err)
	}

	cmdArgs := BuildRestoreCommand(opts)
	res.Command = cmdArgs

	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	out, err := cmd.CombinedOutput()
	res.Output = string(out)
	if err != nil {
		return res, fmt.Errorf("execute rsync restore: %w (output: %s)", err, strings.TrimSpace(res.Output))
	}
	return res, nil
}
