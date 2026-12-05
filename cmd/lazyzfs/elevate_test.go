package main

import (
	"reflect"
	"testing"
)

func TestShouldAttemptElevate(t *testing.T) {
	emptyEnv := func(string) string { return "" }

	if !shouldAttemptElevate(true, false, false, "", 1000, emptyEnv) {
		t.Fatalf("expected elevation for normal non-root TUI launch")
	}
	if shouldAttemptElevate(false, false, false, "", 1000, emptyEnv) {
		t.Fatalf("expected no elevation when auto_elevate=false")
	}
	if shouldAttemptElevate(true, true, false, "", 1000, emptyEnv) {
		t.Fatalf("expected no elevation when --no-elevate is set")
	}
	if shouldAttemptElevate(true, false, true, "", 1000, emptyEnv) {
		t.Fatalf("expected no elevation in mock mode")
	}
	if shouldAttemptElevate(true, false, false, "", 0, emptyEnv) {
		t.Fatalf("expected no elevation when already root (euid=0)")
	}
	for _, sub := range []string{"init", "complete-snaps", "path"} {
		if shouldAttemptElevate(true, false, false, sub, 1000, emptyEnv) {
			t.Fatalf("expected no elevation for lightweight subcommand %q", sub)
		}
	}
	if !shouldAttemptElevate(true, false, false, "restore", 1000, emptyEnv) {
		t.Fatalf("expected elevation for restore subcommand")
	}
	if shouldAttemptElevate(true, false, false, "", 1000, func(k string) string {
		if k == envElevated {
			return "1"
		}
		return ""
	}) {
		t.Fatalf("expected no re-elevation when LAZYZFS_ELEVATED=1")
	}
	if shouldAttemptElevate(true, false, false, "", 1000, func(k string) string {
		if k == envNoElevate {
			return "1"
		}
		return ""
	}) {
		t.Fatalf("expected no elevation when LAZYZFS_NO_ELEVATE=1")
	}
}

func TestBuildElevateArgs(t *testing.T) {
	got := buildElevateArgs(
		"/mnt/zpool/home/dk/.local/bin/lazyzfs",
		[]string{"--cwd-file", "/tmp/cwd", "/mnt/zpool/app"},
		"/mnt/zpool/home/dk",
		"/home/linuxbrew/.linuxbrew/bin:/usr/bin",
	)
	want := []string{
		"sudo", "-n", "-E", "env",
		"HOME=/mnt/zpool/home/dk",
		"PATH=/home/linuxbrew/.linuxbrew/bin:/usr/bin",
		"LAZYZFS_ELEVATED=1",
		"/mnt/zpool/home/dk/.local/bin/lazyzfs",
		"--cwd-file", "/tmp/cwd", "/mnt/zpool/app",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildElevateArgs mismatch:\n got: %v\nwant: %v", got, want)
	}
}
