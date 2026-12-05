package core

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/DoshideDK/lazyzfs/internal/backend"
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

	// For directories, lstat mtime alone misses recursive edits in nested subdirectories.
	// Use concurrent DiffDirectory (native zfs diff fast-path + walk fallback) on adjacent
	// existing snapshot pairs so unchanged snapshots for this recursive cwd are folded accurately.
	var pairChanged []bool
	isTargetDir := false
	for _, s := range samples {
		if s.exists && s.info.IsDir() {
			isTargetDir = true
			break
		}
	}
	if isTargetDir && len(snaps) > 1 {
		pairChanged = computeAdjacentDirChanges(ctx, b, tc, targetRel, snaps, samples)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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
		} else {
			unchanged := false
			if prevInfo.IsDir() && sample.info.IsDir() && len(pairChanged) == len(snaps) {
				unchanged = !pairChanged[i]
			} else {
				unchanged = isFileUnchanged(prevInfo, sample.info)
			}
			if unchanged {
				ver.Status = StatusUnchanged
				ver.SizeDelta = 0
			} else {
				ver.Status = StatusModified
				ver.SizeDelta = ver.Size - lastExistingSize
				prevInfo = sample.info
				lastExistingSize = ver.Size
			}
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


// computeAdjacentDirChanges concurrently diffs each adjacent pair of existing directory snapshots
// scoped recursively to targetRel. result[i] is true if snaps[i] differs from the immediately
// older snapshot snaps[i+1] anywhere under targetRel.
func computeAdjacentDirChanges(
	ctx context.Context,
	b backend.Backend,
	tc TargetContext,
	targetRel string,
	snaps []backend.Snapshot,
	samples []statSample,
) []bool {
	changed := make([]bool, len(snaps))
	dirTC := TargetContext{
		Dataset:    tc.Dataset,
		Mountpoint: tc.Mountpoint,
		RelPath:    targetRel,
		IsDir:      true,
	}

	type diffJob struct {
		newerIdx int
		olderIdx int
	}
	var pending []diffJob
	for i := len(snaps) - 2; i >= 0; i-- {
		if samples[i].exists && samples[i+1].exists && samples[i].info.IsDir() && samples[i+1].info.IsDir() {
			pending = append(pending, diffJob{newerIdx: i, olderIdx: i + 1})
		}
	}
	if len(pending) == 0 {
		return changed
	}

	workers := boundedWorkerCount(len(pending))
	if workers > 8 {
		workers = 8
	}
	jobs := make(chan diffJob, len(pending))
	for _, j := range pending {
		jobs <- j
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				entries, _, err := DiffDirectory(ctx, b, dirTC, snaps[j.olderIdx].Name, snaps[j.newerIdx].Name)
				if err != nil {
					// On unexpected error, keep the snapshot visible rather than silently hiding it.
					changed[j.newerIdx] = true
					continue
				}
				changed[j.newerIdx] = len(entries) > 0
			}
		}()
	}
	wg.Wait()
	return changed
}
