package backend

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Compile-time check that RealBackend implements Backend.
var _ Backend = (*RealBackend)(nil)

// RealBackend implements Backend using native OpenZFS and Linux CLI tools
// (findmnt, df, zfs) as found on TrueNAS SCALE and Linux OpenZFS hosts.
type RealBackend struct {
	// runCmd executes an external command and returns stdout/stderr.
	// Primarily used for unit test injection; when both runCmdCtx and runCmd are nil,
	// execCommandContext is used.
	runCmd func(name string, args ...string) (stdout []byte, stderr []byte, err error)
	// runCmdCtx is the context-aware equivalent of runCmd for test injection.
	runCmdCtx func(ctx context.Context, name string, args ...string) (stdout []byte, stderr []byte, err error)
	// ZFSSudo controls non-interactive sudo escalation for zfs diff/snapshot/destroy:
	// "auto" (default), "always", or "never".
	ZFSSudo string

	mu          sync.RWMutex
	mountpoints map[string]string
	autoUseSudo atomic.Bool
}

// NewRealBackend returns a new RealBackend using the system's zfs/findmnt/df binaries.
func NewRealBackend() *RealBackend {
	return NewRealBackendWithPrivilege("auto")
}

// NewRealBackendWithPrivilege returns a RealBackend configured with the given zfs_sudo policy.
func NewRealBackendWithPrivilege(zfsSudo string) *RealBackend {
	if zfsSudo == "" {
		zfsSudo = "auto"
	}
	return &RealBackend{
		ZFSSudo:     zfsSudo,
		mountpoints: make(map[string]string),
	}
}

func (r *RealBackend) runZfsPrivileged(args ...string) (string, string, error) {
	return r.runZfsPrivilegedCtx(context.Background(), args...)
}

func (r *RealBackend) runZfsPrivilegedCtx(ctx context.Context, args ...string) (string, string, error) {
	if os.Geteuid() == 0 {
		return r.execCtx(ctx, "zfs", args...)
	}

	policy := r.ZFSSudo
	if policy == "" {
		policy = "never"
	}

	sudoArgs := append([]string{"-n", "zfs"}, args...)
	if policy == "always" || (policy == "auto" && r.autoUseSudo.Load()) {
		return r.execCtx(ctx, "sudo", sudoArgs...)
	}

	stdout, stderr, err := r.execCtx(ctx, "zfs", args...)
	if err == nil || policy != "auto" || ctx.Err() != nil {
		return stdout, stderr, err
	}

	if isZfsPermissionStderr(stderr) {
		if sOut, sErr, sErrCode := r.execCtx(ctx, "sudo", sudoArgs...); sErrCode == nil {
			r.autoUseSudo.Store(true)
			return sOut, sErr, nil
		}
	}
	return stdout, stderr, err
}

func isZfsPermissionStderr(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "operation not permitted") ||
		strings.Contains(lower, "not permitted") ||
		strings.Contains(lower, "unable to determine") ||
		strings.Contains(lower, "unable to obtain")
}

