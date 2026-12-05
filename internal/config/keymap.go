package config

import (
	"fmt"
	"sort"
	"strings"
)

// Scope defines the UI context in which a keybinding is active.
type Scope string

const (
	ScopeGlobal    Scope = "global"
	ScopeNav       Scope = "nav"
	ScopeSnapshots Scope = "snapshots"
	ScopeFiles     Scope = "files"
	ScopePreview   Scope = "preview"
)

// ActionID uniquely identifies a semantic user action, decoupled from physical keys.
type ActionID string

const (
	// Global
	ActionQuit           ActionID = "global.quit"
	ActionQuitCD         ActionID = "global.quit_cd"
	ActionHelp           ActionID = "global.help"
	ActionFocusNext      ActionID = "global.focus_next"
	ActionFocusPrev      ActionID = "global.focus_prev"
	ActionFocusSnapshots ActionID = "global.focus_snapshots"
	ActionFocusFiles     ActionID = "global.focus_files"
	ActionFocusPreview   ActionID = "global.focus_preview"
	ActionRefresh        ActionID = "global.refresh"
	ActionSearch         ActionID = "global.search"
	ActionCancel         ActionID = "global.cancel"

	// Navigation (shared by list panels)
	ActionNavDown     ActionID = "nav.down"
	ActionNavUp       ActionID = "nav.up"
	ActionNavTop      ActionID = "nav.top"
	ActionNavBottom   ActionID = "nav.bottom"
	ActionNavPageDown ActionID = "nav.page_down"
	ActionNavPageUp   ActionID = "nav.page_up"

	// Snapshots panel
	ActionSnapCommit            ActionID = "snapshots.commit"
	ActionSnapDrop              ActionID = "snapshots.drop"
	ActionSnapPinBase           ActionID = "snapshots.pin_base"
	ActionSnapToggleChangedOnly ActionID = "snapshots.toggle_changed_only"
	ActionSnapOpenExplorer      ActionID = "snapshots.open_explorer"
	ActionSnapOpenShell         ActionID = "snapshots.open_shell"
	ActionSnapRestoreDir        ActionID = "snapshots.restore_dir"

	// Files panel
	ActionFileHistory      ActionID = "files.history"
	ActionFileRestore      ActionID = "files.restore"
	ActionFileOpenDifftool ActionID = "files.open_difftool"
	ActionFileOpenExplorer ActionID = "files.open_explorer"
	ActionFileToggleTree   ActionID = "files.toggle_tree"
	ActionFileEnter        ActionID = "files.enter"

	// Preview panel
	ActionPreviewToggleMode  ActionID = "preview.toggle_mode"
	ActionPreviewToggleBase  ActionID = "preview.toggle_base"
	ActionPreviewScrollLeft  ActionID = "preview.scroll_left"
	ActionPreviewScrollRight ActionID = "preview.scroll_right"
	ActionPreviewFullscreen  ActionID = "preview.fullscreen"
)

// ActionSpec holds metadata and default bindings for a single semantic action.
type ActionSpec struct {
	ID          ActionID
	Scope       Scope
	KeyName     string   // TOML key name inside [keybindings.<scope>]
	DefaultKeys []string // Default key sequences (e.g. "g g", "ctrl+c")
	ShortDesc   string   // Concise label for bottom help bar
	LongDesc    string   // Detailed description for help modal
	Priority    int      // Lower number = higher priority in help bar
}

// MatchState represents the outcome of matching a key sequence against a Keymap.
type MatchState int

const (
	MatchNone MatchState = iota
	MatchPrefix
	MatchExact
)

// HelpEntry is a dynamically generated hint entry for UI rendering.
type HelpEntry struct {
	Action    ActionID
	Keys      []string
	ShortDesc string
	LongDesc  string
	Priority  int
}

