package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/pmezard/go-difflib/difflib"
)

const (
	maxPreviewBytes    = 2 * 1024 * 1024 // 2 MiB preview cap
	binarySniffLength  = 8192            // 8 KiB binary detection window
	maxDifflibLines    = 25000           // Guard against O(N^2) blowup in pure-Go difflib fallback
)

const (
	ansiReset = "\x1b[0m"
	ansiBold  = "\x1b[1m"
	ansiRed   = "\x1b[31m"
	ansiGreen = "\x1b[32m"
	ansiCyan  = "\x1b[36m"
)

// Optional context-aware and streaming extensions implemented by RealBackend.
type contextDiffBackend interface {
	DiffSnapshotsContext(ctx context.Context, dataset, fromSnap, toSnap string) ([]backend.DiffEntry, error)
}

type hasChangesBackend interface {
	HasChangesContext(ctx context.Context, dataset, fromSnap, toSnap, normRel string, isDir bool) (bool, error)
}

var (
	toolPathsOnce sync.Once
	diffBinPath   string
	deltaBinPath  string
	difftBinPath  string
)

func initToolPaths() {
	toolPathsOnce.Do(func() {
		diffBinPath, _ = exec.LookPath("diff")
		deltaBinPath, _ = exec.LookPath("delta")
		difftBinPath, _ = exec.LookPath("difft")
	})
}

// DiffDirectory computes filesystem changes between fromSnap and toSnap (or live when toSnap == "")
// scoped to tc.RelPath. It tries native backend.DiffSnapshots first and transparently falls back
// to a parallel directory tree comparison when ErrDiffUnavailable is returned.
func DiffDirectory(ctx context.Context, b backend.Backend, tc TargetContext, fromSnap, toSnap string) ([]backend.DiffEntry, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if fromSnap != "" && fromSnap == toSnap {
		return []backend.DiffEntry{}, false, nil
	}

	normRel := normalizeRelPath(tc.RelPath)

	// Fast path: native zfs diff (context-aware when supported by backend).
	if b != nil {
		var rawEntries []backend.DiffEntry
		var err error
		if cb, ok := b.(contextDiffBackend); ok {
			rawEntries, err = cb.DiffSnapshotsContext(ctx, tc.Dataset, fromSnap, toSnap)
		} else {
			rawEntries, err = b.DiffSnapshots(tc.Dataset, fromSnap, toSnap)
		}
		if err == nil {
			filtered := filterDiffEntries(rawEntries, normRel, tc.IsDir)
			return filtered, false, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, false, err
		}
		if !errors.Is(err, backend.ErrDiffUnavailable) {
			return nil, false, fmt.Errorf("diff snapshots %s..%s: %w", fromSnap, toSnap, err)
		}
	}

	fromBase, toBase, skipZFS, err := resolveWalkDiffBases(tc, normRel, fromSnap, toSnap)
	if err != nil {
		return nil, true, err
	}

	entries, err := diffTreesParallel(ctx, fromBase, toBase, normRel, skipZFS)
	if err != nil {
		return nil, true, err
	}
	return entries, true, nil
}

// dirHasChanges reports whether any change exists under tc.RelPath between fromSnap and toSnap.
// It uses streaming early-exit `zfs diff` when supported, or an early-exit parallel walk fallback.
func dirHasChanges(ctx context.Context, b backend.Backend, tc TargetContext, fromSnap, toSnap string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if fromSnap != "" && fromSnap == toSnap {
		return false, nil
	}

	normRel := normalizeRelPath(tc.RelPath)

	if b != nil {
		if hb, ok := b.(hasChangesBackend); ok {
			changed, err := hb.HasChangesContext(ctx, tc.Dataset, fromSnap, toSnap, normRel, tc.IsDir)
			if err == nil {
				return changed, nil
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return false, err
			}
			if !errors.Is(err, backend.ErrDiffUnavailable) {
				return false, fmt.Errorf("check changes %s..%s: %w", fromSnap, toSnap, err)
			}
		} else {
			var rawEntries []backend.DiffEntry
			var err error
			if cb, ok := b.(contextDiffBackend); ok {
				rawEntries, err = cb.DiffSnapshotsContext(ctx, tc.Dataset, fromSnap, toSnap)
			} else {
				rawEntries, err = b.DiffSnapshots(tc.Dataset, fromSnap, toSnap)
			}
			if err == nil {
				return len(filterDiffEntries(rawEntries, normRel, tc.IsDir)) > 0, nil
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return false, err
			}
			if !errors.Is(err, backend.ErrDiffUnavailable) {
				return false, fmt.Errorf("diff snapshots %s..%s: %w", fromSnap, toSnap, err)
			}
		}
	}

	fromBase, toBase, skipZFS, err := resolveWalkDiffBases(tc, normRel, fromSnap, toSnap)
	if err != nil {
		return false, err
	}
	return walkDiffHasChanges(ctx, fromBase, toBase, normRel, skipZFS)
}

