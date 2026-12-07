package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreFromSnapshotPathInfersSnapshot(t *testing.T) {
	mb, svc, cfg := setupDemo(t)
	cfg.Restore.AutoSnapshotBefore = false

	// Target file inside oldest snapshot (20261205_100000_init, HEAD~2) without passing -s.
	oldSnapFile := filepath.Join(mb.RootDir, ".zfs", "snapshot", "20261205_100000_init", "src", "main.go")
	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "restore", "--hard", "--", oldSnapFile)
	if code != 0 {
		t.Fatalf("restore from snapshot path failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "20261205_100000_init") {
		t.Errorf("expected output to reference inferred snapshot 20261205_100000_init, got:\n%s", out)
	}

	got, err := os.ReadFile(filepath.Join(mb.RootDir, "src", "main.go"))
	if err != nil {
		t.Fatalf("read restored live file: %v", err)
	}
	if !strings.Contains(string(got), "hello v1") {
		t.Errorf("expected live main.go to be restored to v1 from inferred snapshot, got:\n%s", string(got))
	}

	// Explicit -s must still take precedence over the snapshot encoded in the path.
	code, out, errOut = runCLI(svc, cfg, mb.RootDir, "restore", "-p", "-s", "HEAD~1", "--", oldSnapFile)
	if code != 0 {
		t.Fatalf("restore -p -s HEAD~1 failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "20261205_140000_feat_a") {
		t.Errorf("expected explicit -s HEAD~1 to override path snapshot, got:\n%s", out)
	}
}

func TestMergeYaziKeymapTOML(t *testing.T) {
	t.Run("creates new file when empty", func(t *testing.T) {
		out, status, err := MergeYaziKeymapTOML("", "hard", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if status != "created" {
			t.Fatalf("status = %q, want created", status)
		}
		if !strings.Contains(out, "[mgr]") || !strings.Contains(out, `for = "linux"`) || !strings.Contains(out, `ya emit plugin zfs-restore;`) {
			t.Errorf("unexpected created keymap:\n%s", out)
		}
		if !strings.Contains(out, `stat -f -c "%T:%t" "$PWD"`) || !strings.Contains(out, `ya emit rename --cursor=before_ext`) {
			t.Errorf("expected ZFS guard and rename fallback in keymap:\n%s", out)
		}
		if !strings.Contains(out, `for = "macos", run = "rename --cursor=before_ext"`) || !strings.Contains(out, `for = "windows", run = "rename --cursor=before_ext"`) {
			t.Errorf("expected macOS and Windows native rename fallbacks in keymap:\n%s", out)
		}
	})

	t.Run("inserts into existing multiline prepend_keymap without clobbering multi-key r bindings", func(t *testing.T) {
		existing := `#:schema https://yazi-rs.github.io/schemas/keymap.json

[mgr]

prepend_keymap = [
  { on = "R", run = "reload", desc = "Refresh" },
  { on = ["'", "r"], run = "plugin yamb delete_by_key", desc = "Delete bookmark" },
  { on = ["g", "r"], run = "cd /", desc = "Go root" }
]
`
		out, status, err := MergeYaziKeymapTOML(existing, "hard", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if status != "inserted" {
			t.Fatalf("status = %q, want inserted", status)
		}
		if !strings.Contains(out, `{ on = ["g", "r"], run = "cd /", desc = "Go root" },`) {
			t.Errorf("expected trailing comma added to previous last entry:\n%s", out)
		}
		if !strings.Contains(out, `{ on = "r", for = "linux",`) || !strings.Contains(out, `ya emit plugin zfs-restore;`) {
			t.Errorf("expected zfs-restore binding inserted:\n%s", out)
		}

		// Idempotent second run.
		out2, status2, err := MergeYaziKeymapTOML(out, "hard", false)
		if err != nil {
			t.Fatalf("second merge error: %v", err)
		}
		if status2 != "unchanged" || out2 != out {
			t.Fatalf("expected unchanged on second merge, got status=%q", status2)
		}

		// Switching mode updates in place.
		out3, status3, err := MergeYaziKeymapTOML(out, "soft", false)
		if err != nil {
			t.Fatalf("mode switch error: %v", err)
		}
		if status3 != "updated" || !strings.Contains(out3, `ya emit plugin zfs-restore soft;`) {
			t.Fatalf("expected updated to soft mode, got status=%q:\n%s", status3, out3)
		}
	})

	t.Run("protects existing custom single-key r unless forced", func(t *testing.T) {
		existing := `[mgr]
prepend_keymap = [
  { on = "r", run = "rename", desc = "Custom rename" },
]
`
		if _, _, err := MergeYaziKeymapTOML(existing, "hard", false); err == nil {
			t.Fatalf("expected error when custom single-key r exists without --force")
		}

		out, status, err := MergeYaziKeymapTOML(existing, "hard", true)
		if err != nil {
			t.Fatalf("forced merge failed: %v", err)
		}
		if status != "updated" || !strings.Contains(out, `for = "linux"`) || !strings.Contains(out, `ya emit plugin zfs-restore;`) {
			t.Fatalf("expected forced replacement, got status=%q:\n%s", status, out)
		}
	})

	t.Run("upgrades legacy direct plugin zfs-restore entry in place", func(t *testing.T) {
		legacy := `[mgr]
prepend_keymap = [
  { on = "r", run = "plugin zfs-restore", desc = "Rename (or hard-restore to LIVE in ZFS snapshots)" },
]
`
		out, status, err := MergeYaziKeymapTOML(legacy, "hard", false)
		if err != nil {
			t.Fatalf("legacy upgrade failed: %v", err)
		}
		if status != "updated" || !strings.Contains(out, `for = "linux"`) || !strings.Contains(out, `for = "macos"`) || !strings.Contains(out, `for = "windows"`) {
			t.Fatalf("expected legacy entry upgraded with OS fallbacks, got status=%q:\n%s", status, out)
		}
		// Upgrading again must be idempotent.
		out2, status2, err := MergeYaziKeymapTOML(out, "hard", false)
		if err != nil {
			t.Fatalf("second legacy upgrade failed: %v", err)
		}
		if status2 != "unchanged" || out2 != out {
			t.Fatalf("expected unchanged on second run, got status=%q:\n%s", status2, out2)
		}
	})

	t.Run("handles mgr section without prepend_keymap", func(t *testing.T) {
		existing := `[mgr]
append_keymap = [
  { on = "x", run = "noop" },
]
`
		out, status, err := MergeYaziKeymapTOML(existing, "hard", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if status != "inserted" || !strings.Contains(out, "prepend_keymap = [") {
			t.Fatalf("expected prepend_keymap inserted, got status=%q:\n%s", status, out)
		}
	})

	t.Run("handles single-line prepend_keymap", func(t *testing.T) {
		existing := "[mgr]\nprepend_keymap = []\n"
		out, status, err := MergeYaziKeymapTOML(existing, "hard", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if status != "inserted" || !strings.Contains(out, `plugin zfs-restore`) {
			t.Fatalf("unexpected result status=%q:\n%s", status, out)
		}
	})

	t.Run("appends mgr section when missing", func(t *testing.T) {
		existing := "[input]\nprepend_keymap = []\n"
		out, status, err := MergeYaziKeymapTOML(existing, "hard", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if status != "inserted" || !strings.Contains(out, "[mgr]\nprepend_keymap = [") {
			t.Fatalf("unexpected result status=%q:\n%s", status, out)
		}
	})
}

func TestInitYaziSubcommandInstall(t *testing.T) {
	mb, svc, cfg := setupDemo(t)
	tmpCfg := t.TempDir()

	// Pre-populate an existing keymap.toml.
	origKeymap := "[mgr]\nprepend_keymap = [\n  { on = \"q\", run = \"close\", desc = \"Close\" },\n]\n"
	if err := os.WriteFile(filepath.Join(tmpCfg, "keymap.toml"), []byte(origKeymap), 0o644); err != nil {
		t.Fatalf("write seed keymap: %v", err)
	}

	code, out, errOut := runCLI(svc, cfg, mb.RootDir, "init", "yazi", "--install", "--config-dir", tmpCfg)
	if code != 0 {
		t.Fatalf("init yazi --install failed (code=%d): stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "zfs-restore.yazi/main.lua") || !strings.Contains(out, "(inserted)") {
		t.Errorf("unexpected stdout:\n%s", out)
	}

	pluginBytes, err := os.ReadFile(filepath.Join(tmpCfg, "plugins", "zfs-restore.yazi", "main.lua"))
	if err != nil {
		t.Fatalf("read installed plugin: %v", err)
	}
	if !strings.Contains(string(pluginBytes), "parse_zfs_snapshot_path") ||
		!strings.Contains(string(pluginBytes), "is_zfs_filesystem") ||
		!strings.Contains(string(pluginBytes), "has_lazyzfs") ||
		!strings.Contains(string(pluginBytes), "is_local_path") {
		t.Errorf("installed plugin missing expected ZFS/dotfiles safety guards")
	}

	keymapBytes, err := os.ReadFile(filepath.Join(tmpCfg, "keymap.toml"))
	if err != nil {
		t.Fatalf("read updated keymap: %v", err)
	}
	if !strings.Contains(string(keymapBytes), `on = "q"`) || !strings.Contains(string(keymapBytes), `plugin zfs-restore`) {
		t.Errorf("updated keymap missing original or new entry:\n%s", string(keymapBytes))
	}
}
