package backend

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const mockMetaRelPath = ".zfs/.mock-meta.json"

type mockMeta struct {
	Dataset   string     `json:"dataset"`
	Snapshots []Snapshot `json:"snapshots"`
}

// MockBackend simulates a ZFS dataset on a regular local directory using
// <RootDir>/.zfs/snapshot/<name> and hardlinks to emulate COW inode sharing.
type MockBackend struct {
	mu          sync.Mutex
	RootDir     string
	Dataset     string
	DisableDiff bool // When true, DiffSnapshots returns ErrDiffUnavailable to test fallback paths.
}

// NewMockBackend creates or opens a MockBackend rooted at rootDir.
func NewMockBackend(rootDir, dataset string) (*MockBackend, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	if dataset == "" {
		dataset = "mock/pool"
	}
	snapDir := filepath.Join(absRoot, ".zfs", "snapshot")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		return nil, fmt.Errorf("create mock snapshot dir: %w", err)
	}

	m := &MockBackend{
		RootDir: absRoot,
		Dataset: dataset,
	}

	metaPath := filepath.Join(absRoot, mockMetaRelPath)
	if _, err := os.Stat(metaPath); os.IsNotExist(err) {
		if err := m.saveMeta(&mockMeta{Dataset: dataset}); err != nil {
			return nil, err
		}
	} else {
		meta, err := m.loadMeta()
		if err == nil && meta.Dataset != "" {
			m.Dataset = meta.Dataset
		}
	}
	return m, nil
}

func (m *MockBackend) ResolveDataset(absPath string) (string, string, error) {
	cleaned, err := filepath.Abs(absPath)
	if err != nil {
		return "", "", err
	}
	root := filepath.Clean(m.RootDir)
	if cleaned == root || strings.HasPrefix(cleaned, root+string(os.PathSeparator)) {
		return m.Dataset, root, nil
	}
	return "", "", fmt.Errorf("%w: %s (mock root: %s)", ErrNotZFS, cleaned, root)
}