func resolveWalkDiffBases(tc TargetContext, normRel, fromSnap, toSnap string) (fromBase, toBase string, skipZFS bool, err error) {
	fromSnapRoot := filepath.Join(tc.Mountpoint, ".zfs", "snapshot", fromSnap)
	if _, err := os.Stat(fromSnapRoot); err != nil {
		if os.IsNotExist(err) {
			return "", "", false, fmt.Errorf("%w: %s", backend.ErrSnapNotFound, fromSnap)
		}
		return "", "", false, fmt.Errorf("stat snapshot %s: %w", fromSnap, err)
	}

	relTrim := strings.TrimPrefix(normRel, "/")
	fromBase = fromSnapRoot
	if relTrim != "" {
		fromBase = filepath.Join(fromSnapRoot, filepath.FromSlash(relTrim))
	}

	if toSnap == "" {
		if tc.LivePath != "" {
			toBase = tc.LivePath
		} else if relTrim != "" {
			toBase = filepath.Join(tc.Mountpoint, filepath.FromSlash(relTrim))
		} else {
			toBase = tc.Mountpoint
		}
		skipZFS = true
	} else {
		toSnapRoot := filepath.Join(tc.Mountpoint, ".zfs", "snapshot", toSnap)
		if _, err := os.Stat(toSnapRoot); err != nil {
			if os.IsNotExist(err) {
				return "", "", false, fmt.Errorf("%w: %s", backend.ErrSnapNotFound, toSnap)
			}
			return "", "", false, fmt.Errorf("stat snapshot %s: %w", toSnap, err)
		}
		toBase = toSnapRoot
		if relTrim != "" {
			toBase = filepath.Join(toSnapRoot, filepath.FromSlash(relTrim))
		}
	}
	return fromBase, toBase, skipZFS, nil
}

type dirDiffTask struct {
	fromDir string
	toDir   string
	relBase string
}

// diffTreesParallel compares two directory trees (or single files) in lock-step using a bounded
// worker pool. Unlike full-tree map walks, it compares sorted ReadDir entries directly and never
// reads unchanged file contents from disk across snapshot mounts.
func diffTreesParallel(ctx context.Context, fromBase, toBase, normRel string, skipZFS bool) ([]backend.DiffEntry, error) {
	fromInfo, fromMissing, err := lstatOptional(fromBase)
	if err != nil {
		return nil, fmt.Errorf("lstat %s: %w", fromBase, err)
	}
	toInfo, toMissing, err := lstatOptional(toBase)
	if err != nil {
		return nil, fmt.Errorf("lstat %s: %w", toBase, err)
	}

	if fromMissing && toMissing {
		return nil, nil
	}

	relKey := normRel
	if relKey == "" {
		if !toMissing && !toInfo.IsDir() {
			relKey = "/" + filepath.Base(toBase)
		} else if !fromMissing && !fromInfo.IsDir() {
			relKey = "/" + filepath.Base(fromBase)
		}
	}

	if fromMissing {
		if !toInfo.IsDir() {
			return []backend.DiffEntry{{Kind: backend.DiffAdded, RelPath: relKey}}, nil
		}
		return collectSingleTreeEntries(ctx, toBase, normRel, skipZFS, backend.DiffAdded)
	}
	if toMissing {
		if !fromInfo.IsDir() {
			return []backend.DiffEntry{{Kind: backend.DiffRemoved, RelPath: relKey}}, nil
		}
		return collectSingleTreeEntries(ctx, fromBase, normRel, false, backend.DiffRemoved)
	}

	if !fromInfo.IsDir() || !toInfo.IsDir() {
		changed, err := entriesDifferInfo(fromBase, toBase, fromInfo, toInfo)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, nil
		}
		return []backend.DiffEntry{{Kind: backend.DiffModified, RelPath: relKey}}, nil
	}

	return runParallelDirDiff(ctx, fromBase, toBase, normRel, skipZFS, false)
}

