package launcher

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// herdr comes in two kinds, and a terminal belongs to at most one of them:
//
//   - the herdr TUI, whose panes have HERDR_ENV=1 and which the herdr
//     command controls;
//   - herdr-core, whose terminals have HC_TERMINAL_ID and which the hc
//     command controls. The Herdr app shows a core terminal as a tab when
//     its labels name a space.

// InHerdr reports whether qissh is running inside herdr: a pane of the
// herdr TUI, or a herdr-core terminal.
func InHerdr() bool { return inHerdrTUI() || inHerdrCore() }

func inHerdrTUI() bool  { return os.Getenv("HERDR_ENV") == "1" }
func inHerdrCore() bool { return !inHerdrTUI() && os.Getenv("HC_TERMINAL_ID") != "" }

// HerdrTabs reports whether herdr can show a new tab beside qissh. Unlike
// InHerdr it asks herdr-core, as a core terminal that is in no space (one
// opened with `hc attach`, say) has nowhere to show a tab.
func HerdrTabs() bool {
	if inHerdrTUI() {
		return true
	}
	return inHerdrCore() && herdrSpace() != ""
}

// HerdrSwitches reports whether herdr switches to a tab qissh opens. The
// Herdr app doesn't: which tab is selected is private to each screen, and
// herdr-core has no call to change it.
func HerdrSwitches() bool { return inHerdrTUI() }

