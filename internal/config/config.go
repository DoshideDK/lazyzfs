package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

// ToolsConfig defines external CLI tools invoked by zfs-tui.
type ToolsConfig struct {
	Explorer     []string `toml:"explorer"`
	Difftool     []string `toml:"difftool"`
	DiffRenderer string   `toml:"diff_renderer"` // auto | builtin | delta | difft
}

// RestoreConfig defines default behaviors for rsync restore.
type RestoreConfig struct {
	DefaultMode        string `toml:"default_mode"` // soft | hard
	AutoSnapshotBefore bool   `toml:"auto_snapshot_before"`
	SnapshotPrefix     string `toml:"snapshot_prefix"`
}

// UIConfig defines general UI preferences.
type UIConfig struct {
	ShowHelpBar bool   `toml:"show_help_bar"`
	Mouse       bool   `toml:"mouse"`
	DateFormat  string `toml:"date_format"`
}

// PrivilegeConfig controls privilege escalation for ztui, zfs, and rsync.
type PrivilegeConfig struct {
	AutoElevate bool   `toml:"auto_elevate"` // Automatically re-exec ztui via passwordless `sudo -n -E` (like `s ztui`)
	ZFSSudo     string `toml:"zfs_sudo"`     // auto | always | never
	RestoreSudo bool   `toml:"restore_sudo"` // default UseSudo for restore modal & CLI zr when non-root
}

// Config is the root configuration structure loaded from config.toml.
type Config struct {
	Tools       ToolsConfig                    `toml:"tools"`
	Restore     RestoreConfig                  `toml:"restore"`
	UI          UIConfig                       `toml:"ui"`
	Privilege   PrivilegeConfig                `toml:"privilege"`
	Keybindings map[string]map[string][]string `toml:"keybindings"`

	// Keymap is compiled after loading and validating Keybindings.
	Keymap *Keymap `toml:"-"`
}

// DefaultConfig returns a complete Config populated with sensible defaults.
func DefaultConfig() *Config {
	cfg := &Config{
		Tools: ToolsConfig{
			Explorer:     []string{"yazi", "{{.Path}}"},
			Difftool:     []string{"nvim", "-d", "-R", "{{.SnapPath}}", "{{.LivePath}}"},
			DiffRenderer: "auto",
		},
		Restore: RestoreConfig{
			DefaultMode:        "soft",
			AutoSnapshotBefore: true,
			SnapshotPrefix:     "pre-restore_",
		},
		UI: UIConfig{
			ShowHelpBar: true,
			Mouse:       true,
			DateFormat:  "2006-01-02 15:04",
		},
		Privilege: PrivilegeConfig{
			AutoElevate: true,
			ZFSSudo:     "auto",
			RestoreSudo: false,
		},
		Keybindings: make(map[string]map[string][]string),
	}
	km, err := BuildKeymap(nil)
	if err != nil {
		panic(fmt.Sprintf("invalid default keymap: %v", err))
	}
	cfg.Keymap = km
	return cfg
}

// DefaultConfigPath returns the XDG-compliant default config file path.
// It prefers ~/.config/lazyzfs/config.toml and falls back to ~/.config/zfs-tui/config.toml if present.
func DefaultConfigPath() string {
	var base string
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		base = xdg
	} else if home, err := os.UserHomeDir(); err == nil {
		base = filepath.Join(home, ".config")
	}
	if base == "" {
		return ""
	}
	primary := filepath.Join(base, "lazyzfs", "config.toml")
	if _, err := os.Stat(primary); err == nil {
		return primary
	}
	legacy := filepath.Join(base, "zfs-tui", "config.toml")
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return primary
}