func walkDiffHasChanges(ctx context.Context, fromBase, toBase, normRel string, skipZFS bool) (bool, error) {
	fromInfo, fromMissing, err := lstatOptional(fromBase)
	if err != nil {
		return false, fmt.Errorf("lstat %s: %w", fromBase, err)
	}
	toInfo, toMissing, err := lstatOptional(toBase)
	if err != nil {
		return false, fmt.Errorf("lstat %s: %w", toBase, err)
	}

	if fromMissing && toMissing {
		return false, nil
	}
	if fromMissing != toMissing {
		return true, nil
	}
	if !fromInfo.IsDir() || !toInfo.IsDir() {
		return entriesDifferInfo(fromBase, toBase, fromInfo, toInfo)
	}

	entries, err := runParallelDirDiff(ctx, fromBase, toBase, normRel, skipZFS, true)
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

func runParallelDirDiff(ctx context.Context, fromRoot, toRoot, normRel string, skipZFS, earlyExit bool) ([]backend.DiffEntry, error) {
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	workers := boundedWorkerCount(8)
	sem := make(chan struct{}, workers)

	var (
		mu       sync.Mutex
		entries  []backend.DiffEntry
		firstErr error
		foundAny atomic.Bool
		wg       sync.WaitGroup
	)

	recordEntry := func(e backend.DiffEntry) {
		mu.Lock()
		entries = append(entries, e)
		mu.Unlock()
		if earlyExit {
			foundAny.Store(true)
			cancel()
		}
	}

	recordErr := func(err error) {
		if err == nil || errors.Is(err, context.Canceled) {
			return
		}
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}

	var visit func(task dirDiffTask)
	visit = func(task dirDiffTask) {
		if workCtx.Err() != nil {
			return
		}

		fromList, err := os.ReadDir(task.fromDir)
		if err != nil {
			if !os.IsNotExist(err) {
				recordErr(fmt.Errorf("readdir %s: %w", task.fromDir, err))
			}
			return
		}
		toList, err := os.ReadDir(task.toDir)
		if err != nil {
			if !os.IsNotExist(err) {
				recordErr(fmt.Errorf("readdir %s: %w", task.toDir, err))
			}
			return
		}

		// os.ReadDir returns entries sorted by filename, enabling O(M+N) merge comparison.
		i, j := 0, 0
		var subTasks []dirDiffTask
		for i < len(fromList) || j < len(toList) {
			if workCtx.Err() != nil {
				return
			}

			var cmp int
			switch {
			case i >= len(fromList):
				cmp = 1 // only in toList
			case j >= len(toList):
				cmp = -1 // only in fromList
			default:
				cmp = strings.Compare(fromList[i].Name(), toList[j].Name())
			}

			switch {
			case cmp < 0:
				fe := fromList[i]
				i++
				name := fe.Name()
				if skipZFS && task.relBase == "" && name == ".zfs" {
					continue
				}
				childRel := joinMountRel(task.relBase, name)
				childPath := filepath.Join(task.fromDir, name)
				if fe.IsDir() {
					if earlyExit {
						recordEntry(backend.DiffEntry{Kind: backend.DiffRemoved, RelPath: childRel})
						return
					}
					subEntries, serr := collectSingleTreeEntries(workCtx, childPath, childRel, false, backend.DiffRemoved)
					if serr != nil {
						recordErr(serr)
						return
					}
					mu.Lock()
					entries = append(entries, backend.DiffEntry{Kind: backend.DiffRemoved, RelPath: childRel})
					entries = append(entries, subEntries...)
					mu.Unlock()
				} else {
					recordEntry(backend.DiffEntry{Kind: backend.DiffRemoved, RelPath: childRel})
				}

			case cmp > 0:
				te := toList[j]
				j++
				name := te.Name()
				if skipZFS && task.relBase == "" && name == ".zfs" {
					continue
				}
				childRel := joinMountRel(task.relBase, name)
				childPath := filepath.Join(task.toDir, name)
				if te.IsDir() {
					if earlyExit {
						recordEntry(backend.DiffEntry{Kind: backend.DiffAdded, RelPath: childRel})
						return
					}
					subEntries, serr := collectSingleTreeEntries(workCtx, childPath, childRel, skipZFS, backend.DiffAdded)
					if serr != nil {
						recordErr(serr)
						return
					}
					mu.Lock()
					entries = append(entries, backend.DiffEntry{Kind: backend.DiffAdded, RelPath: childRel})
					entries = append(entries, subEntries...)
					mu.Unlock()
				} else {
					recordEntry(backend.DiffEntry{Kind: backend.DiffAdded, RelPath: childRel})
				}

			default:
				fe := fromList[i]
				te := toList[j]
				i++
				j++
				name := fe.Name()
				if skipZFS && task.relBase == "" && name == ".zfs" {
					continue
				}
				childRel := joinMountRel(task.relBase, name)
				fromChild := filepath.Join(task.fromDir, name)
				toChild := filepath.Join(task.toDir, name)

				fromType := fe.Type()
				toType := te.Type()
				fromIsDir := fromType.IsDir()
				toIsDir := toType.IsDir()

				if fromIsDir && toIsDir {
					subTasks = append(subTasks, dirDiffTask{
						fromDir: fromChild,
						toDir:   toChild,
						relBase: childRel,
					})
					continue
				}
				if fromIsDir != toIsDir {
					recordEntry(backend.DiffEntry{Kind: backend.DiffModified, RelPath: childRel})
					continue
				}

				fInfo, ferr := fe.Info()
				if ferr != nil {
					if !os.IsNotExist(ferr) {
						recordErr(fmt.Errorf("stat %s: %w", fromChild, ferr))
					}
					continue
				}
				tInfo, terr := te.Info()
				if terr != nil {
					if !os.IsNotExist(terr) {
						recordErr(fmt.Errorf("stat %s: %w", toChild, terr))
					}
					continue
				}

				changed, cerr := entriesDifferInfo(fromChild, toChild, fInfo, tInfo)
				if cerr != nil {
					recordErr(cerr)
					continue
				}
				if changed {
					recordEntry(backend.DiffEntry{Kind: backend.DiffModified, RelPath: childRel})
				}
			}
		}

		for _, sub := range subTasks {
			if workCtx.Err() != nil {
				return
			}
			select {
			case sem <- struct{}{}:
				wg.Add(1)
				go func(st dirDiffTask) {
					defer func() {
						<-sem
						wg.Done()
					}()
					visit(st)
				}(sub)
			default:
				// All workers busy; execute inline to prevent deadlock.
				visit(sub)
			}
		}
	}

	visit(dirDiffTask{fromDir: fromRoot, toDir: toRoot, relBase: normRel})
	wg.Wait()

	if earlyExit && foundAny.Load() {
		return entries, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if firstErr != nil {
		return nil, firstErr
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, nil
}

func collectSingleTreeEntries(ctx context.Context, basePath, relBase string, skipZFS bool, kind backend.DiffKind) ([]backend.DiffEntry, error) {
	var out []backend.DiffEntry
	err := filepath.WalkDir(basePath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(basePath, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skipZFS && relBase == "" && (rel == ".zfs" || strings.HasPrefix(rel, ".zfs"+string(os.PathSeparator))) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		mountRel := joinMountRel(relBase, filepath.ToSlash(rel))
		out = append(out, backend.DiffEntry{Kind: kind, RelPath: mountRel})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].RelPath < out[j].RelPath
	})
	return out, nil
}

func joinMountRel(base, child string) string {
	child = strings.TrimPrefix(child, "/")
	if base == "" {
		return "/" + child
	}
	return base + "/" + child
}

func lstatOptional(path string) (os.FileInfo, bool, error) {
	if path == "" {
		return nil, true, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return info, false, nil
}

// entriesDifferInfo compares two FileInfos for the same relative path across snapshots/live.
// On Linux OpenZFS, each `.zfs/snapshot/<snap>` is a distinct mount with a different st_dev,
// so os.SameFile returns false even for untouched files. Matching Mode + Size + ModTime
// (the same heuristic used by rsync) avoids reading gigabytes of untouched file data from disk.
func entriesDifferInfo(fromPath, toPath string, fromInfo, toInfo os.FileInfo) (bool, error) {
	if fromInfo.IsDir() != toInfo.IsDir() {
		return true, nil
	}
	if fromInfo.IsDir() && toInfo.IsDir() {
		return false, nil
	}
	if os.SameFile(fromInfo, toInfo) {
		return false, nil
	}
	if fromInfo.Mode() != toInfo.Mode() || fromInfo.Size() != toInfo.Size() || !fromInfo.ModTime().Equal(toInfo.ModTime()) {
		return true, nil
	}
	if fromInfo.Mode()&os.ModeSymlink != 0 {
		t1, err1 := os.Readlink(fromPath)
		t2, err2 := os.Readlink(toPath)
		if err1 != nil || err2 != nil {
			return true, nil
		}
		return t1 != t2, nil
	}
	return false, nil
}

func filesBytesEqualCapped(a, b string, maxBytes int64) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()

	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()

	ra := io.LimitReader(fa, maxBytes)
	rb := io.LimitReader(fb, maxBytes)

	bufA := make([]byte, 32*1024)
	bufB := make([]byte, 32*1024)
	for {
		nA, errA := io.ReadFull(ra, bufA)
		nB, errB := io.ReadFull(rb, bufB)
		if nA != nB || !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		if errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF) {
			if errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF) {
				return true, nil
			}
			return false, errB
		}
		if errA != nil {
			return false, errA
		}
		if errB != nil {
			return false, errB
		}
	}
}

