package tm

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuildTmuxConfDisablesPrefixAndAvoidsAltHJKL(t *testing.T) {
	conf := BuildTmuxConf()

	for _, want := range []string{
		"set -g prefix None",
		"unbind-key -a",
		"set -g status off",
		"set -g set-titles off",
		"set -g allow-rename off",
		"set -g automatic-rename off",
		"set -sg escape-time 0",
		"set -g mouse on",
		"bind-key -n F6 select-pane -t :.+",
		"bind-key -n [ if-shell -F",
		"send-keys -t tm:0.0 j",
		"bind-key -n ] if-shell -F",
		"send-keys -t tm:0.0 k",
		"bind-key -n Q if-shell -F",
		"send-keys -t tm:0.0 Q",
		"allow-passthrough on",
		"extended-keys on",
		`set-hook -g pane-exited "kill-server"`,
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("expected BuildTmuxConf() to contain %q", want)
		}
	}

	nestedConf := BuildTmuxConfWithNested(true)
	if !strings.Contains(nestedConf, "allow-passthrough off") || strings.Contains(nestedConf, "allow-passthrough on") {
		t.Errorf("expected nested tmux conf to disable allow-passthrough, got:\n%s", nestedConf)
	}

	if !IsInsideMultiplexer(func(k string) string {
		if k == "TMUX" {
			return "/tmp/tmux-1000/default,1,0"
		}
		return ""
	}) {
		t.Errorf("expected TMUX env to be detected as multiplexer")
	}
	if !IsInsideMultiplexer(func(k string) string {
		if k == "TERM" {
			return "tmux-256color"
		}
		return ""
	}) {
		t.Errorf("expected TERM=tmux-256color (SSH from local tmux) to be detected as multiplexer")
	}
	if IsInsideMultiplexer(func(k string) string {
		if k == "TERM" {
			return "xterm-kitty"
		}
		return ""
	}) {
		t.Errorf("expected direct xterm-kitty not to be detected as multiplexer")
	}

	for _, forbidden := range []string{"M-h", "M-l", "M-j", "M-k", "Alt+h", "Alt+l"} {
		if strings.Contains(conf, forbidden) {
			t.Errorf("BuildTmuxConf() must NOT bind %q (reserved for outer tmux)", forbidden)
		}
	}
}

func TestParseYaSubCDLine(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		wantID    string
		wantURL   string
		wantMatch bool
	}{
		{
			name:      "matching client cd event",
			line:      `cd,0,1234567,{"tab":1,"url":"/mnt/tank/proj/src"}`,
			wantID:    "1234567",
			wantURL:   "/mnt/tank/proj/src",
			wantMatch: true,
		},
		{
			name:      "path containing comma and spaces",
			line:      `cd,42,999,{"tab":1,"url":"/mnt/tank/a, b/docs"}`,
			wantID:    "999",
			wantURL:   "/mnt/tank/a, b/docs",
			wantMatch: true,
		},
		{
			name:      "different client id ignored",
			line:      `cd,0,8888,{"tab":1,"url":"/mnt/tank/other"}`,
			wantID:    "1234567",
			wantURL:   "",
			wantMatch: false,
		},
		{
			name:      "non-cd event ignored",
			line:      `hover,0,1234567,{"tab":1,"url":"/mnt/tank/file.txt"}`,
			wantID:    "1234567",
			wantURL:   "",
			wantMatch: false,
		},
		{
			name:      "malformed json ignored",
			line:      `cd,0,1234567,{bad}`,
			wantID:    "1234567",
			wantURL:   "",
			wantMatch: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseYaSubCDLine(tc.line, tc.wantID)
			if ok != tc.wantMatch || got != tc.wantURL {
				t.Fatalf("ParseYaSubCDLine(%q, %q) = (%q, %v), want (%q, %v)",
					tc.line, tc.wantID, got, ok, tc.wantURL, tc.wantMatch)
			}
		})
	}
}