func execCommandContext(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

func (r *RealBackend) exec(name string, args ...string) (string, string, error) {
	return r.execCtx(context.Background(), name, args...)
}

func (r *RealBackend) execCtx(ctx context.Context, name string, args ...string) (string, string, error) {
	if r.runCmdCtx != nil {
		out, stderr, err := r.runCmdCtx(ctx, name, args...)
		return string(out), string(stderr), err
	}
	if r.runCmd != nil {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		out, stderr, err := r.runCmd(name, args...)
		return string(out), string(stderr), err
	}
	out, stderr, err := execCommandContext(ctx, name, args...)
	return string(out), string(stderr), err
}

func (r *RealBackend) cacheMountpoint(dataset, mp string) {
	if dataset == "" || mp == "" {
		return
	}
	r.mu.Lock()
	if r.mountpoints == nil {
		r.mountpoints = make(map[string]string)
	}
	r.mountpoints[dataset] = mp
	r.mu.Unlock()
}

func (r *RealBackend) cachedMountpoint(dataset string) (string, bool) {
	r.mu.RLock()
	mp, ok := r.mountpoints[dataset]
	r.mu.RUnlock()
	return mp, ok
}

// ResolveDataset resolves any path (live or inside .zfs/snapshot) to its ZFS dataset and mountpoint.
func (r *RealBackend) ResolveDataset(absPath string) (string, string, error) {
	cleaned, err := filepath.Abs(absPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve abs path %q: %w", absPath, err)
	}

	checkPath := stripZfsControlPath(cleaned)
	checkPath = nearestExistingPath(checkPath)

	// Primary strategy: findmnt -n -o SOURCE,TARGET,FSTYPE -T <checkPath>
	if stdout, _, err := r.exec("findmnt", "-n", "-o", "SOURCE,TARGET,FSTYPE", "-T", checkPath); err == nil {
		source, target, fstype, ok := parseFindmntOutput(stdout)
		if ok {
			if fstype != "zfs" {
				return "", "", fmt.Errorf("%w: %s (fstype=%s)", ErrNotZFS, cleaned, fstype)
			}
			mp := filepath.Clean(target)
			r.cacheMountpoint(source, mp)
			return source, mp, nil
		}
	}

	// Fallback strategy: df --output=source <checkPath> + zfs get -H -o value mountpoint <dataset>
	dfOut, dfErr, err := r.exec("df", "--output=source", checkPath)
	if err != nil {
		return "", "", fmt.Errorf("%w: df failed for %s: %v (%s)", ErrNotZFS, cleaned, err, strings.TrimSpace(dfErr))
	}
	lines := strings.Split(strings.TrimSpace(dfOut), "\n")
	if len(lines) < 2 {
		return "", "", fmt.Errorf("%w: unexpected df output for %s", ErrNotZFS, cleaned)
	}
	dataset := strings.TrimSpace(lines[len(lines)-1])
	if dataset == "" {
		return "", "", fmt.Errorf("%w: empty dataset from df for %s", ErrNotZFS, cleaned)
	}

	mp, err := r.datasetMountpointCtx(context.Background(), dataset)
	if err != nil {
		return "", "", fmt.Errorf("%w: %s (%v)", ErrNotZFS, cleaned, err)
	}
	return dataset, mp, nil
}

func (r *RealBackend) datasetMountpointCtx(ctx context.Context, dataset string) (string, error) {
	if mp, ok := r.cachedMountpoint(dataset); ok {
		return mp, nil
	}
	out, stderr, err := r.execCtx(ctx, "zfs", "get", "-H", "-o", "value", "mountpoint", dataset)
	if err != nil {
		return "", fmt.Errorf("zfs get mountpoint %s: %w (%s)", dataset, err, strings.TrimSpace(stderr))
	}
	mp := strings.TrimSpace(out)
	if mp == "" || mp == "none" || mp == "legacy" || mp == "-" {
		return "", fmt.Errorf("dataset %s has non-mounted mountpoint %q", dataset, mp)
	}
	cleanMP := filepath.Clean(mp)
	r.cacheMountpoint(dataset, cleanMP)
	return cleanMP, nil
}

// ListSnapshots returns snapshots for dataset sorted newest-first.
func (r *RealBackend) ListSnapshots(dataset string) ([]Snapshot, error) {
	stdout, stderr, err := r.exec(
		"zfs", "list", "-t", "snapshot", "-p", "-H",
		"-o", "name,creation,used", "-S", "creation", dataset,
	)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if strings.Contains(strings.ToLower(msg), "no datasets available") {
			return nil, nil
		}
		return nil, fmt.Errorf("zfs list snapshots for %s: %w (%s)", dataset, err, msg)
	}
	return parseZfsListOutput(dataset, stdout)
}