func normalizeRelPath(rel string) string {
	if rel == "" || rel == "/" || rel == "." {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean("/" + strings.TrimPrefix(rel, "/")))
	if cleaned == "/" {
		return ""
	}
	return strings.TrimRight(cleaned, "/")
}

func filterDiffEntries(entries []backend.DiffEntry, normRel string, isDir bool) []backend.DiffEntry {
	var out []backend.DiffEntry
	if normRel == "" {
		out = make([]backend.DiffEntry, 0, len(entries))
		for _, e := range entries {
			// Skip noise entry for the dataset root directory itself (mtime bump from child edits).
			if isDir && e.Kind == backend.DiffModified && (e.RelPath == "" || e.RelPath == "/") {
				continue
			}
			out = append(out, e)
		}
		return coalesceDiffEntries(out)
	}
	prefix := normRel + "/"
	for _, e := range entries {
		// Skip noise entry for the target cwd directory itself (mtime bump from child edits).
		if isDir && e.Kind == backend.DiffModified && e.RelPath == normRel {
			continue
		}
		if e.RelPath == normRel || strings.HasPrefix(e.RelPath, prefix) ||
			(e.OldPath != "" && (e.OldPath == normRel || strings.HasPrefix(e.OldPath, prefix))) {
			out = append(out, e)
		}
	}
	return coalesceDiffEntries(out)
}

