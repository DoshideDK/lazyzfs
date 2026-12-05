package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/DoshideDK/lazyzfs/internal/config"
	"github.com/DoshideDK/lazyzfs/internal/core"
)

func setupDemo(t *testing.T) (*backend.MockBackend, *core.Service, *config.Config) {
	t.Helper()
	mb, err := backend.SeedDemo(t.TempDir())
	if err != nil {
		t.Fatalf("SeedDemo failed: %v", err)
	}
	svc := core.NewService(mb)
	cfg := config.DefaultConfig()
	cfg.Tools.DiffRenderer = "builtin"
	return mb, svc, cfg
}

func runCLI(svc core.Engine, cfg *config.Config, defaultTarget string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Run(svc, cfg, args, defaultTarget, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestIsSubcommand(t *testing.T) {
	valid := []string{"log", "history", "diff", "restore", "commit", "drop", "path", "complete-snaps", "init"}
	for _, cmd := range valid {
		if !IsSubcommand(cmd) {
			t.Errorf("expected IsSubcommand(%q) == true", cmd)
		}
	}
	for _, bad := range []string{"", "tui", "unknown", "--help", "/tmp"} {
		if IsSubcommand(bad) {
			t.Errorf("expected IsSubcommand(%q) == false", bad)
		}
	}
}

func TestLogSubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "log")
	if code != 0 {
		t.Fatalf("log failed (code=%d): stderr=%s", code, errOut)
	}
	for _, want := range []string{"HEAD", "HEAD~1", "HEAD~2", "20261205_180000_cleanup", "20261205_140000_feat_a", "20261205_100000_init"} {
		if !strings.Contains(out, want) {
			t.Errorf("log output missing %q:\n%s", want, out)
		}
	}
}

func TestHistorySubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// README.md is untouched between init and feat_a, so default history deduplicates it.
	code, outDefault, errOut := runCLI(svc, cfg, mb.RootDir, "history", "README.md")
	if code != 0 {
		t.Fatalf("history default failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(outDefault, "20261205_180000_cleanup") {
		t.Errorf("expected cleanup snap in default history:\n%s", outDefault)
	}
	if strings.Contains(outDefault, "unchanged  ") {
		t.Errorf("default history should not list unchanged status rows:\n%s", outDefault)
	}

	code, outAll, errOut := runCLI(svc, cfg, mb.RootDir, "history", "--all", "README.md")
	if code != 0 {
		t.Fatalf("history --all failed (code=%d): stderr=%s", code, errOut)
	}
	for _, want := range []string{"20261205_180000_cleanup", "20261205_140000_feat_a", "20261205_100000_init", "unchanged"} {
		if !strings.Contains(outAll, want) {
			t.Errorf("history --all missing %q:\n%s", want, outAll)
		}
	}
}

func TestDiffSubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// Directory diff against HEAD.
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "diff")
	if code != 0 {
		t.Fatalf("diff dir failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "/src/main.go") || !strings.Contains(out, "/notes.md") {
		t.Errorf("diff dir missing expected paths:\n%s", out)
	}

	// File diff against HEAD~2 (init: hello v1 -> live: hello v3 live).
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "diff", "-s", "HEAD~2", "src/main.go")
	if code != 0 {
		t.Fatalf("diff file failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "hello v1") || !strings.Contains(out, "hello v3 live") {
		t.Errorf("diff file missing expected diff lines:\n%s", out)
	}

	// Multiple file paths in one invocation.
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "diff", "-s", "HEAD", "README.md", "src/main.go")
	if code != 0 {
		t.Fatalf("diff multi-file failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "Identical") || !strings.Contains(out, "hello v3 live") {
		t.Errorf("diff multi-file unexpected output:\n%s", out)
	}
}