// HerdrTab opens a new tab named name in qissh's herdr space, running argv.
// It returns once the tab is open.
func HerdrTab(name string, argv []string) error {
	if inHerdrTUI() {
		return herdrTUITab(name, argv)
	}
	space := herdrSpace()
	if space == "" {
		return errors.New("this terminal isn't in a herdr space")
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	_, err := herdrRun("hc", hcTabArgs(runtime.GOOS, name, space, "tb"+hex.EncodeToString(id), os.Getenv("SSH_AUTH_SOCK"), resolve(argv))...)
	return err
}

// herdrSpace is the space the Herdr app shows qissh's core terminal in, or
// "". It is read each time because the tab may have been moved.
func herdrSpace() string {
	out, err := herdrRun("hc", "get", os.Getenv("HC_TERMINAL_ID"), "--json")
	if err != nil {
		return ""
	}
	var t struct {
		Labels map[string]string `json:"labels"`
	}
	if json.Unmarshal(out, &t) != nil {
		return ""
	}
	return t.Labels["herdr.space"]
}

// holdScript runs the command in $2... and, if it failed, waits for enter so
// the error can be read before the tab closes. ssh exits with the remote
// command's status, so for ssh only 255 (ssh's own failure) counts. $1 is
// the tab's name: the Herdr app names a tab after the program running in it
// and looks past `sh -c '..."$@"...' sh` to the word after, which is $1.
//
// The trap keeps sh alive when ctrl+c ends the command; herdr-core replaces
// a terminal killed by a signal with a new shell.
const holdScript = `name=$1; shift
trap : INT
"$@"
code=$?
case $1 in ssh|*/ssh) fail=255;; *) fail=$code;; esac
if [ "$code" -ne 0 ] && [ "$code" -ne 130 ] && [ "$code" -eq "$fail" ]; then
  printf '\r\n[%s ended with status %s. Press enter to close.]\r\n' "$name" "$code"
  read -r _
fi
exit "$code"`

// hcTabArgs are hc's arguments to run argv in a tab of space.
//
// The terminal has no parent, so it outlives qissh and nothing about it is
// typed into qissh's terminal. --rm drops its record when it ends. Windows
// has no sh to hold a failed command's tab open, so there the record is
// kept, and `hc read` still shows the error.
func hcTabArgs(goos, name, space, tab, agentSock string, argv []string) []string {
	args := []string{"run", "--json", "--bg", "--no-parent", "--no-notify",
		"--label=herdr.space=" + space, "--label=herdr.tab=" + tab}
	if goos == "windows" {
		return append(append(args, "--"), argv...)
	}
	script := holdScript
	args = append(args, "--rm", "--", "/bin/sh", "-c")
	if agentSock != "" {
		// Core starts programs with its own environment, not qissh's, and
		// without the same agent ssh would ask for passwords.
		script = "export SSH_AUTH_SOCK=" + shellQuote("sh", agentSock) + "\n" + script
	}
	return append(append(args, script, "sh", name), argv...)
}

// herdrTUITab opens a tab in the herdr TUI and types argv into its shell,
// which stays open when the command ends.
func herdrTUITab(name string, argv []string) error {
	args := []string{"tab", "create", "--label", name, "--focus"}
	if ws := os.Getenv("HERDR_WORKSPACE_ID"); ws != "" {
		args = append(args, "--workspace", ws)
	}
	if dir, err := os.Getwd(); err == nil {
		args = append(args, "--cwd", dir)
	}
	out, err := herdrRun("herdr", args...)
	if err != nil {
		return err
	}
	var tab struct {
		Result struct {
			RootPane struct {
				PaneID string `json:"pane_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &tab) != nil || tab.Result.RootPane.PaneID == "" {
		return fmt.Errorf("unexpected herdr output: %s", strings.TrimSpace(string(out)))
	}
	id := tab.Result.RootPane.PaneID
	_, err = herdrRun("herdr", "pane", "run", id, commandLine(paneShell(id), argv))
	return err
}

// herdrRun runs herdr or hc and returns what it printed. Both report
// failures as JSON on stderr, which becomes the error.
func herdrRun(command string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var resp struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(stderr.Bytes(), &resp) == nil && resp.Error.Message != "" {
			return nil, errors.New(resp.Error.Message)
		}
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return nil, errors.New(line)
		}
		return nil, err
	}
	return out, nil
}

// paneShell names the shell running in a TUI pane (bash, pwsh), or the
// platform's usual one if herdr can't say.
func paneShell(pane string) string {
	var resp struct {
		Result struct {
			ProcessInfo struct {
				Processes []struct {
					Name string `json:"name"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	out, err := herdrRun("herdr", "pane", "process-info", "--pane", pane)
	if err == nil && json.Unmarshal(out, &resp) == nil && len(resp.Result.ProcessInfo.Processes) > 0 {
		if name := strings.ToLower(resp.Result.ProcessInfo.Processes[0].Name); name != "" {
			return strings.TrimSuffix(name, ".exe")
		}
	}
	if runtime.GOOS == "windows" {
		return "pwsh"
	}
	return "sh"
}

// commandLine is argv as a line to type into shell. It keeps the bare
// command name, which the shell finds on PATH.
func commandLine(shell string, argv []string) string {
	words := make([]string, len(argv))
	for i, w := range argv {
		words[i] = shellQuote(shell, w)
	}
	line := strings.Join(words, " ")
	// PowerShell treats a quoted first word as a string, not a command.
	if (shell == "pwsh" || shell == "powershell") && strings.HasPrefix(line, "'") {
		line = "& " + line
	}
	return line
}

// shellQuote quotes w for shell when it has anything beyond plain path and
// word characters.
func shellQuote(shell, w string) string {
	plain := func(extra string) bool {
		return w != "" && !strings.ContainsFunc(w, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(extra, r))
		})
	}
	switch shell {
	case "pwsh", "powershell":
		if plain(`-_./\:=+`) {
			return w
		}
		return "'" + strings.ReplaceAll(w, "'", "''") + "'"
	case "cmd":
		if plain(`-_./\:=+,@`) {
			return w
		}
		return `"` + w + `"`
	case "fish":
		// Unlike POSIX shells, fish reads \\ and \' inside single quotes.
		if plain("-_./:=+,@%") {
			return w
		}
		return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(w) + "'"
	}
	if plain("-_./:=+,@%") {
		return w
	}
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}