// coalesceDiffEntries merges duplicate entries for the same path (e.g. atomic editor saves
// where `zfs diff` emits both `-` and `+` -> single `M`) and drops noisy parent directory
// `M` entries when deeper child changes under that directory are present.
func coalesceDiffEntries(entries []backend.DiffEntry) []backend.DiffEntry {
	if len(entries) == 0 {
		return entries
	}

	byPath := make(map[string]backend.DiffEntry, len(entries))
	for _, e := range entries {
		if prev, exists := byPath[e.RelPath]; exists {
			// Same path appearing as both Added and Removed (atomic save / recreate) => Modified.
			if prev.Kind != e.Kind {
				prev.Kind = backend.DiffModified
				prev.OldPath = ""
				byPath[e.RelPath] = prev
			}
			continue
		}
		byPath[e.RelPath] = e
	}

	// Collect parent prefixes of all paths so we can drop redundant `M <dir>` mtime noise
	// whenever a child under `<dir>/` is already listed.
	hasChild := make(map[string]bool, len(byPath))
	for p := range byPath {
		cur := p
		for {
			idx := strings.LastIndexByte(cur, '/')
			if idx <= 0 {
				break
			}
			cur = cur[:idx]
			hasChild[cur] = true
		}
	}

	out := make([]backend.DiffEntry, 0, len(byPath))
	for p, e := range byPath {
		if e.Kind == backend.DiffModified && hasChild[p] {
			continue
		}
		out = append(out, e)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].RelPath < out[j].RelPath
	})
	return out
}

