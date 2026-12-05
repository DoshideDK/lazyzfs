package core

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/DoshideDK/lazyzfs/internal/backend"
)

// CleanRelPath normalizes a dataset-relative path:
// forward slashes, leading '/' unless empty (dataset root is ""), and no trailing '/'.
func CleanRelPath(p string) string {
	if p == "" {
		return ""
	}
	normalized := strings.ReplaceAll(p, "\\", "/")
	cleaned := path.Clean("/" + normalized)
	if cleaned == "/" || cleaned == "." {
		return ""
	}
	return cleaned
}

// SnapshotTargetPath constructs <mountpoint>/.zfs/snapshot/<snapName><relPath>.
func SnapshotTargetPath(mountpoint, snapName, relPath string) string {
	base := filepath.Join(filepath.Clean(mountpoint), ".zfs", "snapshot", snapName)
	clean := CleanRelPath(relPath)
	if clean == "" {
		return base
	}
	return filepath.Join(base, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
}

// ResolveContext resolves a live path or a .../.zfs/snapshot/<snap>/... path
// into a normalized TargetContext.
func ResolveContext(b backend.Backend, targetPath string) (TargetContext, error) {
	if targetPath == "" {
		targetPath = "."
	}
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		return TargetContext{}, fmt.Errorf("resolve absolute path %q: %w", targetPath, err)
	}

	dataset, mountpoint, err := b.ResolveDataset(absPath)
	if err != nil {
		return TargetContext{}, fmt.Errorf("resolve dataset for %q: %w", absPath, err)
	}
	mountpoint = filepath.Clean(mountpoint)

	rel, err := filepath.Rel(mountpoint, absPath)
	if err != nil {
		return TargetContext{}, fmt.Errorf("compute relative path from %q to %q: %w", mountpoint, absPath, err)
	}
	relSlash := filepath.ToSlash(rel)

	var initialSnap string
	var relPath string
	const snapPrefix = ".zfs/snapshot/"

	switch {
	case relSlash == "." || relSlash == "":
		relPath = ""
	case strings.HasPrefix(relSlash, snapPrefix):
		rest := strings.TrimPrefix(relSlash, snapPrefix)
		if slashIdx := strings.IndexByte(rest, '/'); slashIdx >= 0 {
			initialSnap = rest[:slashIdx]
			relPath = CleanRelPath(rest[slashIdx+1:])
		} else {
			initialSnap = rest
			relPath = ""
		}
	case relSlash == ".zfs" || relSlash == ".zfs/snapshot":
		relPath = ""
	default:
		relPath = CleanRelPath(relSlash)
	}

	livePath := mountpoint
	if relPath != "" {
		livePath = filepath.Join(mountpoint, filepath.FromSlash(strings.TrimPrefix(relPath, "/")))
	}

	isDir := false
	if info, err := os.Stat(livePath); err == nil {
		isDir = info.IsDir()
	} else if initialSnap != "" {
		snapPath := SnapshotTargetPath(mountpoint, initialSnap, relPath)
		if info, err := os.Stat(snapPath); err == nil {
			isDir = info.IsDir()
		}
	} else if relPath == "" {
		isDir = true
	}

	return TargetContext{
		Dataset:     dataset,
		Mountpoint:  mountpoint,
		RelPath:     relPath,
		LivePath:    livePath,
		InitialSnap: initialSnap,
		IsDir:       isDir,
	}, nil
}

// ListFilteredSnapshots returns snapshots for tc.Dataset where tc.RelPath exists,
// ordered newest-first with sequential Index and HEAD~N labels.
func ListFilteredSnapshots(ctx context.Context, b backend.Backend, tc TargetContext) ([]SnapRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	snaps, err := b.ListSnapshots(tc.Dataset)
	if err != nil {
		return nil, fmt.Errorf("list snapshots for %s: %w", tc.Dataset, err)
	}
	if len(snaps) == 0 {
		return nil, nil
	}

	// Dataset root always exists in every snapshot.
	if tc.RelPath == "" {
		refs := make([]SnapRef, len(snaps))
		for i, s := range snaps {
			refs[i] = SnapRef{
				Snapshot: s,
				Index:    i,
				Label:    headLabel(i),
				SnapPath: SnapshotTargetPath(tc.Mountpoint, s.Name, ""),
			}
		}
		return refs, nil
	}

	exists := make([]bool, len(snaps))
	paths := make([]string, len(snaps))
	for i, s := range snaps {
		paths[i] = SnapshotTargetPath(tc.Mountpoint, s.Name, tc.RelPath)
	}

	workers := boundedWorkerCount(len(snaps))
	jobs := make(chan int, len(snaps))
	for i := range snaps {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				if _, err := os.Lstat(paths[idx]); err == nil {
					exists[idx] = true
				}
			}
		}()
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	refs := make([]SnapRef, 0, len(snaps))
	for i, s := range snaps {
		if !exists[i] {
			continue
		}
		idx := len(refs)
		refs = append(refs, SnapRef{
			Snapshot: s,
			Index:    idx,
			Label:    headLabel(idx),
			SnapPath: paths[i],
		})
	}
	return refs, nil
}

// ResolveHeadRef resolves "HEAD", "HEAD~N", or an exact snapshot name against snaps.
func ResolveHeadRef(snaps []SnapRef, ref string) (SnapRef, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return SnapRef{}, fmt.Errorf("%w: empty snapshot reference", backend.ErrSnapNotFound)
	}

	if ref == "HEAD" {
		if len(snaps) == 0 {
			return SnapRef{}, fmt.Errorf("%w: HEAD (no snapshots)", backend.ErrSnapNotFound)
		}
		return snaps[0], nil
	}

	if strings.HasPrefix(ref, "HEAD~") {
		numStr := strings.TrimPrefix(ref, "HEAD~")
		n, err := strconv.Atoi(numStr)
		if err == nil && n >= 0 {
			if n < len(snaps) {
				return snaps[n], nil
			}
			return SnapRef{}, fmt.Errorf("%w: %s (only %d snapshots)", backend.ErrSnapNotFound, ref, len(snaps))
		}
	}

	for _, s := range snaps {
		if s.Snapshot.Name == ref {
			return s, nil
		}
	}
	return SnapRef{}, fmt.Errorf("%w: %s", backend.ErrSnapNotFound, ref)
}

func headLabel(index int) string {
	if index == 0 {
		return "HEAD"
	}
	return fmt.Sprintf("HEAD~%d", index)
}

func boundedWorkerCount(n int) int {
	workers := runtime.GOMAXPROCS(0) * 2
	if workers < 4 {
		workers = 4
	}
	if workers > 16 {
		workers = 16
	}
	if n < workers {
		workers = n
	}
	if workers < 1 {
		workers = 1
	}
	return workers
}