// Registry contains every supported action in lazyzfs.
var Registry = []ActionSpec{
	// Global
	{ActionQuit, ScopeGlobal, "quit", []string{"q", "ctrl+c"}, "quit", "Quit lazyzfs (or close modal)", 100},
	{ActionQuitCD, ScopeGlobal, "quit_cd", []string{"Q"}, "quit+cd", "Quit and cd shell to active directory", 101},
	{ActionHelp, ScopeGlobal, "help", []string{"?"}, "help", "Toggle keybinding help modal", 90},
	{ActionFocusNext, ScopeGlobal, "focus_next", []string{"tab", "l", "right"}, "next pane", "Focus next panel", 80},
	{ActionFocusPrev, ScopeGlobal, "focus_prev", []string{"shift+tab", "h", "left"}, "prev pane", "Focus previous panel", 81},
	{ActionFocusSnapshots, ScopeGlobal, "focus_snapshots", []string{"1"}, "snapshots", "Focus snapshots panel", 85},
	{ActionFocusFiles, ScopeGlobal, "focus_files", []string{"2"}, "files", "Focus files panel", 86},
	{ActionFocusPreview, ScopeGlobal, "focus_preview", []string{"3"}, "preview", "Focus preview panel", 87},
	{ActionRefresh, ScopeGlobal, "refresh", []string{"R"}, "refresh", "Reload snapshots and live state", 70},
	{ActionSearch, ScopeGlobal, "search", []string{"/"}, "search", "Filter items in current panel", 60},
	{ActionCancel, ScopeGlobal, "cancel", []string{"esc"}, "cancel", "Clear filter or close modal", 95},

	// Navigation
	{ActionNavDown, ScopeNav, "down", []string{"j", "down"}, "down", "Move cursor down", 50},
	{ActionNavUp, ScopeNav, "up", []string{"k", "up"}, "up", "Move cursor up", 51},
	{ActionNavTop, ScopeNav, "top", []string{"g g", "home"}, "top", "Jump to top", 55},
	{ActionNavBottom, ScopeNav, "bottom", []string{"G", "end"}, "bottom", "Jump to bottom", 56},
	{ActionNavPageDown, ScopeNav, "page_down", []string{"ctrl+d", "pgdown"}, "page down", "Scroll half-page down", 57},
	{ActionNavPageUp, ScopeNav, "page_up", []string{"ctrl+u", "pgup"}, "page up", "Scroll half-page up", 58},

	// Snapshots
	{ActionSnapOpenExplorer, ScopeSnapshots, "open_explorer", []string{"y"}, "yazi", "Open snapshot directory in explorer", 10},
	{ActionSnapRestoreDir, ScopeSnapshots, "restore_dir", []string{"r"}, "restore", "Restore current directory from snapshot", 15},
	{ActionSnapCommit, ScopeSnapshots, "commit", []string{"c"}, "commit", "Create a new ZFS snapshot", 20},
	{ActionSnapDrop, ScopeSnapshots, "drop", []string{"D"}, "drop", "Destroy selected snapshot", 25},
	{ActionSnapPinBase, ScopeSnapshots, "pin_base", []string{" "}, "pin base", "Pin/unpin base snapshot for A..B diff", 30},
	{ActionSnapToggleChangedOnly, ScopeSnapshots, "toggle_changed_only", []string{"f"}, "changed only", "Toggle changed-only snapshots filter", 35},
	{ActionSnapOpenShell, ScopeSnapshots, "open_shell", []string{"S"}, "shell", "Open subshell in snapshot directory", 40},

	// Files
	{ActionFileHistory, ScopeFiles, "history", []string{"H"}, "history", "Open single-file/dir history view", 10},
	{ActionFileRestore, ScopeFiles, "restore", []string{"r"}, "restore", "Restore selected file/dir from snapshot", 15},
	{ActionFileOpenDifftool, ScopeFiles, "open_difftool", []string{"e"}, "merge", "Open interactive diff/merge tool", 20},
	{ActionFileOpenExplorer, ScopeFiles, "open_explorer", []string{"y"}, "yazi", "Open snapshot path in explorer", 25},
	{ActionFileToggleTree, ScopeFiles, "toggle_tree", []string{"t"}, "tree", "Toggle changed list vs full tree", 30},
	{ActionFileEnter, ScopeFiles, "enter", []string{"enter"}, "open", "Expand directory or focus preview", 35},

	// Preview
	{ActionPreviewToggleMode, ScopePreview, "toggle_mode", []string{"v"}, "diff/raw", "Toggle diff view vs raw file content", 10},
	{ActionPreviewToggleBase, ScopePreview, "toggle_base", []string{"b"}, "base", "Toggle compare against Live vs Previous", 15},
	{ActionPreviewFullscreen, ScopePreview, "fullscreen", []string{"z"}, "zoom", "Toggle fullscreen preview", 20},
	{ActionPreviewScrollLeft, ScopePreview, "scroll_left", []string{"["}, "left", "Scroll preview horizontally left", 30},
	{ActionPreviewScrollRight, ScopePreview, "scroll_right", []string{"]"}, "right", "Scroll preview horizontally right", 31},
}

// Keymap stores compiled, conflict-checked bindings for runtime lookup and dynamic help rendering.
type Keymap struct {
	specs    map[ActionID]ActionSpec
	bindings map[ActionID][]string
	// exact[scope][normalizedSeq] = ActionID
	exact map[Scope]map[string]ActionID
	// prefixes[scope][normalizedPrefix] = true (for multi-key chords like "g g")
	prefixes map[Scope]map[string]bool
}

