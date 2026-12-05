package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigTOMLRoundTrip(t *testing.T) {
	tomlStr := DefaultConfigTOML()
	cfg := DefaultConfig()
	if err := ParseInto([]byte(tomlStr), cfg); err != nil {
		t.Fatalf("DefaultConfigTOML failed to parse back: %v", err)
	}
	if act, state := cfg.Keymap.Resolve("y", ScopeSnapshots, ScopeGlobal); state != MatchExact || act != ActionSnapOpenExplorer {
		t.Fatalf("expected ActionSnapOpenExplorer, got %q (state=%v)", act, state)
	}
	if act, state := cfg.Keymap.Resolve("space", ScopeSnapshots); state != MatchExact || act != ActionSnapPinBase {
		t.Fatalf("expected ActionSnapPinBase for space, got %q (state=%v)", act, state)
	}
}

func TestKeymapChordResolution(t *testing.T) {
	km, err := BuildKeymap(nil)
	if err != nil {
		t.Fatalf("BuildKeymap failed: %v", err)
	}
	if _, state := km.Resolve("g", ScopeNav); state != MatchPrefix {
		t.Fatalf("expected MatchPrefix for 'g', got %v", state)
	}
	if act, state := km.Resolve("g g", ScopeNav); state != MatchExact || act != ActionNavTop {
		t.Fatalf("expected ActionNavTop for 'g g', got %q (%v)", act, state)
	}
}

func TestKeymapOverridesAndDisable(t *testing.T) {
	raw := `
[keybindings.snapshots]
open_explorer = ["o", "y"]
open_shell = []
`
	cfg := DefaultConfig()
	if err := ParseInto([]byte(raw), cfg); err != nil {
		t.Fatalf("ParseInto failed: %v", err)
	}

	if act, state := cfg.Keymap.Resolve("o", ScopeSnapshots); state != MatchExact || act != ActionSnapOpenExplorer {
		t.Fatalf("expected overridden key 'o' to map to ActionSnapOpenExplorer, got %q (%v)", act, state)
	}
	if _, state := cfg.Keymap.Resolve("S", ScopeSnapshots); state != MatchNone {
		t.Fatalf("expected disabled key 'S' to return MatchNone, got %v", state)
	}

	// Verify disabled action disappears from HelpItems.
	for _, h := range cfg.Keymap.HelpItems(ScopeSnapshots) {
		if h.Action == ActionSnapOpenShell {
			t.Fatalf("disabled action %s should not appear in HelpItems", h.Action)
		}
	}
}

func TestKeymapConflictDetection(t *testing.T) {
	raw := `
[keybindings.snapshots]
commit = ["y"]
`
	cfg := DefaultConfig()
	err := ParseInto([]byte(raw), cfg)
	if err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected conflict error, got %v", err)
	}
}

func TestKeymapUnknownActionRejected(t *testing.T) {
	raw := `
[keybindings.snapshots]
nonexistent_action = ["x"]
`
	cfg := DefaultConfig()
	err := ParseInto([]byte(raw), cfg)
	if err == nil || !strings.Contains(err.Error(), "unknown keybinding action") {
		t.Fatalf("expected unknown action error, got %v", err)
	}
}

func TestLoadCustomConfigFile(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "config.toml")
	content := `
[restore]
default_mode = "hard"
auto_snapshot_before = false
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Restore.DefaultMode != "hard" || cfg.Restore.AutoSnapshotBefore {
		t.Fatalf("unexpected restore config: %+v", cfg.Restore)
	}
}