func TestParseYaSubEventLine(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		wantID    string
		wantKind  YaziEventKind
		wantURL   string
		wantMatch bool
	}{
		{
			name:      "hover event matches",
			line:      `hover,0,77777,{"tab":1,"url":"/mnt/tank/proj/main.go"}`,
			wantID:    "77777",
			wantKind:  YaziEventHover,
			wantURL:   "/mnt/tank/proj/main.go",
			wantMatch: true,
		},
		{
			name:      "hover null url ignored",
			line:      `hover,0,77777,{"tab":1,"url":null}`,
			wantID:    "77777",
			wantMatch: false,
		},
		{
			name:      "cd event matches",
			line:      `cd,0,77777,{"tab":1,"url":"/mnt/tank/proj"}`,
			wantID:    "77777",
			wantKind:  YaziEventCD,
			wantURL:   "/mnt/tank/proj",
			wantMatch: true,
		},
		{
			name:      "unknown event ignored",
			line:      `rename,0,77777,{"tab":1,"url":"/mnt/tank/proj/a"}`,
			wantID:    "77777",
			wantMatch: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseYaSubEventLine(tc.line, tc.wantID)
			if ok != tc.wantMatch || got.Kind != tc.wantKind || got.URL != tc.wantURL {
				t.Fatalf("ParseYaSubEventLine(%q, %q) = (%+v, %v), want ({%q %q}, %v)",
					tc.line, tc.wantID, got, ok, tc.wantKind, tc.wantURL, tc.wantMatch)
			}
		})
	}
}

func TestBuildSidebarAndYaziArgs(t *testing.T) {
	opts := Options{
		TargetPath: "/mnt/tank/my proj",
		ConfigPath: "/home/dk/.config/lazyzfs/config.toml",
		CWDFile:    "/tmp/cwd.out",
		MockDir:    "/tmp/mock",
	}
	gotSidebar := BuildSidebarArgs(opts, "/usr/local/bin/lazyzfs", "4242", "lazyzfs-tm-1", "tm:0.1")
	wantSidebar := []string{
		"/usr/local/bin/lazyzfs",
		"--no-elevate",
		"--tm-sidebar",
		"--tm-yazi-id", "4242",
		"--tm-tmux-socket", "lazyzfs-tm-1",
		"--tm-tmux-pane", "tm:0.1",
		"--config", "/home/dk/.config/lazyzfs/config.toml",
		"--mock", "/tmp/mock",
		"--cwd-file", "/tmp/cwd.out",
		"/mnt/tank/my proj",
	}
	if !reflect.DeepEqual(gotSidebar, wantSidebar) {
		t.Fatalf("BuildSidebarArgs mismatch:\ngot:  %#v\nwant: %#v", gotSidebar, wantSidebar)
	}

	// Outer tmux mode omits --tm-tmux-socket and passes the native pane ID.
	gotOuterSidebar := BuildSidebarArgs(opts, "/usr/local/bin/lazyzfs", "4242", "", "%12")
	for _, s := range gotOuterSidebar {
		if s == "--tm-tmux-socket" {
			t.Fatalf("expected outer tmux sidebar args to omit --tm-tmux-socket, got: %#v", gotOuterSidebar)
		}
	}
	if !strings.Contains(strings.Join(gotOuterSidebar, " "), "--tm-tmux-pane %12") {
		t.Fatalf("expected outer tmux sidebar args to contain --tm-tmux-pane %%12, got: %#v", gotOuterSidebar)
	}

	gotYazi := BuildYaziArgs("/usr/bin/yazi", "4242", "/tmp/cwd.out", "/mnt/tank/my proj")
	wantYazi := []string{"/usr/bin/yazi", "--client-id", "4242", "--cwd-file", "/tmp/cwd.out", "/mnt/tank/my proj"}
	if !reflect.DeepEqual(gotYazi, wantYazi) {
		t.Fatalf("BuildYaziArgs mismatch:\ngot:  %#v\nwant: %#v", gotYazi, wantYazi)
	}

	joined := ShellJoin(gotYazi)
	if !strings.Contains(joined, "'/mnt/tank/my proj'") {
		t.Fatalf("expected ShellJoin to quote path with space, got: %s", joined)
	}
}

