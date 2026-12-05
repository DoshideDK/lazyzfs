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

	"github.com/DoshideDK/lazyzfs/internal/backend"
	"github.com/pmezard/go-difflib/difflib"
)

const (
	maxPreviewBytes   = 2 * 1024 * 1024 // 2 MiB preview cap
	binarySniffLength = 8192            // 8 KiB binary detection window
)

const (
	ansiReset = "\x1b[0m"
	ansiBold  = "\x1b[1m"
	ansiRed   = "\x1b[31m"
	ansiGreen = "\x1b[32m"
	ansiCyan  = "\x1b[36m"
)

// DiffDirectory computes filesystem changes between fromSnap and toSnap (or live when toSnap == "")
// scoped to tc.RelPath. It tries native backend.DiffSnapshots first and transparently falls back
// to a directory tree comparison when ErrDiffUnavailable is returned.
func DiffDirectory(ctx context.Context, b backend.Backend, tc TargetContext, fromSnap, toSnap string) ([]backend.DiffEntry, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if fromSnap != "" && fromSnap == toSnap {
		return []backend.DiffEntry{}, false, nil
	}

	normRel := normalizeRelPath(tc.RelPath)

	// Fast path: native zfs diff (or MockBackend.DiffSnapshots).
	if b != nil {
		rawEntries, err := b.DiffSnapshots(tc.Dataset, fromSnap, toSnap)
		if err == nil {
			filtered := filterDiffEntries(rawEntries, normRel, tc.IsDir)
			return filtered, false, nil
		}
		if !errors.Is(err, backend.ErrDiffUnavailable) {
			return nil, false, fmt.Errorf("diff snapshots %s..%s: %w", fromSnap, toSnap, err)
		}
	}

	// Fallback path: walk snapshot / live directory trees directly.
	fromSnapRoot := filepath.Join(tc.Mountpoint, ".zfs", "snapshot", fromSnap)
	if _, err := os.Stat(fromSnapRoot); err != nil {
		if os.IsNotExist(err) {
			return nil, true, fmt.Errorf("%w: %s", backend.ErrSnapNotFound, fromSnap)
		}
		return nil, true, fmt.Errorf("stat snapshot %s: %w", fromSnap, err)
	}

	relTrim := strings.TrimPrefix(normRel, "/")
	fromBase := fromSnapRoot
	if relTrim != "" {
		fromBase = filepath.Join(fromSnapRoot, filepath.FromSlash(relTrim))
	}

	var toBase string
	skipZFS := false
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
				return nil, true, fmt.Errorf("%w: %s", backend.ErrSnapNotFound, toSnap)
			}
			return nil, true, fmt.Errorf("stat snapshot %s: %w", toSnap, err)
		}
		toBase = toSnapRoot
		if relTrim != "" {
			toBase = filepath.Join(toSnapRoot, filepath.FromSlash(relTrim))
		}
	}

	fromFiles, err := walkTreeForDiff(ctx, fromBase, normRel, false)
	if err != nil {
		return nil, true, fmt.Errorf("walk snapshot %s: %w", fromSnap, err)
	}
	toFiles, err := walkTreeForDiff(ctx, toBase, normRel, skipZFS)
	if err != nil {
		return nil, true, fmt.Errorf("walk target %q: %w", toSnap, err)
	}

	var entries []backend.DiffEntry
	for rel, toEntry := range toFiles {
		if err := ctx.Err(); err != nil {
			return nil, true, err
		}
		fromEntry, exists := fromFiles[rel]
		if !exists {
			entries = append(entries, backend.DiffEntry{Kind: backend.DiffAdded, RelPath: rel})
			continue
		}
		changed, err := entriesDiffer(fromEntry, toEntry)
		if err != nil {
			return nil, true, err
		}
		if changed {
			entries = append(entries, backend.DiffEntry{Kind: backend.DiffModified, RelPath: rel})
		}
	}
	for rel := range fromFiles {
		if err := ctx.Err(); err != nil {
			return nil, true, err
		}
		if _, exists := toFiles[rel]; !exists {
			entries = append(entries, backend.DiffEntry{Kind: backend.DiffRemoved, RelPath: rel})
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, true, nil
}

type walkedFile struct {
	absPath string
	info    os.FileInfo
}

func walkTreeForDiff(ctx context.Context, basePath, normRel string, skipZFS bool) (map[string]walkedFile, error) {
	files := make(map[string]walkedFile)

	baseInfo, err := os.Lstat(basePath)
	if err != nil {
		if os.IsNotExist(err) {
			return files, nil
		}
		return nil, err
	}

	if !baseInfo.IsDir() {
		relKey := normRel
		if relKey == "" {
			relKey = "/" + filepath.Base(basePath)
		}
		files[relKey] = walkedFile{absPath: basePath, info: baseInfo}
		return files, nil
	}

	err = filepath.WalkDir(basePath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		rel, err := filepath.Rel(basePath, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skipZFS && normRel == "" && (rel == ".zfs" || strings.HasPrefix(rel, ".zfs"+string(os.PathSeparator))) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		info, err := os.Lstat(path)
		if err != nil {
			return err
		}

		slashRel := filepath.ToSlash(rel)
		var mountRel string
		if normRel == "" {
			mountRel = "/" + slashRel
		} else {
			mountRel = normRel + "/" + slashRel
		}
		files[mountRel] = walkedFile{absPath: path, info: info}
		return nil
	})
	return files, err
}

func entriesDiffer(from, to walkedFile) (bool, error) {
	fromInfo, toInfo := from.info, to.info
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
	// Symlinks with identical metadata: compare link targets.
	if fromInfo.Mode()&os.ModeSymlink != 0 {
		t1, err1 := os.Readlink(from.absPath)
		t2, err2 := os.Readlink(to.absPath)
		if err1 != nil || err2 != nil {
			return true, nil
		}
		return t1 != t2, nil
	}
	// Different inode with identical size, mtime, and mode: verify content bytes.
	same, err := filesBytesEqual(from.absPath, to.absPath)
	if err != nil {
		return false, fmt.Errorf("compare files %s and %s: %w", from.absPath, to.absPath, err)
	}
	return !same, nil
}

func filesBytesEqual(a, b string) (bool, error) {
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

	bufA := make([]byte, 32*1024)
	bufB := make([]byte, 32*1024)
	for {
		nA, errA := io.ReadFull(fa, bufA)
		nB, errB := io.ReadFull(fb, bufB)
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
		data, truncated, err := readFileCapped(snapPath, maxPreviewBytes)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("read snapshot file %s: %w", snapPath, err)
		}
		if isBinaryData(data) {
			res.IsBinary = true
			res.Content = fmt.Sprintf("(binary file, %d bytes)", snapInfo.Size())
			return res, nil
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

	var snapData, liveData []byte
	if !snapMissing {
		snapData, _, err = readFileCapped(snapPath, maxPreviewBytes)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("read snapshot file %s: %w", snapPath, err)
		}
	}
	if !liveMissing {
		liveData, _, err = readFileCapped(livePath, maxPreviewBytes)
		if err != nil {
			return FileDiffResult{}, fmt.Errorf("read live file %s: %w", livePath, err)
		}
	}

	if isBinaryData(snapData) || isBinaryData(liveData) {
		res.IsBinary = true
		res.Renderer = "builtin"
		switch {
		case snapMissing:
			res.Content = fmt.Sprintf("(binary file added in live, %d bytes)", liveInfo.Size())
		case liveMissing:
			res.Content = fmt.Sprintf("(binary file deleted in live, was %d bytes)", snapInfo.Size())
		case snapInfo.Size() == liveInfo.Size() && bytes.Equal(snapData, liveData):
			res.Identical = true
			res.Content = fmt.Sprintf("(binary files are identical, %d bytes)", liveInfo.Size())
		default:
			res.Content = fmt.Sprintf("(binary files differ: snapshot %d bytes vs live %d bytes)", snapInfo.Size(), liveInfo.Size())
		}
		return res, nil
	}

	if !snapMissing && !liveMissing && bytes.Equal(snapData, liveData) {
		res.Identical = true
		res.Renderer = "builtin"
		res.Content = "(no differences)"
		return res, nil
	}

	fromLabel := snapPath
	if snapMissing {
		fromLabel = "/dev/null"
	}
	toLabel := livePath
	if liveMissing {
		toLabel = "/dev/null"
	}

	ud := difflib.UnifiedDiff{
		A:        difflib.SplitLines(string(snapData)),
		B:        difflib.SplitLines(string(liveData)),
		FromFile: fromLabel,
		ToFile:   toLabel,
		Context:  3,
	}
	unifiedText, err := difflib.GetUnifiedDiffString(ud)
	if err != nil {
		return FileDiffResult{}, fmt.Errorf("generate unified diff: %w", err)
	}

	res.LinesAdded, res.LinesDel = countDiffLines(unifiedText)

	chosen := resolveDiffRenderer(renderer)
	switch chosen {
	case "delta":
		out, runErr := runDelta(ctx, unifiedText)
		if runErr == nil && out != "" {
			res.Renderer = "delta"
			res.Content = out
			return res, nil
		}
		if ctx.Err() != nil {
			return FileDiffResult{}, ctx.Err()
		}
	case "difft":
		fromArg := snapPath
		if snapMissing {
			fromArg = os.DevNull
		}
		toArg := livePath
		if liveMissing {
			toArg = os.DevNull
		}
		out, runErr := runDifft(ctx, fromArg, toArg)
		if runErr == nil && out != "" {
			res.Renderer = "difft"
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
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "", "auto":
		if _, err := exec.LookPath("delta"); err == nil {
			return "delta"
		}
		return "builtin"
	case "delta":
		if _, err := exec.LookPath("delta"); err == nil {
			return "delta"
		}
		return "builtin"
	case "difft":
		if _, err := exec.LookPath("difft"); err == nil {
			return "difft"
		}
		return "builtin"
	default:
		return "builtin"
	}
}

func runDelta(ctx context.Context, unifiedText string) (string, error) {
	cmd := exec.CommandContext(ctx, "delta", "--color-only", "--paging=never")
	cmd.Stdin = strings.NewReader(unifiedText)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func runDifft(ctx context.Context, fromPath, toPath string) (string, error) {
	cmd := exec.CommandContext(ctx, "difft", "--color=always", fromPath, toPath)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