// RenderFileDiff produces a preview (unified diff or raw content) for snapPath vs livePath.
func RenderFileDiff(ctx context.Context, snapPath, livePath string, mode DiffMode, renderer string) (FileDiffResult, error) {
	if err := ctx.Err(); err != nil {
		return FileDiffResult{}, err
	}
	if mode == "" {
		mode = DiffModeUnified
	}

	res := FileDiffResult{
		SnapPath: snapPath,
		LivePath: livePath,
		Mode:     mode,
	}

	snapInfo, snapMissing, err := statOptional(snapPath)
	if err != nil {
		return FileDiffResult{}, fmt.Errorf("stat snapshot path %s: %w", snapPath, err)
	}

	if mode == DiffModeRaw {
		res.Renderer = "raw"
		if snapMissing {
			res.Content = "(file does not exist in this snapshot)"
			return res, nil
		}
		if snapInfo.IsDir() {
			res.Content = fmt.Sprintf("(directory: %s)", snapPath)
			return res, nil
		}
		// Sniff first 8 KiB before reading up to 2 MiB to skip large binaries immediately.
		sniff, _, err := readFileCapped(snapPath, binarySniffLength)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("read snapshot file %s: %w", snapPath, err)
		}
		if isBinaryData(sniff) {
			res.IsBinary = true
			res.Content = fmt.Sprintf("(binary file, %d bytes)", snapInfo.Size())
			return res, nil
		}
		data := sniff
		truncated := false
		if snapInfo.Size() > int64(len(sniff)) {
			data, truncated, err = readFileCapped(snapPath, maxPreviewBytes)
			if err != nil {
				return FileDiffResult{}, fmt.Errorf("read snapshot file %s: %w", snapPath, err)
			}
		}
		content := string(data)
		if truncated {
			content += "\n... (truncated at 2 MiB)"
		}
		res.Content = content
		return res, nil
	}

	// DiffModeUnified
	liveInfo, liveMissing, err := statOptional(livePath)
	if err != nil {
		return FileDiffResult{}, fmt.Errorf("stat live path %s: %w", livePath, err)
	}

	if snapMissing && liveMissing {
		res.Renderer = "builtin"
		res.Identical = true
		res.Content = "(file does not exist in snapshot or live)"
		return res, nil
	}

	// Directory handling.
	snapIsDir := !snapMissing && snapInfo.IsDir()
	liveIsDir := !liveMissing && liveInfo.IsDir()
	if snapIsDir || liveIsDir {
		res.Renderer = "builtin"
		switch {
		case snapIsDir && liveIsDir:
			res.Content = fmt.Sprintf("(directory exists in both snapshot and live: %s)", livePath)
		case snapIsDir && liveMissing:
			res.Content = fmt.Sprintf("(directory deleted in live: %s)", snapPath)
		case snapMissing && liveIsDir:
			res.Content = fmt.Sprintf("(directory added in live: %s)", livePath)
		default:
			res.Content = "(path type changed between file and directory)"
		}
		return res, nil
	}

	// Fast 8 KiB binary sniff before loading full preview bytes.
	var snapSniff, liveSniff []byte
	if !snapMissing {
		snapSniff, _, err = readFileCapped(snapPath, binarySniffLength)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("read snapshot file %s: %w", snapPath, err)
		}
	}
	if !liveMissing {
		liveSniff, _, err = readFileCapped(livePath, binarySniffLength)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("read live file %s: %w", livePath, err)
		}
	}

	if isBinaryData(snapSniff) || isBinaryData(liveSniff) {
		res.IsBinary = true
		res.Renderer = "builtin"
		switch {
		case snapMissing:
			res.Content = fmt.Sprintf("(binary file added in live, %d bytes)", liveInfo.Size())
		case liveMissing:
			res.Content = fmt.Sprintf("(binary file deleted in live, was %d bytes)", snapInfo.Size())
		case snapInfo.Size() == liveInfo.Size() && bytes.Equal(snapSniff, liveSniff):
			same := true
			if liveInfo.Size() > binarySniffLength {
				same, err = filesBytesEqualCapped(snapPath, livePath, maxPreviewBytes)
				if err != nil {
					return FileDiffResult{}, fmt.Errorf("compare binary files: %w", err)
				}
			}
			if same {
				res.Identical = true
				res.Content = fmt.Sprintf("(binary files are identical, %d bytes)", liveInfo.Size())
			} else {
				res.Content = fmt.Sprintf("(binary files differ: snapshot %d bytes vs live %d bytes)", snapInfo.Size(), liveInfo.Size())
			}
		default:
			res.Content = fmt.Sprintf("(binary files differ: snapshot %d bytes vs live %d bytes)", snapInfo.Size(), liveInfo.Size())
		}
		return res, nil
	}

	chosen := resolveDiffRenderer(renderer)

	// If difft is explicitly selected, run it directly without paying for unified diff generation.
	if chosen == "difft" {
		fromArg := snapPath
		if snapMissing {
			fromArg = os.DevNull
		}
		toArg := livePath
		if liveMissing {
			toArg = os.DevNull
		}
		if out, runErr := runDifft(ctx, fromArg, toArg); runErr == nil && out != "" {
			res.Renderer = "difft"
			res.Content = out
			return res, nil
		} else if ctx.Err() != nil {
			return FileDiffResult{}, ctx.Err()
		}
	}

	fromLabel := snapPath
	if snapMissing {
		fromLabel = "/dev/null"
	}
	toLabel := livePath
	if liveMissing {
		toLabel = "/dev/null"
	}

	// Fast path: system `diff -u` (Myers O(ND) algorithm, cancellable via context) for files within cap.
	snapWithinCap := snapMissing || snapInfo.Size() <= maxPreviewBytes
	liveWithinCap := liveMissing || liveInfo.Size() <= maxPreviewBytes
	var unifiedText string
	var gotUnified bool

	if snapWithinCap && liveWithinCap && hasSystemDiff() {
		fromArg := snapPath
		if snapMissing {
			fromArg = os.DevNull
		}
		toArg := livePath
		if liveMissing {
			toArg = os.DevNull
		}
		out, identical, diffErr := runSystemUnifiedDiff(ctx, fromArg, toArg, fromLabel, toLabel)
		if diffErr == nil {
			if identical {
				res.Identical = true
				res.Renderer = "builtin"
				res.Content = "(no differences)"
				return res, nil
			}
			unifiedText = out
			gotUnified = true
		} else if ctx.Err() != nil {
			return FileDiffResult{}, ctx.Err()
		}
	}

	if !gotUnified {
		var snapData, liveData []byte
		if !snapMissing {
			if snapInfo.Size() <= int64(len(snapSniff)) {
				snapData = snapSniff
			} else {
				snapData, _, err = readFileCapped(snapPath, maxPreviewBytes)
				if err != nil {
					return FileDiffResult{}, fmt.Errorf("read snapshot file %s: %w", snapPath, err)
				}
			}
		}
		if !liveMissing {
			if liveInfo.Size() <= int64(len(liveSniff)) {
				liveData = liveSniff
			} else {
				liveData, _, err = readFileCapped(livePath, maxPreviewBytes)
				if err != nil {
					return FileDiffResult{}, fmt.Errorf("read live file %s: %w", livePath, err)
				}
			}
		}

		if !snapMissing && !liveMissing && bytes.Equal(snapData, liveData) {
			res.Identical = true
			res.Renderer = "builtin"
			res.Content = "(no differences)"
			return res, nil
		}

		linesA := difflib.SplitLines(string(snapData))
		linesB := difflib.SplitLines(string(liveData))
		truncatedLines := false
		if len(linesA) > maxDifflibLines {
			linesA = linesA[:maxDifflibLines]
			truncatedLines = true
		}
		if len(linesB) > maxDifflibLines {
			linesB = linesB[:maxDifflibLines]
			truncatedLines = true
		}

		ud := difflib.UnifiedDiff{
			A:        linesA,
			B:        linesB,
			FromFile: fromLabel,
			ToFile:   toLabel,
			Context:  3,
		}
		unifiedText, err = difflib.GetUnifiedDiffString(ud)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("generate unified diff: %w", err)
		}
		if truncatedLines {
			unifiedText += fmt.Sprintf("\n... (diff truncated at %d lines)\n", maxDifflibLines)
		}
	}

	res.LinesAdded, res.LinesDel = countDiffLines(unifiedText)

	if chosen == "delta" {
		out, runErr := runDelta(ctx, unifiedText)
		if runErr == nil && out != "" {
			res.Renderer = "delta"
			res.Content = out
			return res, nil
		}
		if ctx.Err() != nil {
			return FileDiffResult{}, ctx.Err()
		}
	}

	res.Renderer = "builtin"
	res.Content = colorizeUnifiedDiff(unifiedText)
	return res, nil
}