func (m *MockBackend) ListSnapshots(dataset string) ([]Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	meta, err := m.loadMeta()
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(meta.Snapshots))
	for _, s := range meta.Snapshots {
		snapPath := filepath.Join(m.RootDir, ".zfs", "snapshot", s.Name)
		if info, err := os.Stat(snapPath); err == nil && info.IsDir() {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

func (m *MockBackend) CreateSnapshot(dataset, snapName string) error {
	return m.CreateSnapshotAt(dataset, snapName, time.Now())
}

// CreateSnapshotAt creates a snapshot with an explicit timestamp (useful for deterministic tests and demos).
func (m *MockBackend) CreateSnapshotAt(dataset, snapName string, createdAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	meta, err := m.loadMeta()
	if err != nil {
		return err
	}
	for _, s := range meta.Snapshots {
		if s.Name == snapName {
			return fmt.Errorf("%w: %s@%s", ErrSnapExists, m.Dataset, snapName)
		}
	}

	dstRoot := filepath.Join(m.RootDir, ".zfs", "snapshot", snapName)
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		return err
	}

	if err := cloneLiveWithHardlinks(m.RootDir, dstRoot); err != nil {
		_ = os.RemoveAll(dstRoot)
		return fmt.Errorf("clone live to snapshot %q: %w", snapName, err)
	}

	meta.Snapshots = append(meta.Snapshots, Snapshot{
		Name:      snapName,
		Dataset:   m.Dataset,
		CreatedAt: createdAt.UTC(),
	})
	return m.saveMeta(meta)
}

func (m *MockBackend) DestroySnapshot(dataset, snapName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	meta, err := m.loadMeta()
	if err != nil {
		return err
	}
	idx := -1
	for i, s := range meta.Snapshots {
		if s.Name == snapName {
			idx = i
			break
		}
	}
	if idx == -1 {
		return fmt.Errorf("%w: %s@%s", ErrSnapNotFound, m.Dataset, snapName)
	}

	snapPath := filepath.Join(m.RootDir, ".zfs", "snapshot", snapName)
	if err := os.RemoveAll(snapPath); err != nil {
		return err
	}

	meta.Snapshots = append(meta.Snapshots[:idx], meta.Snapshots[idx+1:]...)
	return m.saveMeta(meta)
}

func (m *MockBackend) DiffSnapshots(dataset, fromSnap, toSnap string) ([]DiffEntry, error) {
	if m.DisableDiff {
		return nil, ErrDiffUnavailable
	}

	fromRoot := filepath.Join(m.RootDir, ".zfs", "snapshot", fromSnap)
	if _, err := os.Stat(fromRoot); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrSnapNotFound, fromSnap)
	}

	var toRoot string
	skipZFS := false
	if toSnap == "" {
		toRoot = m.RootDir
		skipZFS = true
	} else {
		toRoot = filepath.Join(m.RootDir, ".zfs", "snapshot", toSnap)
		if _, err := os.Stat(toRoot); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrSnapNotFound, toSnap)
		}
	}

	fromFiles, err := indexTree(fromRoot, false)
	if err != nil {
		return nil, err
	}
	toFiles, err := indexTree(toRoot, skipZFS)
	if err != nil {
		return nil, err
	}

	var entries []DiffEntry
	for rel, toInfo := range toFiles {
		fromInfo, exists := fromFiles[rel]
		if !exists {
			entries = append(entries, DiffEntry{Kind: DiffAdded, RelPath: rel})
			continue
		}
		if !toInfo.IsDir() && !fromInfo.IsDir() {
			if !os.SameFile(fromInfo, toInfo) && (fromInfo.Size() != toInfo.Size() || !fromInfo.ModTime().Equal(toInfo.ModTime())) {
				entries = append(entries, DiffEntry{Kind: DiffModified, RelPath: rel})
			} else if !os.SameFile(fromInfo, toInfo) {
				// Different inode with same size & mtime: check bytes to be accurate in tests.
				same, _ := filesEqual(filepath.Join(fromRoot, rel), filepath.Join(toRoot, rel))
				if !same {
					entries = append(entries, DiffEntry{Kind: DiffModified, RelPath: rel})
				}
			}
		} else if toInfo.IsDir() != fromInfo.IsDir() {
			entries = append(entries, DiffEntry{Kind: DiffModified, RelPath: rel})
		}
	}
	for rel := range fromFiles {
		if _, exists := toFiles[rel]; !exists {
			entries = append(entries, DiffEntry{Kind: DiffRemoved, RelPath: rel})
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, nil
}

// SeedDemo populates dir with a realistic multi-snapshot dataset for local testing and TUI exploration.
func SeedDemo(dir string) (*MockBackend, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	mb, err := NewMockBackend(dir, "tank/demo")
	if err != nil {
		return nil, err
	}

	baseTime := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	// Snapshot 1: initial project state
	mustWrite := func(rel, content string) error {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		// Remove first so writing breaks any existing hardlink from previous snapshots (true COW semantics!).
		_ = os.Remove(full)
		return os.WriteFile(full, []byte(content), 0o644)
	}

	if err := mustWrite("README.md", "# Demo Project\n\nInitial version.\n"); err != nil {
		return nil, err
	}
	if err := mustWrite("src/main.go", "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello v1\")\n}\n"); err != nil {
		return nil, err
	}
	if err := mustWrite("config/legacy.conf", "mode=legacy\nretries=3\n"); err != nil {
		return nil, err
	}
	if err := mb.CreateSnapshotAt("tank/demo", "20261205_100000_init", baseTime); err != nil {
		return nil, err
	}

	// Snapshot 2: modify main.go, keep README.md untouched (hardlinked -> same inode!)
	if err := mustWrite("src/main.go", "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello v2\")\n\tfmt.Println(\"added feature A\")\n}\n"); err != nil {
		return nil, err
	}
	if err := mb.CreateSnapshotAt("tank/demo", "20261205_140000_feat_a", baseTime.Add(4*time.Hour)); err != nil {
		return nil, err
	}

	// Snapshot 3: remove legacy.conf, update README.md
	_ = os.Remove(filepath.Join(dir, "config/legacy.conf"))
	if err := mustWrite("README.md", "# Demo Project\n\nInitial version.\nRemoved legacy config.\n"); err != nil {
		return nil, err
	}
	if err := mb.CreateSnapshotAt("tank/demo", "20261205_180000_cleanup", baseTime.Add(8*time.Hour)); err != nil {
		return nil, err
	}

	// Live state: modify main.go again + add notes.md
	if err := mustWrite("src/main.go", "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello v3 live\")\n\tfmt.Println(\"added feature A\")\n\tfmt.Println(\"uncommitted live change\")\n}\n"); err != nil {
		return nil, err
	}
	if err := mustWrite("notes.md", "TODO: test lazyzfs restore!\n"); err != nil {
		return nil, err
	}

	return mb, nil
}

func (m *MockBackend) loadMeta() (*mockMeta, error) {
	data, err := os.ReadFile(filepath.Join(m.RootDir, mockMetaRelPath))
	if err != nil {
		return nil, err
	}
	var meta mockMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

func (m *MockBackend) saveMeta(meta *mockMeta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(m.RootDir, mockMetaRelPath), data, 0o644)
}

func cloneLiveWithHardlinks(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if rel == ".zfs" || strings.HasPrefix(rel, ".zfs"+string(os.PathSeparator)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		dstPath := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dstPath, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, dstPath)
		}
		// Prefer hardlink to emulate ZFS COW shared inode/mtime/size.
		if err := os.Link(path, dstPath); err == nil {
			return nil
		}
		return copyFile(path, dstPath)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

func indexTree(root string, skipZFS bool) (map[string]os.FileInfo, error) {
	files := make(map[string]os.FileInfo)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skipZFS && (rel == ".zfs" || strings.HasPrefix(rel, ".zfs"+string(os.PathSeparator))) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		files["/"+filepath.ToSlash(rel)] = info
		return nil
	})
	return files, err
}

func filesEqual(a, b string) (bool, error) {
	ba, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	if len(ba) != len(bb) {
		return false, nil
	}
	for i := range ba {
		if ba[i] != bb[i] {
			return false, nil
		}
	}
	return true, nil
}