// CreateSnapshot creates a new snapshot on dataset.
func (r *RealBackend) CreateSnapshot(dataset, snapName string) error {
	target := dataset + "@" + snapName
	_, stderr, err := r.runZfsPrivileged("snapshot", target)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if strings.Contains(strings.ToLower(msg), "already exists") {
			return fmt.Errorf("%w: %s: %s", ErrSnapExists, target, msg)
		}
		return fmt.Errorf("zfs snapshot %s: %w (%s)", target, err, msg)
	}
	return nil
}

// DestroySnapshot removes an existing snapshot from dataset.
func (r *RealBackend) DestroySnapshot(dataset, snapName string) error {
	target := dataset + "@" + snapName
	_, stderr, err := r.runZfsPrivileged("destroy", target)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "could not find") || strings.Contains(lower, "does not exist") {
			return fmt.Errorf("%w: %s: %s", ErrSnapNotFound, target, msg)
		}
		return fmt.Errorf("zfs destroy %s: %w (%s)", target, err, msg)
	}
	return nil
}

// DiffSnapshots returns changed paths between fromSnap and toSnap (or live if toSnap == "").
func (r *RealBackend) DiffSnapshots(dataset, fromSnap, toSnap string) ([]DiffEntry, error) {
	return r.DiffSnapshotsContext(context.Background(), dataset, fromSnap, toSnap)
}

