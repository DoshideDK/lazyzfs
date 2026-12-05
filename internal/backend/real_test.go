package backend

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestUnescapeZfsPath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain ascii",
			in:   "/tank/home/src/main.go",
			want: "/tank/home/src/main.go",
		},
		{
			name: "spaces and tabs",
			in:   `/tank/my\040folder/file\011name.txt`,
			want: "/tank/my folder/file\tname.txt",
		},
		{
			name: "chinese utf8 octal sequence",
			// "中文" in UTF-8 is E4 B8 AD E6 96 87 -> octal 344 270 255 346 226 207
			in:   `/tank/docs/\344\270\255\346\226\207.md`,
			want: "/tank/docs/中文.md",
		},
		{
			name: "escaped backslash and octal backslash",
			in:   `/tank/a\\b/\134c`,
			want: `/tank/a\b/\c`,
		},
		{
			name: "trailing incomplete escape kept literal",
			in:   `/tank/foo\04`,
			want: `/tank/foo\04`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := unescapeZfsPath(tc.in)
			if got != tc.want {
				t.Fatalf("unescapeZfsPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseZfsListOutput(t *testing.T) {
	raw := "" +
		"tank/home@20261205_180000\t1796493600\t4096\n" +
		"tank/home/child@20261205_170000\t1796490000\t1024\n" +
		"tank/home@20261205_100000\t1796464800\t-\n"

	snaps, err := parseZfsListOutput("tank/home", raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("got %d snapshots, want 2 (child dataset snapshot should be skipped)", len(snaps))
	}

	if snaps[0].Name != "20261205_180000" || snaps[0].Dataset != "tank/home" {
		t.Errorf("snap[0] = %+v, unexpected name/dataset", snaps[0])
	}
	if !snaps[0].CreatedAt.Equal(time.Unix(1796493600, 0).UTC()) {
		t.Errorf("snap[0].CreatedAt = %v, want %v", snaps[0].CreatedAt, time.Unix(1796493600, 0).UTC())
	}
	if snaps[0].UsedBytes != 4096 {
		t.Errorf("snap[0].UsedBytes = %d, want 4096", snaps[0].UsedBytes)
	}

	if snaps[1].Name != "20261205_100000" || snaps[1].UsedBytes != 0 {
		t.Errorf("snap[1] = %+v, want name=20261205_100000 used=0", snaps[1])
	}
}

func TestParseZfsListOutputErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"too few columns", "tank/home@snap1\t1796493600\n"},
		{"invalid timestamp", "tank/home@snap1\tnotanumber\t100\n"},
		{"invalid used bytes", "tank/home@snap1\t1796493600\tbad\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseZfsListOutput("tank/home", tc.raw); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestParseZfsDiffOutput(t *testing.T) {
	raw := "" +
		"+\t/mnt/tank/home/new\\040file.txt\n" +
		"-\t/mnt/tank/home/old\\011file.conf\n" +
		"M\t/mnt/tank/home/docs/\\344\\270\\255\\346\\226\\207.md\n" +
		"R\t/mnt/tank/home/a.txt\t/mnt/tank/home/dir/b.txt\n"

	entries, err := parseZfsDiffOutput(raw, "/mnt/tank/home")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4", len(entries))
	}

	want := []DiffEntry{
		{Kind: DiffAdded, RelPath: "/new file.txt"},
		{Kind: DiffRemoved, RelPath: "/old\tfile.conf"},
		{Kind: DiffModified, RelPath: "/docs/中文.md"},
		{Kind: DiffRenamed, OldPath: "/a.txt", RelPath: "/dir/b.txt"},
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry[%d] = %+v, want %+v", i, entries[i], want[i])
		}
	}
}

func TestParseZfsDiffOutputErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"missing tab", "M /mnt/tank/a\n"},
		{"rename missing destination", "R\t/mnt/tank/a\n"},
		{"unknown tag", "X\t/mnt/tank/a\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseZfsDiffOutput(tc.raw, "/mnt/tank"); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRealBackendErrorMappings(t *testing.T) {
	t.Run("ResolveDataset via findmnt and non-zfs", func(t *testing.T) {
		rb := &RealBackend{
			runCmd: func(name string, args ...string) ([]byte, []byte, error) {
				if name == "findmnt" {
					return []byte("tank/data /mnt/tank/data zfs\n"), nil, nil
				}
				return nil, nil, errors.New("unexpected command")
			},
		}
		ds, mp, err := rb.ResolveDataset("/mnt/tank/data/.zfs/snapshot/s1/file.txt")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ds != "tank/data" || mp != "/mnt/tank/data" {
			t.Fatalf("got (%q, %q), want (tank/data, /mnt/tank/data)", ds, mp)
		}

		rbExt4 := &RealBackend{
			runCmd: func(name string, args ...string) ([]byte, []byte, error) {
				return []byte("/dev/sda1 / ext4\n"), nil, nil
			},
		}
		if _, _, err := rbExt4.ResolveDataset("/etc/hosts"); !errors.Is(err, ErrNotZFS) {
			t.Fatalf("expected ErrNotZFS, got %v", err)
		}
	})

	t.Run("CreateSnapshot exists error", func(t *testing.T) {
		rb := &RealBackend{
			runCmd: func(name string, args ...string) ([]byte, []byte, error) {
				return nil, []byte("cannot create snapshot 'tank/data@s1': dataset already exists\n"), errors.New("exit status 1")
			},
		}
		if err := rb.CreateSnapshot("tank/data", "s1"); !errors.Is(err, ErrSnapExists) {
			t.Fatalf("expected ErrSnapExists, got %v", err)
		}
	})

	t.Run("DestroySnapshot not found error", func(t *testing.T) {
		rb := &RealBackend{
			runCmd: func(name string, args ...string) ([]byte, []byte, error) {
				return nil, []byte("could not find any snapshots to destroy; check snapshot names.\n"), errors.New("exit status 1")
			},
		}
		if err := rb.DestroySnapshot("tank/data", "missing"); !errors.Is(err, ErrSnapNotFound) {
			t.Fatalf("expected ErrSnapNotFound, got %v", err)
		}
	})

	t.Run("DiffSnapshots permission denied maps to ErrDiffUnavailable", func(t *testing.T) {
		rb := &RealBackend{
			runCmd: func(name string, args ...string) ([]byte, []byte, error) {
				if len(args) > 0 && args[0] == "get" {
					return []byte("/mnt/tank/data\n"), nil, nil
				}
				return nil, []byte("Unable to determine path or stats for object: Permission denied\n"), errors.New("exit status 1")
			},
		}
		if _, err := rb.DiffSnapshots("tank/data", "s1", "s2"); !errors.Is(err, ErrDiffUnavailable) {
			t.Fatalf("expected ErrDiffUnavailable, got %v", err)
		}
	})
}


func TestRealBackendDiffSameSnapshotShortCircuits(t *testing.T) {
	called := false
	rb := &RealBackend{
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			called = true
			return nil, nil, errors.New("should not be called")
		},
	}

	entries, err := rb.DiffSnapshots("zpool/app", "20261206_033417", "20261206_033417")
	if err != nil {
		t.Fatalf("expected nil error for same-snapshot diff, got %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty diff entries, got %+v", entries)
	}
	if called {
		t.Fatalf("expected runCmd not to be called when fromSnap == toSnap")
	}
}

func TestRealBackendDiffReversesOrderOnNotEarlier(t *testing.T) {
	rb := &RealBackend{
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			if name == "zfs" && len(args) >= 2 && args[0] == "get" {
				return []byte("/mnt/app\n"), nil, nil
			}
			if name == "zfs" && len(args) == 4 && args[0] == "diff" {
				if args[2] == "zpool/app@newer" && args[3] == "zpool/app@older" {
					return nil, []byte("Unable to obtain diffs: not an earlier snapshot from the same fs\n"), errors.New("exit status 1")
				}
				if args[2] == "zpool/app@older" && args[3] == "zpool/app@newer" {
					return []byte("+\t/mnt/app/added.txt\n-\t/mnt/app/removed.txt\nM\t/mnt/app/mod.txt\nR\t/mnt/app/old.txt\t/mnt/app/new.txt\n"), nil, nil
				}
			}
			return nil, nil, errors.New("unexpected command")
		},
	}

	entries, err := rb.DiffSnapshots("zpool/app", "newer", "older")
	if err != nil {
		t.Fatalf("expected reversed diff to succeed, got %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(entries))
	}
	if entries[0].Kind != DiffRemoved || entries[0].RelPath != "/added.txt" {
		t.Fatalf("expected added->removed inversion, got %+v", entries[0])
	}
	if entries[1].Kind != DiffAdded || entries[1].RelPath != "/removed.txt" {
		t.Fatalf("expected removed->added inversion, got %+v", entries[1])
	}
	if entries[2].Kind != DiffModified || entries[2].RelPath != "/mod.txt" {
		t.Fatalf("expected modified preserved, got %+v", entries[2])
	}
	if entries[3].Kind != DiffRenamed || entries[3].OldPath != "/new.txt" || entries[3].RelPath != "/old.txt" {
		t.Fatalf("expected rename inverted, got %+v", entries[3])
	}
}

func TestRealBackendDiffUnableToObtainFallsBack(t *testing.T) {
	rb := &RealBackend{
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			if name == "zfs" && len(args) >= 2 && args[0] == "get" {
				return []byte("/mnt/app\n"), nil, nil
			}
			return nil, []byte("Unable to obtain diffs: permission denied\n"), errors.New("exit status 1")
		},
	}

	_, err := rb.DiffSnapshots("zpool/app", "s1", "")
	if !errors.Is(err, ErrDiffUnavailable) {
		t.Fatalf("expected ErrDiffUnavailable, got %v", err)
	}
}