func TestRestorePrintAndDryRun(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// -p print-only
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "restore", "-p", "HEAD~1", "src/main.go")
	if code != 0 {
		t.Fatalf("restore -p failed (code=%d): stderr=%s", code, errOut)
	}
	wantSnap := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_140000_feat_a", "src", "main.go")
	wantLive := filepath.Join(mb.RootDir, "src", "main.go")
	if !strings.Contains(out, "snap: "+wantSnap) || !strings.Contains(out, "live: "+wantLive) {
		t.Errorf("restore -p unexpected output:\n%s", out)
	}

	// -n dry-run does not modify live file
	before, err := os.ReadFile(wantLive)
	if err != nil {
		t.Fatalf("read live file: %v", err)
	}
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "restore", "-n", "HEAD~2", "src/main.go")
	if code != 0 {
		t.Fatalf("restore -n failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "rsync") || !strings.Contains(out, "--dry-run") {
		t.Errorf("restore -n missing rsync --dry-run command:\n%s", out)
	}
	after, err := os.ReadFile(wantLive)
	if err != nil {
		t.Fatalf("read live file after dry-run: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("dry-run modified live file")
	}
}

func TestRestoreSoftHardHeadAndPreSnapshot(t *testing.T) {
	// Test 1: Soft restore with pre-restore snapshot creation.
	mb, svc, cfg := setupDemo(t)
	cfg.Restore.AutoSnapshotBefore = true
	cfg.Restore.SnapshotPrefix = "pre-restore_"

	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "restore", "--soft", "HEAD~2", "--", "src/main.go")
	if code != 0 {
		t.Fatalf("restore --soft failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "Pre-restore snapshot: tank/demo@pre-restore_") {
		t.Errorf("expected pre-restore snapshot output, got:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(mb.RootDir, "src", "main.go"))
	if err != nil {
		t.Fatalf("read restored main.go: %v", err)
	}
	if !strings.Contains(string(data), "hello v1") {
		t.Errorf("expected hello v1 after HEAD~2 restore, got:\n%s", string(data))
	}
	// Verify pre-restore snapshot actually exists in backend.
	snaps, err := mb.ListSnapshots(mb.Dataset)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	foundPre := false
	for _, s := range snaps {
		if strings.HasPrefix(s.Name, "pre-restore_") {
			foundPre = true
			break
		}
	}
	if !foundPre {
		t.Errorf("pre-restore snapshot was not recorded in backend")
	}
	// Extra live file notes.md must still exist after soft restore.
	if _, err := os.Stat(filepath.Join(mb.RootDir, "notes.md")); err != nil {
		t.Errorf("notes.md should remain after soft restore: %v", err)
	}

	// Test 2: Hard restore on dataset root deletes extra live file notes.md.
	mb2, svc2, cfg2 := setupDemo(t)
	code, _, errOut = runCLI(svc2, cfg2, mb2.RootDir, "restore", "--hard", "--no-snap", "-s", "HEAD")
	if code != 0 {
		t.Fatalf("restore --hard failed (code=%d): stderr=%s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(mb2.RootDir, "notes.md")); !os.IsNotExist(err) {
		t.Errorf("notes.md should be deleted after hard restore, stat err=%v", err)
	}
	snaps2, _ := mb2.ListSnapshots(mb2.Dataset)
	if len(snaps2) != 3 {
		t.Errorf("--no-snap should not create extra snapshots, got %d", len(snaps2))
	}
}

func TestRestoreAmbiguityError(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// Create a live file with the exact name of an existing snapshot.
	ambig := "20261205_180000_cleanup"
	if err := os.WriteFile(filepath.Join(mb.RootDir, ambig), []byte("live file"), 0o644); err != nil {
		t.Fatalf("write ambiguous file: %v", err)
	}

	code, _, errOut := runCLI(svc, cfg, mb.RootDir, "restore", "-p", ambig)
	if code == 0 {
		t.Fatalf("expected non-zero exit on ambiguous snapshot/file argument")
	}
	if !strings.Contains(strings.ToLower(errOut), "ambiguous") {
		t.Errorf("expected ambiguity error message, got: %s", errOut)
	}

	// Disambiguating with -s succeeds.
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "restore", "-p", "-s", ambig)
	if code != 0 {
		t.Fatalf("restore -p -s %s failed (code=%d): stderr=%s", ambig, code, errOut)
	}
	if !strings.Contains(out, ambig) {
		t.Errorf("expected snapshot path in output:\n%s", out)
	}
}

func TestCommitSubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// Default timestamp commit.
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "commit")
	if code != 0 {
		t.Fatalf("commit default failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "Created snapshot: tank/demo@") {
		t.Errorf("unexpected commit output: %s", out)
	}

	// Sanitized -m message.
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "commit", "-m", "before upgrade! @v2.1")
	if code != 0 {
		t.Fatalf("commit -m failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "tank/demo@before_upgrade_v2.1") {
		t.Errorf("expected sanitized snap name before_upgrade_v2.1, got: %s", out)
	}

	// Duplicate without -f fails.
	code, _, errOut = runCLI(svc, cfg, mb.RootDir, "commit", "-m", "before upgrade! @v2.1")
	if code == 0 {
		t.Fatalf("expected duplicate commit without -f to fail")
	}
	if !strings.Contains(errOut, "already exists") {
		t.Errorf("expected already exists error, got: %s", errOut)
	}

	// Duplicate with -f overwrites cleanly.
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "commit", "-f", "-m", "before upgrade! @v2.1")
	if code != 0 {
		t.Fatalf("commit -f failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "tank/demo@before_upgrade_v2.1") {
		t.Errorf("unexpected commit -f output: %s", out)
	}
}

func TestDropSubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// Drop by HEAD~1 (20261205_140000_feat_a).
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "drop", "HEAD~1")
	if code != 0 {
		t.Fatalf("drop HEAD~1 failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "Destroyed snapshot: tank/demo@20261205_140000_feat_a") {
		t.Errorf("unexpected drop HEAD~1 output: %s", out)
	}

	// Drop by exact name via -m.
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "drop", "-m", "20261205_100000_init")
	if code != 0 {
		t.Fatalf("drop -m failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "Destroyed snapshot: tank/demo@20261205_100000_init") {
		t.Errorf("unexpected drop -m output: %s", out)
	}

	snaps, err := mb.ListSnapshots(mb.Dataset)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(snaps) != 1 || snaps[0].Name != "20261205_180000_cleanup" {
		t.Errorf("unexpected remaining snapshots: %+v", snaps)
	}
}

func TestPathSubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	// --snap-root
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "path", "--snap-root")
	if code != 0 {
		t.Fatalf("path --snap-root failed (code=%d): stderr=%s", code, errOut)
	}
	wantSnapRoot := filepath.Join(mb.RootDir, ".zfs", "snapshot")
	if strings.TrimSpace(out) != wantSnapRoot {
		t.Errorf("path --snap-root = %q, want %q", strings.TrimSpace(out), wantSnapRoot)
	}

	// -s HEAD~1 on subdir
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "path", "-s", "HEAD~1", "src")
	if code != 0 {
		t.Fatalf("path -s HEAD~1 src failed (code=%d): stderr=%s", code, errOut)
	}
	wantSub := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_140000_feat_a", "src")
	if strings.TrimSpace(out) != wantSub {
		t.Errorf("path -s HEAD~1 src = %q, want %q", strings.TrimSpace(out), wantSub)
	}

	// --live from inside snapshot path
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "path", "--live", wantSub)
	if code != 0 {
		t.Fatalf("path --live failed (code=%d): stderr=%s", code, errOut)
	}
	wantLive := filepath.Join(mb.RootDir, "src")
	if strings.TrimSpace(out) != wantLive {
		t.Errorf("path --live = %q, want %q", strings.TrimSpace(out), wantLive)
	}

	// --live fallback to mountpoint if live path no longer exists
	deletedSnapPath := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init", "config", "legacy.conf")
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "path", "--live", deletedSnapPath)
	if code != 0 {
		t.Fatalf("path --live fallback failed (code=%d): stderr=%s", code, errOut)
	}
	if strings.TrimSpace(out) != mb.RootDir {
		t.Errorf("path --live fallback = %q, want mountpoint %q", strings.TrimSpace(out), mb.RootDir)
	}

	// Snapshot path fallback to snapshot root if target does not exist in snapshot (notes.md is live-only).
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "path", "-s", "HEAD", "notes.md")
	if code != 0 {
		t.Fatalf("path fallback to snap root failed (code=%d): stderr=%s", code, errOut)
	}
	wantSnapFallback := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_180000_cleanup")
	if strings.TrimSpace(out) != wantSnapFallback {
		t.Errorf("path fallback = %q, want %q", strings.TrimSpace(out), wantSnapFallback)
	}
}