// BuildKeymap compiles default specs merged with user overrides and validates conflicts.
func BuildKeymap(overrides map[string]map[string][]string) (*Keymap, error) {
	km := &Keymap{
		specs:    make(map[ActionID]ActionSpec, len(Registry)),
		bindings: make(map[ActionID][]string, len(Registry)),
		exact:    make(map[Scope]map[string]ActionID),
		prefixes: make(map[Scope]map[string]bool),
	}

	// Index specs by scope + keyName for validation.
	byScopeName := make(map[Scope]map[string]ActionSpec)
	for _, spec := range Registry {
		km.specs[spec.ID] = spec
		keysCopy := make([]string, len(spec.DefaultKeys))
		copy(keysCopy, spec.DefaultKeys)
		km.bindings[spec.ID] = keysCopy

		if byScopeName[spec.Scope] == nil {
			byScopeName[spec.Scope] = make(map[string]ActionSpec)
		}
		byScopeName[spec.Scope][spec.KeyName] = spec
	}

	// Apply user overrides with strict validation.
	for scopeStr, actions := range overrides {
		scope := Scope(scopeStr)
		validActions, ok := byScopeName[scope]
		if !ok {
			return nil, fmt.Errorf("unknown keybinding scope %q", scopeStr)
		}
		for name, keys := range actions {
			spec, ok := validActions[name]
			if !ok {
				return nil, fmt.Errorf("unknown keybinding action %q in scope %q", name, scopeStr)
			}
			// Explicit empty slice disables the binding.
			normalized := make([]string, 0, len(keys))
			for _, k := range keys {
				nk := normalizeKeySeq(k)
				if nk != "" {
					normalized = append(normalized, nk)
				}
			}
			km.bindings[spec.ID] = normalized
		}
	}

	// Build lookup tables and detect same-scope conflicts.
	for _, spec := range Registry {
		scope := spec.Scope
		if km.exact[scope] == nil {
			km.exact[scope] = make(map[string]ActionID)
			km.prefixes[scope] = make(map[string]bool)
		}
		for _, rawKey := range km.bindings[spec.ID] {
			seq := normalizeKeySeq(rawKey)
			if seq == "" {
				continue
			}
			if prev, exists := km.exact[scope][seq]; exists && prev != spec.ID {
				return nil, fmt.Errorf("keybinding conflict in scope %q: %q bound to both %q and %q", scope, seq, prev, spec.ID)
			}
			km.exact[scope][seq] = spec.ID

			// Register proper prefixes for chord support (e.g. "g g" -> prefix "g").
			parts := splitKeySeq(seq)
			for i := 1; i < len(parts); i++ {
				prefix := strings.Join(parts[:i], " ")
				km.prefixes[scope][prefix] = true
			}
		}
	}

	// Detect exact-vs-prefix ambiguity within the same scope.
	for scope, exactMap := range km.exact {
		for seq, act := range exactMap {
			if km.prefixes[scope][seq] {
				return nil, fmt.Errorf("keybinding ambiguity in scope %q: %q (%s) is also a prefix of another chord", scope, seq, act)
			}
		}
	}

	return km, nil
}

// Resolve matches a key sequence across the provided scopes in priority order (e.g. active pane, nav, global).
func (km *Keymap) Resolve(seq string, scopes ...Scope) (ActionID, MatchState) {
	norm := normalizeKeySeq(seq)
	hasPrefix := false
	for _, scope := range scopes {
		if act, ok := km.exact[scope][norm]; ok {
			return act, MatchExact
		}
		if km.prefixes[scope][norm] {
			hasPrefix = true
		}
	}
	if hasPrefix {
		return "", MatchPrefix
	}
	return "", MatchNone
}

// KeysFor returns the active key bindings for an ActionID.
func (km *Keymap) KeysFor(id ActionID) []string {
	keys := km.bindings[id]
	out := make([]string, len(keys))
	copy(out, keys)
	return out
}

// HelpItems returns dynamically generated help entries for the given scopes, sorted by priority.
func (km *Keymap) HelpItems(scopes ...Scope) []HelpEntry {
	scopeSet := make(map[Scope]bool, len(scopes))
	for _, s := range scopes {
		scopeSet[s] = true
	}

	var items []HelpEntry
	for _, spec := range Registry {
		if !scopeSet[spec.Scope] {
			continue
		}
		keys := km.bindings[spec.ID]
		if len(keys) == 0 {
			continue // disabled by user
		}
		displayKeys := make([]string, len(keys))
		for i, k := range keys {
			displayKeys[i] = FormatKeyDisplay(k)
		}
		items = append(items, HelpEntry{
			Action:    spec.ID,
			Keys:      displayKeys,
			ShortDesc: spec.ShortDesc,
			LongDesc:  spec.LongDesc,
			Priority:  spec.Priority,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Priority != items[j].Priority {
			return items[i].Priority < items[j].Priority
		}
		return items[i].Action < items[j].Action
	})
	return items
}

// FormatKeyDisplay renders keys in a user-friendly form (e.g. " " -> "space").
func FormatKeyDisplay(seq string) string {
	if seq == " " {
		return "space"
	}
	return seq
}

func normalizeKeySeq(s string) string {
	if s == " " || strings.EqualFold(strings.TrimSpace(s), "space") {
		return " "
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	for i, f := range fields {
		if strings.EqualFold(f, "space") {
			fields[i] = "space"
		}
	}
	return strings.Join(fields, " ")
}

func splitKeySeq(norm string) []string {
	if norm == " " {
		return []string{" "}
	}
	return strings.Fields(norm)
}
