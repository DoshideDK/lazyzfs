package backend

import (
	"errors"
	"time"
)

var (
	// ErrNotZFS indicates the target path is not backed by a ZFS dataset.
	ErrNotZFS = errors.New("path is not on a ZFS dataset")
	// ErrDiffUnavailable indicates native zfs diff cannot be used (e.g. insufficient permissions),
	// signaling callers to fall back to directory tree comparison.
	ErrDiffUnavailable = errors.New("native zfs diff unavailable")
	// ErrSnapExists indicates a snapshot with the given name already exists.
	ErrSnapExists = errors.New("snapshot already exists")
	// ErrSnapNotFound indicates the requested snapshot does not exist.
	ErrSnapNotFound = errors.New("snapshot not found")
)

// Snapshot represents a single ZFS snapshot's metadata.
type Snapshot struct {
	Name      string    // Snapshot name without dataset@ prefix
	Dataset   string    // Full dataset name, e.g. "tank/home"
	CreatedAt time.Time // Creation timestamp
	UsedBytes uint64    // Space uniquely consumed by this snapshot (optional)
}

// DiffKind classifies a filesystem change between two points in time.
type DiffKind string

const (
	DiffAdded    DiffKind = "A"
	DiffRemoved  DiffKind = "D"
	DiffModified DiffKind = "M"
	DiffRenamed  DiffKind = "R"
)

// DiffEntry describes a single changed path relative to the dataset mountpoint.
type DiffEntry struct {
	Kind    DiffKind
	RelPath string // Leading-slash path relative to mountpoint, e.g. "/src/main.go"
	OldPath string // Populated only when Kind == DiffRenamed
}

// Backend abstracts all ZFS metadata and management operations so core/TUI logic
// can run identically against real OpenZFS or a local MockBackend sandbox.
type Backend interface {
	// ResolveDataset resolves any path (live or inside .zfs/snapshot) to its dataset and mountpoint.
	ResolveDataset(absPath string) (dataset, mountpoint string, err error)

	// ListSnapshots returns snapshots for dataset sorted newest-first.
	ListSnapshots(dataset string) ([]Snapshot, error)

	// CreateSnapshot creates a new snapshot on dataset.
	CreateSnapshot(dataset, snapName string) error

	// DestroySnapshot removes an existing snapshot from dataset.
	DestroySnapshot(dataset, snapName string) error

	// DiffSnapshots returns changed paths between fromSnap and toSnap.
	// If toSnap is empty, it compares fromSnap against the live filesystem.
	// Returns ErrDiffUnavailable if native zfs diff cannot run.
	DiffSnapshots(dataset, fromSnap, toSnap string) ([]DiffEntry, error)
}