func TestCompleteSnapsSubcommand(t *testing.T) {
	mb, svc, cfg := setupDemo(t)

	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "complete-snaps")
	if code != 0 {
		t.Fatalf("complete-snaps failed (code=%d): stderr=%s", code, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{
		"HEAD\t20261205_180000_cleanup",
		"HEAD~1\t20261205_140000_feat_a",
		"HEAD~2\t20261205_100000_init",
	}
	if len(lines) != len(want) {
		t.Fatalf("complete-snaps lines = %v, want %v", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestInitZshSubcommand(t *testing.T) {
	code, out, errOut := runCLI(nil, nil, "", "init", "zsh")
	if code != 0 {
		t.Fatalf("init zsh failed (code=%d): stderr=%s", code, errOut)
	}
	required := []string{
		"lz()",
		"--cwd-file",
		"zsnap()",
		"zwd()",
		"alias zs='zwd'",
		"zl()",
		"zlog()",
		"zdiff()",
		"zhistory()",
		"zr()",
		"zcommit()",
		"zdrop()",
		"alias zrestore='zr'",
		"alias zreset='zr'",
		"alias zcheckout='zr'",
		"_lazyzfs_complete_snapshots()",
		"lazyzfs complete-snaps",
		"_describe -V",
		"-Q",
		"_comp_lazyzfs_snap()",
		"_comp_lazyzfs_zr()",
		"fzf-tab",
		"--no-sort",
		"compdef",
	}
	for _, token := range required {
		if !strings.Contains(out, token) {
			t.Errorf("init zsh script missing %q", token)
		}
	}

	// Unsupported shell returns non-zero.
	code, _, _ = runCLI(nil, nil, "", "init", "fish")
	if code == 0 {
		t.Errorf("expected non-zero exit for unsupported shell")
	}
}


func TestCLIStepNavigation(t *testing.T) {
	dir := t.TempDir()
	mb, err := backend.SeedDemo(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := core.NewService(mb)
	cfg := config.DefaultConfig()
	srcLive := filepath.Join(dir, "src")

	// LIVE -> newer is boundary (exit 3)
	var out, errBuf bytes.Buffer
	if code := Run(svc, cfg, []string{"step", "newer", srcLive}, "", &out, &errBuf); code != 3 {
		t.Fatalf("expected exit 3 at LIVE newer, got %d (out=%q err=%q)", code, out.String(), errBuf.String())
	}

	// LIVE -> older on /src deduplicates away 20261205_180000_cleanup (no changes under /src)
	// and lands directly on 20261205_140000_feat_a (HEAD~1).
	out.Reset()
	errBuf.Reset()
	if code := Run(svc, cfg, []string{"step", "older", srcLive}, "", &out, &errBuf); code != 0 {
		t.Fatalf("step older from LIVE failed: %d (%s)", code, errBuf.String())
	}
	parts := strings.Split(strings.TrimSpace(out.String()), "\t")
	if len(parts) != 4 || parts[1] != "HEAD~1" || parts[2] != "20261205_140000_feat_a" {
		t.Fatalf("expected deduplicated step to skip cleanup and land on feat_a, got: %q", out.String())
	}
	featADir := parts[0]

	// feat_a -> older goes to init (HEAD~2)
	out.Reset()
	errBuf.Reset()
	if code := Run(svc, cfg, []string{"step", "older", featADir}, "", &out, &errBuf); code != 0 {
		t.Fatalf("step older from feat_a failed: %d (%s)", code, errBuf.String())
	}
	parts = strings.Split(strings.TrimSpace(out.String()), "\t")
	if len(parts) != 4 || parts[1] != "HEAD~2" || parts[2] != "20261205_100000_init" {
		t.Fatalf("unexpected HEAD~2 step output: %q", out.String())
	}
	initDir := parts[0]

	// init -> live jumps straight back to live
	out.Reset()
	errBuf.Reset()
	if code := Run(svc, cfg, []string{"step", "live", initDir}, "", &out, &errBuf); code != 0 {
		t.Fatalf("step live failed: %d (%s)", code, errBuf.String())
	}
	parts = strings.Split(strings.TrimSpace(out.String()), "\t")
	if len(parts) != 4 || parts[0] != srcLive || parts[1] != "LIVE" {
		t.Fatalf("unexpected live step output: %q", out.String())
	}

	// feat_a -> newer returns to LIVE (since cleanup was deduplicated)
	out.Reset()
	errBuf.Reset()
	if code := Run(svc, cfg, []string{"step", "newer", featADir}, "", &out, &errBuf); code != 0 {
		t.Fatalf("step newer from feat_a failed: %d (%s)", code, errBuf.String())
	}
	parts = strings.Split(strings.TrimSpace(out.String()), "\t")
	if len(parts) != 4 || parts[0] != srcLive || parts[1] != "LIVE" {
		t.Fatalf("unexpected newer->LIVE output: %q", out.String())
	}

	// --all disables deduplication and lands on HEAD (cleanup)
	out.Reset()
	errBuf.Reset()
	if code := Run(svc, cfg, []string{"step", "--all", "older", srcLive}, "", &out, &errBuf); code != 0 {
		t.Fatalf("step --all older failed: %d (%s)", code, errBuf.String())
	}
	parts = strings.Split(strings.TrimSpace(out.String()), "\t")
	if len(parts) != 4 || parts[1] != "HEAD" || parts[2] != "20261205_180000_cleanup" {
		t.Fatalf("expected --all to land on HEAD (cleanup), got: %q", out.String())
	}
}
