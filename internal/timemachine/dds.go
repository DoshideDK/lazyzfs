package timemachine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CDEvent represents a directory change emitted by a Yazi instance over DDS (`ya sub cd`).
type CDEvent struct {
	SenderID uint64
	Tab      int
	URL      string
}

type cdPayload struct {
	Tab int    `json:"tab"`
	URL string `json:"url"`
}

// ParseYaSubLine parses a single output line from `ya sub cd`, e.g.:
//
//	cd,0,77712345,{"tab":1,"url":"/var"}
func ParseYaSubLine(line string) (CDEvent, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return CDEvent{}, false
	}
	parts := strings.SplitN(line, ",", 4)
	if len(parts) != 4 || parts[0] != "cd" {
		return CDEvent{}, false
	}
	senderID, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return CDEvent{}, false
	}
	var payload cdPayload
	if err := json.Unmarshal([]byte(parts[3]), &payload); err != nil {
		return CDEvent{}, false
	}
	if payload.URL == "" {
		return CDEvent{}, false
	}
	return CDEvent{
		SenderID: senderID,
		Tab:      payload.Tab,
		URL:      payload.URL,
	}, true
}

// EmitCD instructs the Yazi instance identified by clientID to navigate to targetPath.
func EmitCD(ctx context.Context, clientID uint64, targetPath string) error {
	if clientID == 0 || targetPath == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "ya", "emit-to", strconv.FormatUint(clientID, 10), "cd", targetPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ya emit-to %d cd %q: %w (%s)", clientID, targetPath, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// EmitQuit asks the paired Yazi instance to exit cleanly when the timeline pane quits.
func EmitQuit(ctx context.Context, clientID uint64) error {
	if clientID == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, "ya", "emit-to", strconv.FormatUint(clientID, 10), "quit")
	return cmd.Run()
}

// SubscribeCD runs `ya sub cd` in a resilient loop (retrying while Yazi starts up)
// and forwards directory change events originating from clientID to the returned channel.
func SubscribeCD(ctx context.Context, clientID uint64) <-chan CDEvent {
	ch := make(chan CDEvent, 16)
	go func() {
		defer close(ch)
		for {
			if ctx.Err() != nil {
				return
			}
			_ = runYaSubOnce(ctx, clientID, ch)
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()
	return ch
}

func runYaSubOnce(ctx context.Context, clientID uint64, ch chan<- CDEvent) error {
	cmd := exec.CommandContext(ctx, "ya", "sub", "cd")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
	for scanner.Scan() {
		ev, ok := ParseYaSubLine(scanner.Text())
		if !ok || ev.SenderID != clientID {
			continue
		}
		select {
		case ch <- ev:
		case <-ctx.Done():
			_ = cmd.Wait()
			return ctx.Err()
		}
	}
	return cmd.Wait()
}

// EchoFilter suppresses self-triggered CD events when Timeline emits `ya emit-to cd`
// and Yazi echoes that same path back via `ya sub cd`.
type EchoFilter struct {
	mu      sync.Mutex
	lastURL string
	expires time.Time
	window  time.Duration
}

// NewEchoFilter creates an EchoFilter with the given suppression window.
func NewEchoFilter(window time.Duration) *EchoFilter {
	if window <= 0 {
		window = 1500 * time.Millisecond
	}
	return &EchoFilter{window: window}
}

// RecordEmitted marks targetPath as recently emitted by Timeline.
func (f *EchoFilter) RecordEmitted(targetPath string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastURL = filepath.Clean(targetPath)
	f.expires = time.Now().Add(f.window)
}

// IsEcho returns true if url matches the recently emitted path within the window.
func (f *EchoFilter) IsEcho(url string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lastURL == "" || time.Now().After(f.expires) {
		return false
	}
	return filepath.Clean(url) == f.lastURL
}

// ResolveSnapshotDir resolves the best existing directory inside snapshot snapName for relPath.
// If the exact directory does not exist in that snapshot, it walks up parent directories
// until it finds one that exists (at worst falling back to the snapshot root).
// Returns (resolvedDir, fellBack).
func ResolveSnapshotDir(mountpoint, snapName, relPath string) (string, bool) {
	snapRoot := filepath.Join(mountpoint, ".zfs", "snapshot", snapName)
	trimmed := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	if trimmed == "" || trimmed == "." {
		return snapRoot, false
	}

	exact := filepath.Join(snapRoot, filepath.FromSlash(trimmed))
	if info, err := os.Stat(exact); err == nil {
		if info.IsDir() {
			return exact, false
		}
		return filepath.Dir(exact), false
	}

	// Walk upward until we hit an existing parent directory within snapRoot.
	cur := filepath.Dir(exact)
	for {
		if info, err := os.Stat(cur); err == nil && info.IsDir() {
			return cur, true
		}
		if cur == snapRoot || len(cur) <= len(snapRoot) {
			return snapRoot, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return snapRoot, true
		}
		cur = parent
	}
}