// Load reads configuration from customPath (or the default XDG path if empty).
// If the default config file does not exist, DefaultConfig is returned without error.
func Load(customPath string) (*Config, error) {
	cfg := DefaultConfig()

	path := customPath
	explicit := customPath != ""
	if !explicit {
		path = DefaultConfigPath()
	}
	if path == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !explicit {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}

	if err := ParseInto(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	return cfg, nil
}

// ParseInto decodes TOML bytes onto an existing Config and validates it.
func ParseInto(data []byte, cfg *Config) error {
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return fmt.Errorf("unknown config key(s): %v", undecoded)
	}
	if cfg.Restore.DefaultMode != "soft" && cfg.Restore.DefaultMode != "hard" {
		return fmt.Errorf("restore.default_mode must be 'soft' or 'hard', got %q", cfg.Restore.DefaultMode)
	}
	switch cfg.Tools.DiffRenderer {
	case "auto", "builtin", "delta", "difft":
	default:
		return fmt.Errorf("tools.diff_renderer must be one of auto|builtin|delta|difft, got %q", cfg.Tools.DiffRenderer)
	}
	switch cfg.Privilege.ZFSSudo {
	case "auto", "always", "never":
	default:
		return fmt.Errorf("privilege.zfs_sudo must be one of auto|always|never, got %q", cfg.Privilege.ZFSSudo)
	}

	km, err := BuildKeymap(cfg.Keybindings)
	if err != nil {
		return err
	}
	cfg.Keymap = km
	return nil
}

// DefaultConfigTOML renders a documented TOML template reflecting all default settings and keybindings.
func DefaultConfigTOML() string {
	var buf bytes.Buffer
	buf.WriteString("# lazyzfs configuration file\n")
	buf.WriteString("# Default location: ~/.config/lazyzfs/config.toml\n\n")

	buf.WriteString("[tools]\n")
	buf.WriteString("# External file manager invoked on snapshot paths ({{.Path}})\n")
	buf.WriteString("explorer = [\"yazi\", \"{{.Path}}\"]\n")
	buf.WriteString("# Interactive diff/merge tool ({{.SnapPath}}, {{.LivePath}})\n")
	buf.WriteString("difftool = [\"nvim\", \"-d\", \"-R\", \"{{.SnapPath}}\", \"{{.LivePath}}\"]\n")
	buf.WriteString("# Diff renderer: \"auto\" | \"builtin\" | \"delta\" | \"difft\"\n")
	buf.WriteString("diff_renderer = \"auto\"\n\n")

	buf.WriteString("[restore]\n")
	buf.WriteString("# \"soft\" keeps extra live files; \"hard\" passes --delete to rsync\n")
	buf.WriteString("default_mode = \"soft\"\n")
	buf.WriteString("auto_snapshot_before = true\n")
	buf.WriteString("snapshot_prefix = \"pre-restore_\"\n\n")

	buf.WriteString("[ui]\n")
	buf.WriteString("show_help_bar = true\n")
	buf.WriteString("mouse = true\n")
	buf.WriteString("date_format = \"2006-01-02 15:04\"\n\n")

	buf.WriteString("[privilege]\n")
	buf.WriteString("# Automatically re-exec ztui via passwordless `sudo -n -E` preserving HOME & PATH (equivalent to `s ztui`)\n")
	buf.WriteString("auto_elevate = true\n")
	buf.WriteString("# Fallback when running non-root: \"auto\" (try sudo -n on permission denied) | \"always\" | \"never\"\n")
	buf.WriteString("zfs_sudo = \"auto\"\n")
	buf.WriteString("# Default to `sudo rsync` for restore modal & CLI zr when non-root\n")
	buf.WriteString("restore_sudo = false\n\n")

	buf.WriteString("# Keybindings (override only what you want; set [] to disable)\n")
	scopes := []Scope{ScopeGlobal, ScopeNav, ScopeSnapshots, ScopeFiles, ScopePreview}
	for _, scope := range scopes {
		fmt.Fprintf(&buf, "[keybindings.%s]\n", scope)
		for _, spec := range Registry {
			if spec.Scope != scope {
				continue
			}
			fmt.Fprintf(&buf, "%s = [", spec.KeyName)
			for i, k := range spec.DefaultKeys {
				if i > 0 {
					buf.WriteString(", ")
				}
				if k == " " {
					fmt.Fprintf(&buf, "%q", "space")
				} else {
					fmt.Fprintf(&buf, "%q", k)
				}
			}
			fmt.Fprintf(&buf, "] # %s\n", spec.LongDesc)
		}
		buf.WriteString("\n")
	}

	return buf.String()
}
