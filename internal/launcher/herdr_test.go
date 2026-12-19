package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestInHerdr(t *testing.T) {
	for _, c := range []struct {
		tui, core string
		want      bool
		switches  bool
	}{
		{"", "", false, false},
		{"1", "", true, true},
		{"", "t7", true, false},
		{"1", "t7", true, true}, // the TUI inside a core terminal
	} {
		t.Setenv("HERDR_ENV", c.tui)
		t.Setenv("HC_TERMINAL_ID", c.core)
		if InHerdr() != c.want || HerdrSwitches() != c.switches {
			t.Errorf("HERDR_ENV=%q HC_TERMINAL_ID=%q: in %v, switches %v", c.tui, c.core, InHerdr(), HerdrSwitches())
		}
	}
}

func TestHcTabArgs(t *testing.T) {
	argv := []string{"ssh", "-F", "/my configs/ssh", "oak"}
	got := hcTabArgs("linux", "oak", "sp1", "tb1", "", argv)
	want := []string{"run", "--json", "--bg", "--no-parent", "--no-notify",
		"--label=herdr.space=sp1", "--label=herdr.tab=tb1", "--rm", "--",
		"/bin/sh", "-c", holdScript, "sh", "oak", "ssh", "-F", "/my configs/ssh", "oak"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	// The Herdr app only looks past the wrapper for this exact shape.
	if !strings.Contains(holdScript, `"$@"`) {
		t.Error("the tab would be named sh")
	}
	got = hcTabArgs("linux", "oak", "sp1", "tb1", "/run/it's/agent", argv)
	if script := got[len(got)-7]; !strings.HasPrefix(script, `export SSH_AUTH_SOCK='/run/it'\''s/agent'`+"\n") {
		t.Errorf("agent: %q", script)
	}
	got = hcTabArgs("windows", "oak", "sp1", "tb1", "", argv)
	if !slices.Equal(got[len(got)-5:], append([]string{"--"}, argv...)) || slices.Contains(got, "--rm") {
		t.Errorf("windows: %q", got)
	}
}

// The wrapper passes arguments untouched, keeps the exit status, and waits
// only when there's an error to read.
func TestHoldScript(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	script(t, dir, "ssh", `printf '<%s>' "$@"; exit "$CODE"`)
	script(t, dir, "sftp", `exit "$CODE"`)
	for _, c := range []struct {
		cmd, code string
		holds     bool
	}{
		{"ssh", "0", false},
		{"ssh", "1", false}, // the remote shell's last command failed
		{"ssh", "255", true},
		{"sftp", "0", false},
		{"sftp", "1", true},
		{"sftp", "130", false}, // ctrl+c
	} {
		cmd := exec.Command("/bin/sh", "-c", holdScript, "sh", "oak", filepath.Join(dir, c.cmd), "a b", `$HOME '"`)
		cmd.Env = append(os.Environ(), "CODE="+c.code)
		cmd.Stdin = strings.NewReader("\n")
		out, _ := cmd.CombinedOutput()
		if got := strings.Contains(string(out), "[oak ended with status "+c.code); got != c.holds {
			t.Errorf("%s exits %s: holds %v\n%s", c.cmd, c.code, got, out)
		}
		if c.cmd == "ssh" && !strings.HasPrefix(string(out), `<a b><$HOME '">`) {
			t.Errorf("arguments: %s", out)
		}
		if got := cmd.ProcessState.ExitCode(); got != map[string]int{"0": 0, "1": 1, "130": 130, "255": 255}[c.code] {
			t.Errorf("%s exits %s: wrapper exits %d", c.cmd, c.code, got)
		}
	}
}

func TestHerdrCoreTab(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	t.Setenv("LOG", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HERDR_ENV", "")
	t.Setenv("HC_TERMINAL_ID", "t7")
	t.Setenv("SSH_AUTH_SOCK", "")

	script(t, dir, "hc", `case $1 in
get) echo '{"labels":{"herdr.space":"sp12"}}';;
run) printf '%s\n' "$@" >>"$LOG";;
esac`)
	if !HerdrTabs() {
		t.Fatal("a core terminal in a space can show tabs")
	}
	for range 2 {
		if err := HerdrTab("oak", []string{"definitely-not-installed", "oak"}); err != nil {
			t.Fatal(err)
		}
	}
	out, _ := os.ReadFile(log)
	if !strings.Contains(string(out), "--label=herdr.space=sp12\n") || !strings.HasSuffix(string(out), "\nsh\noak\ndefinitely-not-installed\noak\n") {
		t.Errorf("hc got:\n%s", out)
	}
	tabs := regexp.MustCompile(`(?m)^--label=herdr\.tab=(tb[0-9a-f]{32})$`).FindAllString(string(out), -1)
	if len(tabs) != 2 || tabs[0] == tabs[1] {
		t.Errorf("each tab needs its own id: %q", tabs)
	}

	script(t, dir, "hc", `case $1 in
get) echo '{"labels":{"herdr.space":"sp12"}}';;
run) echo '{"error":{"kind":"spawn_failed","message":"no such program"}}' >&2; exit 1;;
esac`)
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err == nil || err.Error() != "no such program" {
		t.Errorf("hc's message is the error: %v", err)
	}

	script(t, dir, "hc", `echo '{"labels":{}}'`)
	if HerdrTabs() || HerdrTab("oak", []string{"ssh", "oak"}) == nil {
		t.Error("a core terminal in no space has nowhere to show a tab")
	}
}

func TestHerdrTUITab(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	t.Setenv("LOG", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_WORKSPACE_ID", "w2")
	script(t, dir, "herdr", `echo "$*" >>"$LOG"
case "$1 $2" in
"tab create") echo '{"result":{"root_pane":{"pane_id":"p9"}}}';;
"pane process-info") echo '{"result":{"process_info":{"foreground_processes":[{"name":"bash"}]}}}';;
esac`)
	if err := HerdrTab("oak", []string{"ssh", "-F", "/my configs/ssh", "oak"}); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if !strings.HasPrefix(lines[0], "tab create --label oak --focus --workspace w2 --cwd ") ||
		lines[len(lines)-1] != "pane run p9 ssh -F '/my configs/ssh' oak" {
		t.Errorf("herdr got:\n%s", out)
	}
}

func TestCommandLine(t *testing.T) {
	argv := []string{"ssh", "-F", `C:\it's here\c`, "oak"}
	for shell, want := range map[string]string{
		"bash": `ssh -F 'C:\it'\''s here\c' oak`,
		"fish": `ssh -F 'C:\\it\'s here\\c' oak`,
		"pwsh": `ssh -F 'C:\it''s here\c' oak`,
		"cmd":  `ssh -F "C:\it's here\c" oak`,
	} {
		if got := commandLine(shell, argv); got != want {
			t.Errorf("%s: %s, want %s", shell, got, want)
		}
	}
	if got := commandLine("pwsh", []string{`C:\my tools\x.exe`, "$a"}); got != `& 'C:\my tools\x.exe' '$a'` {
		t.Errorf("pwsh command: %s", got)
	}
}

func needsSh(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
}

// script writes a shell script named name to dir.
func script(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}