// DiffSnapshotsContext is the context-aware version of DiffSnapshots that terminates
// the underlying `zfs diff` process promptly when ctx is canceled.
func (r *RealBackend) DiffSnapshotsContext(ctx context.Context, dataset, fromSnap, toSnap string) ([]DiffEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if toSnap != "" && fromSnap == toSnap {
		return []DiffEntry{}, nil
	}

	mp, err := r.datasetMountpointCtx(ctx, dataset)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: resolve mountpoint for %s: %v", ErrDiffUnavailable, dataset, err)
	}

	entries, err := r.runZfsDiffCtx(ctx, dataset, mp, fromSnap, toSnap)
	if err == nil {
		return entries, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// OpenZFS requires the first snapshot to be earlier than the second.
	// If the user pinned a newer snapshot as base and selected an older snapshot,
	// flip the order and invert Added <-> Removed semantics.
	if toSnap != "" && strings.Contains(strings.ToLower(err.Error()), "earlier snapshot") {
		revEntries, revErr := r.runZfsDiffCtx(ctx, dataset, mp, toSnap, fromSnap)
		if revErr == nil {
			return invertDiffEntries(revEntries), nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	return nil, err
}

func (r *RealBackend) runZfsDiffCtx(ctx context.Context, dataset, mp, fromSnap, toSnap string) ([]DiffEntry, error) {
	args := []string{"diff", "-H", dataset + "@" + fromSnap}
	if toSnap != "" {
		args = append(args, dataset+"@"+toSnap)
	}

	stdout, stderr, err := r.runZfsPrivilegedCtx(ctx, args...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr)
		lower := strings.ToLower(msg)
		// Preserve "earlier snapshot" errors so the caller can retry in reverse order.
		if strings.Contains(lower, "earlier snapshot") {
			return nil, fmt.Errorf("zfs diff %s: %w (%s)", strings.Join(args[2:], " "), err, msg)
		}
		if isZfsPermissionStderr(msg) {
			return nil, fmt.Errorf("%w: %v (%s)", ErrDiffUnavailable, err, msg)
		}
		return nil, fmt.Errorf("zfs diff %s: %w (%s)", strings.Join(args[2:], " "), err, msg)
	}
	return parseZfsDiffOutput(stdout, mp)
}

// HasChangesContext reports whether any filesystem change exists under normRel
// between fromSnap and toSnap. When running against real OpenZFS, it streams
// `zfs diff -H` output line-by-line and terminates the subprocess immediately
// upon encountering the first matching change.
func (r *RealBackend) HasChangesContext(ctx context.Context, dataset, fromSnap, toSnap, normRel string, isDir bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if toSnap != "" && fromSnap == toSnap {
		return false, nil
	}

	// If command runners are injected (unit tests), reuse DiffSnapshotsContext.
	if r.runCmd != nil || r.runCmdCtx != nil {
		entries, err := r.DiffSnapshotsContext(ctx, dataset, fromSnap, toSnap)
		if err != nil {
			return false, err
		}
		for _, e := range entries {
			if matchesDiffTarget(e, normRel, isDir) {
				return true, nil
			}
		}
		return false, nil
	}

	mp, err := r.datasetMountpointCtx(ctx, dataset)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("%w: resolve mountpoint for %s: %v", ErrDiffUnavailable, dataset, err)
	}

	changed, err := r.streamZfsDiffHasChanges(ctx, dataset, mp, fromSnap, toSnap, normRel, isDir)
	if err == nil {
		return changed, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if toSnap != "" && strings.Contains(strings.ToLower(err.Error()), "earlier snapshot") {
		revChanged, revErr := r.streamZfsDiffHasChanges(ctx, dataset, mp, toSnap, fromSnap, normRel, isDir)
		if revErr == nil {
			return revChanged, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	return false, err
}

func (r *RealBackend) streamZfsDiffHasChanges(ctx context.Context, dataset, mp, fromSnap, toSnap, normRel string, isDir bool) (bool, error) {
	args := []string{"diff", "-H", dataset + "@" + fromSnap}
	if toSnap != "" {
		args = append(args, dataset+"@"+toSnap)
	}

	useSudo := false
	policy := r.ZFSSudo
	if policy == "" {
		policy = "never"
	}
	if os.Geteuid() != 0 && (policy == "always" || (policy == "auto" && r.autoUseSudo.Load())) {
		useSudo = true
	}

	found, stderr, err := runStreamZfsDiffCheck(ctx, useSudo, args, mp, normRel, isDir)
	if err == nil {
		return found, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	if !useSudo && os.Geteuid() != 0 && policy == "auto" && isZfsPermissionStderr(stderr) {
		sFound, _, sErr := runStreamZfsDiffCheck(ctx, true, args, mp, normRel, isDir)
		if sErr == nil {
			r.autoUseSudo.Store(true)
			return sFound, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}

	msg := strings.TrimSpace(stderr)
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "earlier snapshot") {
		return false, fmt.Errorf("zfs diff %s: %w (%s)", strings.Join(args[2:], " "), err, msg)
	}
	if isZfsPermissionStderr(msg) {
		return false, fmt.Errorf("%w: %v (%s)", ErrDiffUnavailable, err, msg)
	}
	return false, fmt.Errorf("zfs diff %s: %w (%s)", strings.Join(args[2:], " "), err, msg)
}

func runStreamZfsDiffCheck(ctx context.Context, useSudo bool, zfsArgs []string, mp, normRel string, isDir bool) (bool, string, error) {
	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var cmd *exec.Cmd
	if useSudo {
		sudoArgs := append([]string{"-n", "zfs"}, zfsArgs...)
		cmd = exec.CommandContext(scanCtx, "sudo", sudoArgs...)
	} else {
		cmd = exec.CommandContext(scanCtx, "zfs", zfsArgs...)
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return false, "", err
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf

	if err := cmd.Start(); err != nil {
		return false, errBuf.String(), err
	}

	cleanMP := filepath.Clean(mp)
	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	found := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		entry, ok, parseErr := parseZfsDiffLine(line, cleanMP)
		if parseErr != nil || !ok {
			continue
		}
		if matchesDiffTarget(entry, normRel, isDir) {
			found = true
			cancel()
			_, _ = io.Copy(io.Discard, stdoutPipe)
			break
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()

	if found {
		return true, "", nil
	}
	if ctx.Err() != nil {
		return false, errBuf.String(), ctx.Err()
	}
	if waitErr != nil {
		return false, errBuf.String(), waitErr
	}
	if scanErr != nil {
		return false, errBuf.String(), scanErr
	}
	return false, "", nil
}

func matchesDiffTarget(e DiffEntry, normRel string, isDir bool) bool {
	if normRel == "" {
		if isDir && e.Kind == DiffModified && (e.RelPath == "" || e.RelPath == "/") {
			return false
		}
		return true
	}
	if isDir && e.Kind == DiffModified && e.RelPath == normRel {
		return false
	}
	prefix := normRel + "/"
	return e.RelPath == normRel || strings.HasPrefix(e.RelPath, prefix) ||
		(e.OldPath != "" && (e.OldPath == normRel || strings.HasPrefix(e.OldPath, prefix)))
}

func invertDiffEntries(entries []DiffEntry) []DiffEntry {
	out := make([]DiffEntry, len(entries))
	for i, e := range entries {
		switch e.Kind {
		case DiffAdded:
			e.Kind = DiffRemoved
		case DiffRemoved:
			e.Kind = DiffAdded
		case DiffRenamed:
			e.RelPath, e.OldPath = e.OldPath, e.RelPath
		}
		out[i] = e
	}
	return out
}

func stripZfsControlPath(p string) string {
	clean := filepath.Clean(p)
	if idx := strings.Index(clean, "/.zfs/"); idx >= 0 {
		clean = clean[:idx]
	} else if strings.HasSuffix(clean, "/.zfs") {
		clean = strings.TrimSuffix(clean, "/.zfs")
	}
	if clean == "" {
		return "/"
	}
	return clean
}

func nearestExistingPath(p string) string {
	cur := filepath.Clean(p)
	for {
		if _, err := os.Lstat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		cur = parent
	}
}

func parseFindmntOutput(output string) (source, target, fstype string, ok bool) {
	line := strings.TrimSpace(output)
	if line == "" {
		return "", "", "", false
	}
	// If multiple lines exist, use the first line.
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return "", "", "", false
	}
	if len(fields) == 3 {
		return fields[0], fields[1], fields[2], true
	}
	// Handle mountpoint containing spaces: first token is SOURCE, last token is FSTYPE.
	source = fields[0]
	fstype = fields[len(fields)-1]
	rest := strings.TrimSpace(line[len(source):])
	if lastIdx := strings.LastIndex(rest, fstype); lastIdx > 0 {
		target = strings.TrimSpace(rest[:lastIdx])
		return source, target, fstype, true
	}
	return "", "", "", false
}

// parseZfsListOutput parses tab-separated output of:
// zfs list -t snapshot -p -H -o name,creation,used -S creation <dataset>
func parseZfsListOutput(dataset, output string) ([]Snapshot, error) {
	var snaps []Snapshot
	prefix := dataset + "@"

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 3 {
			return nil, fmt.Errorf("malformed zfs list line %q: expected 3 tab-separated columns", line)
		}

		fullName := cols[0]
		var snapName, snapDataset string
		if dataset != "" {
			if !strings.HasPrefix(fullName, prefix) {
				// Skip snapshots belonging to child datasets.
				continue
			}
			snapDataset = dataset
			snapName = strings.TrimPrefix(fullName, prefix)
		} else {
			at := strings.IndexByte(fullName, '@')
			if at < 0 {
				return nil, fmt.Errorf("malformed snapshot name %q: missing '@'", fullName)
			}
			snapDataset = fullName[:at]
			snapName = fullName[at+1:]
		}

		sec, err := strconv.ParseInt(cols[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse creation timestamp %q for %s: %w", cols[1], fullName, err)
		}

		var used uint64
		if cols[2] != "-" && cols[2] != "" {
			u, err := strconv.ParseUint(cols[2], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parse used bytes %q for %s: %w", cols[2], fullName, err)
			}
			used = u
		}

		snaps = append(snaps, Snapshot{
			Name:      snapName,
			Dataset:   snapDataset,
			CreatedAt: time.Unix(sec, 0).UTC(),
			UsedBytes: used,
		})
	}
	return snaps, nil
}

// parseZfsDiffOutput parses tab-separated output of `zfs diff -H`.
func parseZfsDiffOutput(output, mountpoint string) ([]DiffEntry, error) {
	var entries []DiffEntry
	mp := filepath.Clean(mountpoint)

	rest := output
	for len(rest) > 0 {
		var rawLine string
		if idx := strings.IndexByte(rest, '\n'); idx >= 0 {
			rawLine = rest[:idx]
			rest = rest[idx+1:]
		} else {
			rawLine = rest
			rest = ""
		}
		if strings.TrimSpace(rawLine) == "" {
			continue
		}
		entry, ok, err := parseZfsDiffLine(rawLine, mp)
		if err != nil {
			return nil, err
		}
		if ok {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func parseZfsDiffLine(rawLine, cleanMountpoint string) (DiffEntry, bool, error) {
	rawLine = strings.TrimSuffix(rawLine, "\r")
	if strings.TrimSpace(rawLine) == "" {
		return DiffEntry{}, false, nil
	}
	cols := strings.Split(rawLine, "\t")
	if len(cols) < 2 {
		return DiffEntry{}, false, fmt.Errorf("malformed zfs diff line %q: expected at least 2 columns", rawLine)
	}

	tag := strings.TrimSpace(cols[0])
	switch tag {
	case "+":
		return DiffEntry{
			Kind:    DiffAdded,
			RelPath: stripMountpoint(unescapeZfsPath(cols[1]), cleanMountpoint),
		}, true, nil
	case "-":
		return DiffEntry{
			Kind:    DiffRemoved,
			RelPath: stripMountpoint(unescapeZfsPath(cols[1]), cleanMountpoint),
		}, true, nil
	case "M":
		return DiffEntry{
			Kind:    DiffModified,
			RelPath: stripMountpoint(unescapeZfsPath(cols[1]), cleanMountpoint),
		}, true, nil
	case "R":
		if len(cols) < 3 {
			return DiffEntry{}, false, fmt.Errorf("malformed zfs diff rename line %q: expected 3 columns", rawLine)
		}
		return DiffEntry{
			Kind:    DiffRenamed,
			OldPath: stripMountpoint(unescapeZfsPath(cols[1]), cleanMountpoint),
			RelPath: stripMountpoint(unescapeZfsPath(cols[2]), cleanMountpoint),
		}, true, nil
	default:
		return DiffEntry{}, false, fmt.Errorf("unknown zfs diff change tag %q in line %q", tag, rawLine)
	}
}

// unescapeZfsPath decodes OpenZFS octal escape sequences (e.g. \040, \011,
// multi-byte UTF-8 like \344\270\255) and escaped backslashes.
func unescapeZfsPath(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	buf := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			if i+3 < len(s) && isOctalDigit(s[i+1]) && isOctalDigit(s[i+2]) && isOctalDigit(s[i+3]) {
				b := (s[i+1]-'0')*64 + (s[i+2]-'0')*8 + (s[i+3] - '0')
				buf = append(buf, b)
				i += 3
				continue
			}
			if i+1 < len(s) && s[i+1] == '\\' {
				buf = append(buf, '\\')
				i++
				continue
			}
		}
		buf = append(buf, s[i])
	}
	return string(buf)
}

func isOctalDigit(b byte) bool {
	return b >= '0' && b <= '7'
}

func stripMountpoint(fullPath, cleanMountpoint string) string {
	if fullPath == "" {
		return ""
	}
	if cleanMountpoint == "" || cleanMountpoint == "." {
		if !strings.HasPrefix(fullPath, "/") {
			return "/" + fullPath
		}
		return fullPath
	}
	if cleanMountpoint == "/" {
		if fullPath == "/" {
			return ""
		}
		if !strings.HasPrefix(fullPath, "/") {
			return "/" + fullPath
		}
		return fullPath
	}
	if fullPath == cleanMountpoint {
		return ""
	}
	if strings.HasPrefix(fullPath, cleanMountpoint+"/") {
		return fullPath[len(cleanMountpoint):]
	}
	if !strings.HasPrefix(fullPath, "/") {
		return "/" + fullPath
	}
	return fullPath
}