func TestStripEnvKeyAndNormalizePercent(t *testing.T) {
	env := []string{"PATH=/usr/bin", "TMUX=/tmp/tmux-1000/default,123,0", "HOME=/home/dk"}
	cleaned := StripEnvKey(env, "TMUX")
	want := []string{"PATH=/usr/bin", "HOME=/home/dk"}
	if !reflect.DeepEqual(cleaned, want) {
		t.Fatalf("StripEnvKey = %v, want %v", cleaned, want)
	}

	if normalizeSidebarPercent(0) != DefaultSidebarPercent {
		t.Fatalf("expected default percent")
	}
	if normalizeSidebarPercent(5) != minSidebarPercent {
		t.Fatalf("expected clamped min percent")
	}
	if normalizeSidebarPercent(90) != maxSidebarPercent {
		t.Fatalf("expected clamped max percent")
	}
}

func TestParseProcStatAndSenderID(t *testing.T) {
	comm, ppid, ok := parseProcStat("12345 (yazi) S 6789 12345 12345 0 -1 4194304 100 0 0 0")
	if !ok || comm != "yazi" || ppid != 6789 {
		t.Fatalf("parseProcStat = (%q, %d, %v), want (yazi, 6789, true)", comm, ppid, ok)
	}
	// Process name containing spaces and parentheses.
	comm2, ppid2, ok2 := parseProcStat("42 (my (app) v2) R 100 42 42")
	if !ok2 || comm2 != "my (app) v2" || ppid2 != 100 {
		t.Fatalf("parseProcStat nested parens = (%q, %d, %v)", comm2, ppid2, ok2)
	}

	ev, ok := ParseYaSubEventLine(`cd,0,55555,{"tab":1,"url":"/mnt/tank/other"}`, "")
	if !ok || ev.SenderID != "55555" || ev.URL != "/mnt/tank/other" {
		t.Fatalf("ParseYaSubEventLine wildcard = (%+v, %v)", ev, ok)
	}
}

// TestNestedTmuxNoEscapeSequenceLeakRegression guards against a recurring regression where
// nested tmux or SSH sessions enable allow-passthrough, use async if-shell -b (which races
// against fast Yazi startup), or allow title mutations, causing Yazi's Kitty Graphics APC probes
// (\x1b_Gi=...,a=q,...\x1b\\) to leak into the outer tmux as garbage window titles.
func TestNestedTmuxNoEscapeSequenceLeakRegression(t *testing.T) {
	// 1. Direct local terminal may enable passthrough synchronously.
	direct := BuildTmuxConfWithNested(false)
	if !strings.Contains(direct, "set -gq allow-passthrough on") {
		t.Fatalf("direct terminal tmux conf should enable allow-passthrough synchronously")
	}

	// 2. Nested/SSH multiplexer MUST disable allow-passthrough SYNCHRONOUSLY (no async if-shell -b race)
	// and disable all title mutations.
	nested := BuildTmuxConfWithNested(true)
	for _, mustContain := range []string{
		"set -gq allow-passthrough off",
		"set -g set-titles off",
		"set -g allow-rename off",
		"set -g automatic-rename off",
	} {
		if !strings.Contains(nested, mustContain) {
			t.Errorf("nested tmux conf missing anti-leak setting %q:\n%s", mustContain, nested)
		}
	}
	for _, forbidden := range []string{
		"allow-passthrough on",
		"if-shell -b",
		"TERM_PROGRAM",
	} {
		if strings.Contains(nested, forbidden) {
			t.Errorf("REGRESSION: nested tmux conf MUST NOT contain %q (causes Kitty APC leak):\n%s", forbidden, nested)
		}
	}

	// 3. SSH from local tmux (TMUX unset, TERM=tmux-256color/screen) or any SSH session MUST disable passthrough.
	for _, envCase := range []map[string]string{
		{"TERM": "tmux-256color"},
		{"TERM": "tmux"},
		{"TERM": "screen-256color"},
		{"TMUX": "/tmp/tmux-1000/default,1,0"},
		{"SSH_CONNECTION": "10.0.0.2 51234 10.0.0.1 22", "TERM": "xterm-256color"},
		{"SSH_TTY": "/dev/pts/1", "TERM": "xterm-kitty"},
	} {
		if !ShouldDisablePassthrough(func(k string) string { return envCase[k] }) {
			t.Errorf("ShouldDisablePassthrough must return true for env %v", envCase)
		}
	}
	if ShouldDisablePassthrough(func(k string) string {
		if k == "TERM" {
			return "xterm-kitty"
		}
		return ""
	}) {
		t.Errorf("ShouldDisablePassthrough should be false for direct local xterm-kitty")
	}

	// 4. Nested/SSH Yazi launch argv MUST unset TMUX and TMUX_PANE so Yazi cannot execute
	// `tmux set -p allow-passthrough on` and bypass allow-passthrough off.
	nestedLaunch := BuildYaziLaunchArgs("/usr/bin/yazi", "42", "", "/tmp", true)
	wantNestedLaunch := []string{"env", "-u", "TMUX", "-u", "TMUX_PANE", "/usr/bin/yazi", "--client-id", "42", "/tmp"}
	if !reflect.DeepEqual(nestedLaunch, wantNestedLaunch) {
		t.Fatalf("BuildYaziLaunchArgs(nested=true) = %#v, want %#v", nestedLaunch, wantNestedLaunch)
	}
	directLaunch := BuildYaziLaunchArgs("/usr/bin/yazi", "42", "", "/tmp", false)
	wantDirectLaunch := []string{"/usr/bin/yazi", "--client-id", "42", "/tmp"}
	if !reflect.DeepEqual(directLaunch, wantDirectLaunch) {
		t.Fatalf("BuildYaziLaunchArgs(nested=false) = %#v, want %#v", directLaunch, wantDirectLaunch)
	}
}