func TestRealBackendAutoSudoFallback(t *testing.T) {
	var calls []string
	rb := &RealBackend{
		ZFSSudo: "auto",
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			if name == "zfs" && len(args) >= 2 && args[0] == "snapshot" {
				return nil, []byte("cannot create snapshot: permission denied\n"), errors.New("exit status 1")
			}
			if name == "sudo" && len(args) >= 3 && args[0] == "-n" && args[1] == "zfs" && args[2] == "snapshot" {
				return nil, nil, nil
			}
			return nil, nil, errors.New("unexpected call")
		},
	}

	if err := rb.CreateSnapshot("zpool/app", "test_snap"); err != nil {
		t.Fatalf("expected auto sudo -n fallback to succeed, got %v", err)
	}
	if len(calls) != 2 || calls[0] != "zfs snapshot zpool/app@test_snap" || calls[1] != "sudo -n zfs snapshot zpool/app@test_snap" {
		t.Fatalf("unexpected command sequence: %v", calls)
	}
}

func TestRealBackendAlwaysSudo(t *testing.T) {
	var calls []string
	rb := &RealBackend{
		ZFSSudo: "always",
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return nil, nil, nil
		},
	}

	if err := rb.DestroySnapshot("zpool/app", "old_snap"); err != nil {
		t.Fatalf("expected always sudo to succeed, got %v", err)
	}
	if len(calls) != 1 || calls[0] != "sudo -n zfs destroy zpool/app@old_snap" {
		t.Fatalf("expected direct sudo -n zfs destroy, got %v", calls)
	}
}

func TestRealBackendMountpointAndAutoSudoCaching(t *testing.T) {
	var getCalls int
	var zfsDiffCalls int
	var sudoDiffCalls int

	rb := &RealBackend{
		ZFSSudo: "auto",
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			if name == "zfs" && len(args) >= 1 && args[0] == "get" {
				getCalls++
				return []byte("/mnt/app\n"), nil, nil
			}
			if name == "zfs" && len(args) >= 1 && args[0] == "diff" {
				zfsDiffCalls++
				return nil, []byte("Unable to obtain diffs: permission denied\n"), errors.New("exit status 1")
			}
			if name == "sudo" && len(args) >= 3 && args[0] == "-n" && args[1] == "zfs" && args[2] == "diff" {
				sudoDiffCalls++
				return []byte("M\t/mnt/app/a.txt\n"), nil, nil
			}
			return nil, nil, errors.New("unexpected command")
		},
	}

	if _, err := rb.DiffSnapshots("zpool/app", "s1", "s2"); err != nil {
		t.Fatalf("first DiffSnapshots failed: %v", err)
	}
	if _, err := rb.DiffSnapshots("zpool/app", "s2", "s3"); err != nil {
		t.Fatalf("second DiffSnapshots failed: %v", err)
	}

	if getCalls != 1 {
		t.Fatalf("expected mountpoint lookup to be cached (1 zfs get), got %d", getCalls)
	}
	if zfsDiffCalls != 1 {
		t.Fatalf("expected auto sudo to be cached after first fallback (1 unprivileged zfs diff), got %d", zfsDiffCalls)
	}
	if sudoDiffCalls != 2 {
		t.Fatalf("expected 2 sudo zfs diff calls, got %d", sudoDiffCalls)
	}
}

func TestRealBackendDiffSnapshotsContextCanceled(t *testing.T) {
	called := false
	rb := &RealBackend{
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			called = true
			return nil, nil, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := rb.DiffSnapshotsContext(ctx, "zpool/app", "s1", "s2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if called {
		t.Fatalf("expected command not to be invoked on already-canceled context")
	}
}

func TestRealBackendHasChangesContext(t *testing.T) {
	rb := &RealBackend{
		runCmd: func(name string, args ...string) ([]byte, []byte, error) {
			if name == "zfs" && len(args) >= 1 && args[0] == "get" {
				return []byte("/mnt/app\n"), nil, nil
			}
			return []byte("M\t/mnt/app/sub\n+\t/mnt/app/other/file.txt\n"), nil, nil
		},
	}

	// Only M /mnt/app/sub (directory mtime noise) and /mnt/app/other/file.txt exist;
	// checking /sub as a directory should report false.
	changed, err := rb.HasChangesContext(context.Background(), "zpool/app", "s1", "s2", "/sub", true)
	if err != nil {
		t.Fatalf("HasChangesContext(/sub): %v", err)
	}
	if changed {
		t.Fatalf("expected false for /sub when only M /sub noise and /other/file.txt exist")
	}

	// Checking /other should report true.
	changed, err = rb.HasChangesContext(context.Background(), "zpool/app", "s1", "s2", "/other", true)
	if err != nil {
		t.Fatalf("HasChangesContext(/other): %v", err)
	}
	if !changed {
		t.Fatalf("expected true for /other")
	}
}
