package main

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	envNoElevate       = "LAZYZFS_NO_ELEVATE"
	envLegacyNoElevate = "ZTUI_NO_ELEVATE"
	envElevated        = "LAZYZFS_ELEVATED"
)

// shouldAttemptElevate decides whether lazyzfs should silently re-exec itself via passwordless sudo.
func shouldAttemptElevate(autoElevate, noElevateFlag, isMock bool, subcmd string, euid int, getenv func(string) string) bool {
	if !autoElevate || noElevateFlag || isMock || euid == 0 {
		return false
	}
	if getenv(envNoElevate) == "1" || getenv(envLegacyNoElevate) == "1" || getenv(envElevated) == "1" {
		return false
	}
	// Skip elevation for lightweight read-only shell/Yazi helpers so they stay instant (<30ms).
	switch subcmd {
	case "init", "complete-snaps", "path", "step":
		return false
	}
	return true
}

// buildElevateArgs constructs `sudo -n -E env HOME=... PATH=... ZTUI_ELEVATED=1 <exe> <args...>`.
// Explicitly forwarding HOME and PATH preserves user configs (yazi, nvim) and linuxbrew binaries
// even when sudo enforces secure_path.
func buildElevateArgs(exePath string, origArgs []string, home, pathEnv string) []string {
	argv := []string{"sudo", "-n", "-E", "env"}
	if home != "" {
		argv = append(argv, "HOME="+home)
	}
	if pathEnv != "" {
		argv = append(argv, "PATH="+pathEnv)
	}
	argv = append(argv, envElevated+"=1", exePath)
	argv = append(argv, origArgs...)
	return argv
}

// maybeElevate silently replaces the current process with root privileges when passwordless sudo
// is available. If sudo is absent or requires a password, it returns immediately and ztui continues
// normally as the current user without blocking on a password prompt.
func maybeElevate(autoElevate, noElevateFlag, isMock bool, subcmd string) {
	if !shouldAttemptElevate(autoElevate, noElevateFlag, isMock, subcmd, os.Geteuid(), os.Getenv) {
		return
	}

	sudoPath, err := exec.LookPath("sudo")
	if err != nil {
		return
	}
	// Only elevate silently when passwordless sudo is available.
	if err := exec.Command(sudoPath, "-n", "true").Run(); err != nil {
		return
	}

	exePath, err := os.Executable()
	if err != nil || exePath == "" {
		return
	}

	argv := buildElevateArgs(exePath, os.Args[1:], os.Getenv("HOME"), os.Getenv("PATH"))
	// Replace current process in-place; if Exec fails, silently fall back to current user.
	_ = syscall.Exec(sudoPath, argv, os.Environ())
}