// TestNestedTmuxYaziZeroKittyAPCLeakPTY runs a real ephemeral tmux + Yazi session attached to a
// PTY when tmux, yazi, and python3 are available locally, verifying at the raw byte-stream level
// that zero Kitty Graphics APC sequences (\x1b_Gi=...) leak out of the inner tmux.
func TestNestedTmuxYaziZeroKittyAPCLeakPTY(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	yaziBin, err := exec.LookPath("yazi")
	if err != nil {
		t.Skip("yazi not installed")
	}
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}

	tmpDir := t.TempDir()
	confPath := filepath.Join(tmpDir, "tmux.conf")
	if err := os.WriteFile(confPath, []byte(BuildTmuxConfWithNested(true)), 0o600); err != nil {
		t.Fatalf("write tmux.conf: %v", err)
	}
	launchArgs := BuildYaziLaunchArgs(yaziBin, "987654321", "", tmpDir, true)

	pyScript := `
import json, os, pty, select, subprocess, sys, time
conf, launch_json = sys.argv[1], sys.argv[2]
launch = json.loads(launch_json)
sock = f"lazyzfs-test-noleak-{os.getpid()}"
env = dict(os.environ)
env.pop("TMUX", None)
env["TERM"] = "tmux-256color"
env["SSH_CONNECTION"] = "10.0.0.2 50000 10.0.0.1 22"
subprocess.run(["tmux", "-L", sock, "-f", conf, "new-session", "-d", "-s", "tm", "-x", "100", "-y", "30", "--"] + launch, env=env, check=True)
master, slave = pty.openpty()
proc = subprocess.Popen(["tmux", "-L", sock, "attach-session", "-t", "tm"], env=env, stdin=slave, stdout=slave, stderr=slave, close_fds=True)
os.close(slave)
chunks = []
deadline = time.monotonic() + 1.5
while time.monotonic() < deadline:
    r, _, _ = select.select([master], [], [], 0.1)
    if r:
        try:
            data = os.read(master, 65536)
            if not data:
                break
            chunks.append(data)
        except OSError:
            break
subprocess.run(["tmux", "-L", sock, "kill-server"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
proc.wait(timeout=3)
os.close(master)
raw = b"".join(chunks)
for needle in (b"\x1b_G", b"Gi=", b"L3lhemkt", b"\x1b]0;", b"\x1b]2;"):
    if needle in raw:
        print(f"LEAKED:{needle!r}")
        sys.exit(1)
print("CLEAN")
`
	launchJSON := `["` + strings.Join(launchArgs, `","`) + `"]`
	out, err := exec.Command(pyBin, "-c", pyScript, confPath, launchJSON).CombinedOutput()
	if err != nil {
		t.Fatalf("PTY escape-sequence leak check failed: %v\noutput: %s", err, string(out))
	}
	if !strings.Contains(string(out), "CLEAN") {
		t.Fatalf("unexpected PTY check output: %s", string(out))
	}
}
