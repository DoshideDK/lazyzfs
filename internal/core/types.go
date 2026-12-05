package core

import (
	"context"
	"time"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

// TargetContext represents a normalized live + snapshot location on a ZFS dataset.
type TargetContext struct {
	Dataset     string // e.g. "tank/home"
	Mountpoint  string // e.g. "/home"
	RelPath     string // Leading-slash path relative to Mountpoint ("" for dataset root), e.g. "/dk/src"
	LivePath    string // Clean absolute path in live filesystem
	InitialSnap string // Non-empty if resolved from inside .zfs/snapshot/<snap>
	IsDir       bool   // Whether LivePath is currently a directory (best-effort)
}

// SnapRef pairs a snapshot with its relative HEAD~N index in the filtered timeline.
type SnapRef struct {
	Snapshot backend.Snapshot
	Index    int    // 0 = HEAD, 1 = HEAD~1, ...
	Label    string // "HEAD" or "HEAD~N"
	SnapPath string // Absolute path to RelPath inside this snapshot
}

// ChangeStatus describes how a file changed at a specific snapshot version.
type ChangeStatus string

const (
	StatusCreated   ChangeStatus = "created"
	StatusModified  ChangeStatus = "modified"
	StatusDeleted   ChangeStatus = "deleted"
	StatusUnchanged ChangeStatus = "unchanged"
)

// FileVersion represents a single point in a file/directory's deduplicated history.
type FileVersion struct {
	SnapRef     SnapRef
	Status      ChangeStatus
	Exists      bool
	IsDir       bool
	Size        int64
	SizeDelta   int64     // Difference vs previous existing version
	ModTime     time.Time // File mtime in snapshot
	Collapsed   int       // Number of adjacent identical older snapshots folded into this entry
}

// DiffMode selects how Preview renders a file.
type DiffMode string

const (
	DiffModeUnified DiffMode = "diff"
	DiffModeRaw     DiffMode = "raw"
)

// FileDiffResult holds rendered preview text for a file or directory.
type FileDiffResult struct {
	SnapPath   string
	LivePath   string
	Mode       DiffMode
	IsBinary   bool
	Identical  bool
	Renderer   string // "builtin", "delta", "difft", or "raw"
	Content    string // Rendered text (may contain ANSI escape codes)
	LinesAdded int
	LinesDel   int
}

// RestoreMode controls whether rsync deletes extra files in live.
type RestoreMode string

const (
	RestoreSoft RestoreMode = "soft"
	RestoreHard RestoreMode = "hard"
)

// RestoreOptions configures a restore or dry-run operation.
type RestoreOptions struct {
	Dataset            string
	SnapName           string
	SnapPath           string
	LivePath           string
	IsDir              bool
	Mode               RestoreMode
	DryRun             bool
	AutoSnapshotBefore bool
	SnapshotPrefix     string
	UseSudo            bool
}

// RestoreResult reports the outcome of a restore or dry-run.
type RestoreResult struct {
	Command        []string
	Output         string
	PreRestoreSnap string // Non-empty if an automatic safety snapshot was created
}

// Engine is the high-level core facade consumed by the TUI and CLI.
type Engine interface {
	ResolveContext(path string) (TargetContext, error)
	ListFilteredSnapshots(ctx context.Context, tc TargetContext) ([]SnapRef, error)
	FileHistory(ctx context.Context, tc TargetContext, relPath string, includeUnchanged bool) ([]FileVersion, error)
	DiffDirectory(ctx context.Context, tc TargetContext, fromSnap, toSnap string) ([]backend.DiffEntry, bool, error)
	RenderFileDiff(ctx context.Context, snapPath, livePath string, mode DiffMode, renderer string) (FileDiffResult, error)
	CreateSnapshot(dataset, snapName string) error
	DestroySnapshot(dataset, snapName string) error
	DryRunRestore(ctx context.Context, opts RestoreOptions) (RestoreResult, error)
	ExecuteRestore(ctx context.Context, opts RestoreOptions) (RestoreResult, error)
	BuildRestoreCommand(opts RestoreOptions) []string
}
