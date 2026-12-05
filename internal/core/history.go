package core

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/dk/zfs-tui/internal/backend"
)

type statSample struct {
	info     os.FileInfo
	exists   bool
	snapPath string
}

// FileHistory scans all snapshots for tc.Dataset concurrently and returns the
// version history of relPath (defaulting to tc.RelPath when empty), ordered newest-first.
// When includeUnchanged is false, consecutive unchanged snapshots are folded into
// the older changing version via FileVersion.Collapsed.
func FileHistory(ctx context.Context, b backend.Backend, tc TargetContext, relPath string, includeUnchanged bool) ([]FileVersion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	targetRel := tc.RelPath
	if relPath != "" {
		targetRel = CleanRelPath(relPath)
	}

	snaps, err := b.ListSnapshots(tc.Dataset)
	if err != nil {
		return nil, fmt.Errorf("list snapshots for %s: %w", tc.Dataset, err)
	}
	if len(snaps) == 0 {
		return nil, nil
	}

	samples := make([]statSample, len(snaps))
	for i, s := range snaps {
		samples[i].snapPath = SnapshotTargetPath(tc.Mountpoint, s.Name, targetRel)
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
				info, err := os.Lstat(samples[idx].snapPath)
				if err == nil {
					samples[idx].info = info
					samples[idx].exists = true
				}
			}
		}()
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Walk oldest -> newest (len(snaps)-1 down to 0) to classify each snapshot.
	chronological := make([]FileVersion, 0, len(snaps))
	var prevInfo os.FileInfo
	var prevExists bool
	var lastExistingSize int64

	for i := len(snaps) - 1; i >= 0; i-- {
		sample := samples[i]
		ref := SnapRef{
			Snapshot: snaps[i],
			Index:    i,
			Label:    headLabel(i),
			SnapPath: sample.snapPath,
		}

		ver := FileVersion{
			SnapRef: ref,
			Exists:  sample.exists,
		}

		if !sample.exists {
			if prevExists {
				ver.Status = StatusDeleted
				ver.SizeDelta = -lastExistingSize
				prevExists = false
				prevInfo = nil
			} else {
				ver.Status = StatusUnchanged
			}
			chronological = append(chronological, ver)
			continue
		}

		ver.IsDir = sample.info.IsDir()
		ver.Size = sample.info.Size()
		ver.ModTime = sample.info.ModTime()

		if !prevExists {
			ver.Status = StatusCreated
			ver.SizeDelta = ver.Size
			prevExists = true
			prevInfo = sample.info
			lastExistingSize = ver.Size
		} else if isFileUnchanged(prevInfo, sample.info) {
			ver.Status = StatusUnchanged
			ver.SizeDelta = 0
		} else {
			ver.Status = StatusModified
			ver.SizeDelta = ver.Size - lastExistingSize
			prevInfo = sample.info
			lastExistingSize = ver.Size
		}

		chronological = append(chronological, ver)
	}

	var result []FileVersion
	if includeUnchanged {
		result = chronological
	} else {
		// Fold consecutive StatusUnchanged snapshots into the older changing entry.
		kept := make([]FileVersion, 0, len(chronological))
		for _, v := range chronological {
			if v.Status == StatusUnchanged {
				if len(kept) > 0 {
					kept[len(kept)-1].Collapsed++
				}
				continue
			}
			kept = append(kept, v)
		}
		result = kept
	}

	// Reverse to newest -> oldest.
	for l, r := 0, len(result)-1; l < r; l, r = l+1, r-1 {
		result[l], result[r] = result[r], result[l]
	}
	return result, nil
}

// isFileUnchanged checks whether two snapshot FileInfos represent the same
// unmodified version via hardlink/inode equivalence or identical size + mtime.
func isFileUnchanged(prev, curr os.FileInfo) bool {
	if prev.IsDir() != curr.IsDir() {
		return false
	}
	if os.SameFile(prev, curr) {
		return true
	}
	if prev.IsDir() {
		return prev.ModTime().Equal(curr.ModTime())
	}
	return prev.Size() == curr.Size() && prev.ModTime().Equal(curr.ModTime())
}
