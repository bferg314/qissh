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
	"time"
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
	if !slices.Equal(got[len(got)-6:], append([]string{"--label=qissh.tab=ssh", "--"}, argv...)) || slices.Contains(got, "--rm") {
		t.Errorf("windows: %q", got)
	}
	for cmd, want := range map[string]string{`C:\Windows\OpenSSH\SSH.EXE`: "ssh", `C:\bin\sftp.exe`: "tool"} {
		if got := hcTabArgs("windows", "oak", "sp1", "tb1", "", []string{cmd, "oak"}); !slices.Contains(got, "--label=qissh.tab="+want) {
			t.Errorf("%s: %q", cmd, got)
		}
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
	if ok, err := HerdrTabs(); !ok || err != nil {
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
	if ok, err := HerdrTabs(); ok || err != nil || HerdrTab("oak", []string{"ssh", "oak"}) == nil {
		t.Error("a core terminal in no space has nowhere to show a tab")
	}

	script(t, dir, "hc", `echo '{"error":{"message":"core is busy"}}' >&2; exit 1`)
	if ok, err := HerdrTabs(); ok || err == nil || err.Error() != "core is busy" {
		t.Errorf("a failed lookup isn't the same as no space: %v %v", ok, err)
	}
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err == nil || err.Error() != "core is busy" {
		t.Errorf("the lookup's error is the error: %v", err)
	}
}

// Only sessions that ended well go; live ones and errors to read stay.
func TestRemoveEnded(t *testing.T) {
	needsSh(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	t.Setenv("LOG", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script(t, dir, "hc", `case "$*" in
"ls --all --json --label=qissh.tab=ssh") echo '{"terminals":[
	{"address":"s0","state":"finished","exit_code":0},
	{"address":"s1","state":"finished","exit_code":1},
	{"address":"s255","state":"finished","exit_code":255},
	{"address":"skilled","state":"finished"},
	{"address":"slive","state":"live"}]}';;
"ls --all --json --label=qissh.tab=tool") echo '{"terminals":[
	{"address":"t0","state":"finished","exit_code":0},
	{"address":"t1","state":"finished","exit_code":1},
	{"address":"t130","state":"finished","exit_code":130}]}';;
rm*) echo "$2" >>"$LOG";;
*) echo "unexpected: $*" >>"$LOG";;
esac`)
	removeEnded()
	out, _ := os.ReadFile(log)
	if got := strings.Fields(string(out)); !slices.Equal(got, []string{"s0", "s1", "t0", "t130"}) {
		t.Errorf("removed %q", got)
	}
}

// fakeTUI puts qissh in a herdr TUI whose herdr command logs its arguments
// and answers from cases, which come before the usual answers. It returns
// a function that reads the log.
func fakeTUI(t *testing.T, cases string) func() []string {
	t.Helper()
	needsSh(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	t.Setenv("LOG", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_WORKSPACE_ID", "w2")
	script(t, dir, "herdr", `echo "$*" >>"$LOG"
case "$1 $2" in
`+cases+`
"tab create") echo '{"result":{"tab":{"tab_id":"w2:t5"},"root_pane":{"pane_id":"p9"}}}';;
"pane current") echo '{"result":{"pane":{"workspace_id":"w2"}}}';;
"pane process-info") echo '{"result":{"process_info":{"shell_pid":42,"foreground_processes":[{"name":"bash"}]}}}';;
"pane read") echo '$ ';;
esac`)
	oldRaw, oldTimeout, oldPoll, oldQuiet := rawInput, shellTimeout, shellPoll, shellQuiet
	rawInput = func(int) (bool, bool) { return true, true }
	shellTimeout, shellPoll, shellQuiet = 5*time.Second, time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { rawInput, shellTimeout, shellPoll, shellQuiet = oldRaw, oldTimeout, oldPoll, oldQuiet })
	return func() []string {
		out, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
}

// hasPrefix reports whether a logged command starts with prefix.
func hasPrefix(lines []string, prefix string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, prefix) })
}

func TestHerdrTUITab(t *testing.T) {
	log := fakeTUI(t, "")
	if err := HerdrTab("oak", []string{"ssh", "-F", "/my configs/ssh", "oak"}); err != nil {
		t.Fatal(err)
	}
	lines := log()
	if !hasPrefix(lines, "tab create --label oak --focus --workspace w2 --cwd ") ||
		lines[len(lines)-1] != "pane run p9 ssh -F '/my configs/ssh' oak" {
		t.Errorf("herdr got:\n%s", strings.Join(lines, "\n"))
	}
}

// HERDR_WORKSPACE_ID still names the workspace the pane started in.
func TestHerdrTUIMovedPane(t *testing.T) {
	log := fakeTUI(t, `"pane current") echo '{"result":{"pane":{"workspace_id":"w7"}}}';;`)
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err != nil {
		t.Fatal(err)
	}
	if lines := log(); !hasPrefix(lines, "tab create --label oak --focus --workspace w7 ") {
		t.Errorf("herdr got:\n%s", strings.Join(lines, "\n"))
	}
	log = fakeTUI(t, `"pane current") exit 1;;`)
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err != nil {
		t.Fatal(err)
	}
	if lines := log(); !hasPrefix(lines, "tab create --label oak --focus --workspace w2 ") {
		t.Errorf("without an answer, the starting workspace:\n%s", strings.Join(lines, "\n"))
	}
}

func TestHerdrTUIFailedLaunch(t *testing.T) {
	log := fakeTUI(t, `"pane run") echo '{"error":{"message":"pane is gone"}}' >&2; exit 1;;`)
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err == nil || err.Error() != "pane is gone" {
		t.Errorf("error: %v", err)
	}
	if lines := log(); lines[len(lines)-1] != "tab close w2:t5" {
		t.Errorf("the empty tab stays:\n%s", strings.Join(lines, "\n"))
	}
}

func TestHerdrTUIWaitsForShell(t *testing.T) {
	log := fakeTUI(t, "")
	polls := 0
	rawInput = func(pid int) (bool, bool) {
		if pid != 42 {
			t.Errorf("asked about process %d", pid)
		}
		if hasPrefix(log(), "pane run") {
			t.Error("typed before the prompt")
		}
		polls++
		return polls == 4, true
	}
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err != nil {
		t.Fatal(err)
	}
	if lines := log(); polls != 4 || lines[len(lines)-1] != "pane run p9 ssh oak" {
		t.Errorf("%d polls:\n%s", polls, strings.Join(lines, "\n"))
	}

	// A startup file that asks something would swallow the command.
	log = fakeTUI(t, "")
	rawInput = func(int) (bool, bool) { return false, true }
	shellTimeout = 50 * time.Millisecond
	if err := HerdrTab("oak", []string{"ssh", "oak"}); err == nil || !strings.Contains(err.Error(), "prompt") {
		t.Errorf("error: %v", err)
	}
	if lines := log(); hasPrefix(lines, "pane run") || lines[len(lines)-1] != "tab close w2:t5" {
		t.Errorf("herdr got:\n%s", strings.Join(lines, "\n"))
	}

	// Where the terminal can't be read (Windows), or the shell has no line
	// editor, the screen has to settle.
	for shell, known := range map[string]bool{"bash": false, "dash": true} {
		log = fakeTUI(t, `"pane process-info") echo '{"result":{"process_info":{"shell_pid":42,"foreground_processes":[{"name":"`+shell+`"}]}}}';;
"pane read") n=$(grep -c "^pane read" "$LOG"); [ "$n" -gt 3 ] && n=done; echo "$n";;`)
		rawInput = func(int) (bool, bool) { return false, known }
		if err := HerdrTab("oak", []string{"ssh", "oak"}); err != nil {
			t.Fatal(err)
		}
		reads := 0
		for _, l := range log() {
			if strings.HasPrefix(l, "pane read") {
				reads++
			}
		}
		if lines := log(); reads < 5 || lines[len(lines)-1] != "pane run p9 ssh oak" {
			t.Errorf("%s: %d reads:\n%s", shell, reads, strings.Join(lines, "\n"))
		}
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

// PowerShell reads curly single quotes as ', so each has to be doubled.
func TestPowerShellCurlyQuotes(t *testing.T) {
	for in, want := range map[string]string{
		"C:\\O\u2019Brien\\c":    "'C:\\O\u2019\u2019Brien\\c'",
		"\u2018a\u201ab\u201bc'": "'\u2018\u2018a\u201a\u201ab\u201b\u201bc''" + "'",
		"\u201ca\u201d":          "'\u201ca\u201d'", // double quotes are plain text here
	} {
		for _, shell := range []string{"pwsh", "powershell"} {
			if got := shellQuote(shell, in); got != want {
				t.Errorf("%s: %s, want %s", shell, got, want)
			}
		}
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
