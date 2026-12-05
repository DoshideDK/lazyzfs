package backend

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Compile-time check that RealBackend implements Backend.
var _ Backend = (*RealBackend)(nil)

// RealBackend implements Backend using native OpenZFS and Linux CLI tools
// (findmnt, df, zfs) as found on TrueNAS SCALE and Linux OpenZFS hosts.
type RealBackend struct {
	// runCmd executes an external command and returns combined stdout/stderr on error,
	// or stdout on success. Defaults to execCommand.
	runCmd func(name string, args ...string) (stdout []byte, stderr []byte, err error)
	// ZFSSudo controls non-interactive sudo escalation for zfs diff/snapshot/destroy:
	// "auto" (default), "always", or "never".
	ZFSSudo string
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
		runCmd:  execCommand,
		ZFSSudo: zfsSudo,
	}
}

func (r *RealBackend) runZfsPrivileged(args ...string) (string, string, error) {
	if os.Geteuid() == 0 {
		return r.exec("zfs", args...)
	}

	policy := r.ZFSSudo
	if policy == "" {
		policy = "never"
	}

	sudoArgs := append([]string{"-n", "zfs"}, args...)
	if policy == "always" {
		return r.exec("sudo", sudoArgs...)
	}

	stdout, stderr, err := r.exec("zfs", args...)
	if err == nil || policy != "auto" {
		return stdout, stderr, err
	}

	lower := strings.ToLower(stderr)
	if strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "operation not permitted") ||
		strings.Contains(lower, "not permitted") ||
		strings.Contains(lower, "unable to determine") ||
		strings.Contains(lower, "unable to obtain") {
		if sOut, sErr, sErrCode := r.exec("sudo", sudoArgs...); sErrCode == nil {
			return sOut, sErr, nil
		}
	}
	return stdout, stderr, err
}

func execCommand(name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.Command(name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

func (r *RealBackend) exec(name string, args ...string) (string, string, error) {
	fn := r.runCmd
	if fn == nil {
		fn = execCommand
	}
	out, stderr, err := fn(name, args...)
	return string(out), string(stderr), err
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
			return source, filepath.Clean(target), nil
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

	mp, err := r.datasetMountpoint(dataset)
	if err != nil {
		return "", "", fmt.Errorf("%w: %s (%v)", ErrNotZFS, cleaned, err)
	}
	return dataset, mp, nil
}

func (r *RealBackend) datasetMountpoint(dataset string) (string, error) {
	out, stderr, err := r.exec("zfs", "get", "-H", "-o", "value", "mountpoint", dataset)
	if err != nil {
		return "", fmt.Errorf("zfs get mountpoint %s: %w (%s)", dataset, err, strings.TrimSpace(stderr))
	}
	mp := strings.TrimSpace(out)
	if mp == "" || mp == "none" || mp == "legacy" || mp == "-" {
		return "", fmt.Errorf("dataset %s has non-mounted mountpoint %q", dataset, mp)
	}
	return filepath.Clean(mp), nil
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
	if toSnap != "" && fromSnap == toSnap {
		return []DiffEntry{}, nil
	}

	mp, err := r.datasetMountpoint(dataset)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve mountpoint for %s: %v", ErrDiffUnavailable, dataset, err)
	}

	entries, err := r.runZfsDiff(dataset, mp, fromSnap, toSnap)
	if err == nil {
		return entries, nil
	}

	// OpenZFS requires the first snapshot to be earlier than the second.
	// If the user pinned a newer snapshot as base and selected an older snapshot,
	// flip the order and invert Added <-> Removed semantics.
	if toSnap != "" && strings.Contains(strings.ToLower(err.Error()), "earlier snapshot") {
		revEntries, revErr := r.runZfsDiff(dataset, mp, toSnap, fromSnap)
		if revErr == nil {
			return invertDiffEntries(revEntries), nil
		}
	}

	return nil, err
}

func (r *RealBackend) runZfsDiff(dataset, mp, fromSnap, toSnap string) ([]DiffEntry, error) {
	args := []string{"diff", "-H", dataset + "@" + fromSnap}
	if toSnap != "" {
		args = append(args, dataset+"@"+toSnap)
	}

	stdout, stderr, err := r.runZfsPrivileged(args...)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		lower := strings.ToLower(msg)
		// Preserve "earlier snapshot" errors so the caller can retry in reverse order.
		if strings.Contains(lower, "earlier snapshot") {
			return nil, fmt.Errorf("zfs diff %s: %w (%s)", strings.Join(args[2:], " "), err, msg)
		}
		if strings.Contains(lower, "permission denied") ||
			strings.Contains(lower, "operation not permitted") ||
			strings.Contains(lower, "not permitted") ||
			strings.Contains(lower, "unable to determine") ||
			strings.Contains(lower, "unable to obtain") {
			return nil, fmt.Errorf("%w: %v (%s)", ErrDiffUnavailable, err, msg)
		}
		return nil, fmt.Errorf("zfs diff %s: %w (%s)", strings.Join(args[2:], " "), err, msg)
	}
	return parseZfsDiffOutput(stdout, mp)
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

	for _, rawLine := range strings.Split(output, "\n") {
		if strings.TrimSpace(rawLine) == "" {
			continue
		}
		cols := strings.Split(rawLine, "\t")
		if len(cols) < 2 {
			return nil, fmt.Errorf("malformed zfs diff line %q: expected at least 2 columns", rawLine)
		}

		tag := strings.TrimSpace(cols[0])
		switch tag {
		case "+":
			entries = append(entries, DiffEntry{
				Kind:    DiffAdded,
				RelPath: stripMountpoint(unescapeZfsPath(cols[1]), mp),
			})
		case "-":
			entries = append(entries, DiffEntry{
				Kind:    DiffRemoved,
				RelPath: stripMountpoint(unescapeZfsPath(cols[1]), mp),
			})
		case "M":
			entries = append(entries, DiffEntry{
				Kind:    DiffModified,
				RelPath: stripMountpoint(unescapeZfsPath(cols[1]), mp),
			})
		case "R":
			if len(cols) < 3 {
				return nil, fmt.Errorf("malformed zfs diff rename line %q: expected 3 columns", rawLine)
			}
			entries = append(entries, DiffEntry{
				Kind:    DiffRenamed,
				OldPath: stripMountpoint(unescapeZfsPath(cols[1]), mp),
				RelPath: stripMountpoint(unescapeZfsPath(cols[2]), mp),
			})
		default:
			return nil, fmt.Errorf("unknown zfs diff change tag %q in line %q", tag, rawLine)
		}
	}
	return entries, nil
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