func hasSystemDiff() bool {
	initToolPaths()
	return diffBinPath != ""
}

func runSystemUnifiedDiff(ctx context.Context, fromArg, toArg, fromLabel, toLabel string) (output string, identical bool, err error) {
	initToolPaths()
	if diffBinPath == "" {
		return "", false, errors.New("diff binary not found")
	}
	cmd := exec.CommandContext(ctx, diffBinPath, "-u", "--label", fromLabel, "--label", toLabel, fromArg, toArg)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	err = cmd.Run()
	if err == nil {
		return "", true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return outBuf.String(), false, nil
	}
	return "", false, err
}

func statOptional(path string) (os.FileInfo, bool, error) {
	if path == "" {
		return nil, true, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return info, false, nil
}

func readFileCapped(path string, maxBytes int64) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > maxBytes {
		return data[:maxBytes], true, nil
	}
	return data, false, nil
}

func isBinaryData(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > binarySniffLength {
		sample = sample[:binarySniffLength]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	ct := http.DetectContentType(sample)
	return !strings.HasPrefix(ct, "text/")
}

func countDiffLines(unified string) (added, deleted int) {
	for _, line := range strings.Split(unified, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			added++
		} else if strings.HasPrefix(line, "-") {
			deleted++
		}
	}
	return added, deleted
}

func colorizeUnifiedDiff(unified string) string {
	lines := strings.Split(unified, "\n")
	var b strings.Builder
	b.Grow(len(unified) + len(lines)*10)
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		switch {
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			b.WriteString(ansiBold)
			b.WriteString(line)
			b.WriteString(ansiReset)
		case strings.HasPrefix(line, "@@"):
			b.WriteString(ansiCyan)
			b.WriteString(line)
			b.WriteString(ansiReset)
		case strings.HasPrefix(line, "+"):
			b.WriteString(ansiGreen)
			b.WriteString(line)
			b.WriteString(ansiReset)
		case strings.HasPrefix(line, "-"):
			b.WriteString(ansiRed)
			b.WriteString(line)
			b.WriteString(ansiReset)
		default:
			b.WriteString(line)
		}
	}
	return b.String()
}

func resolveDiffRenderer(requested string) string {
	initToolPaths()
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "", "auto":
		if deltaBinPath != "" {
			return "delta"
		}
		return "builtin"
	case "delta":
		if deltaBinPath != "" {
			return "delta"
		}
		return "builtin"
	case "difft":
		if difftBinPath != "" {
			return "difft"
		}
		return "builtin"
	default:
		return "builtin"
	}
}

func runDelta(ctx context.Context, unifiedText string) (string, error) {
	initToolPaths()
	bin := deltaBinPath
	if bin == "" {
		bin = "delta"
	}
	cmd := exec.CommandContext(ctx, bin, "--color-only", "--paging=never")
	cmd.Stdin = strings.NewReader(unifiedText)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func runDifft(ctx context.Context, fromPath, toPath string) (string, error) {
	initToolPaths()
	bin := difftBinPath
	if bin == "" {
		bin = "difft"
	}
	cmd := exec.CommandContext(ctx, bin, "--color=always", fromPath, toPath)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
