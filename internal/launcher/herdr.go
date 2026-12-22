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
// opened with `hc attach`, say) has nowhere to show a tab. The error says
// core couldn't be asked, which is not the same as being in no space.
func HerdrTabs() (bool, error) {
	if inHerdrTUI() {
		return true, nil
	}
	if !inHerdrCore() {
		return false, nil
	}
	space, err := herdrSpace()
	return space != "", err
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
	space, err := herdrSpace()
	if err != nil {
		return err
	}
	if space == "" {
		return errors.New("this terminal isn't in a herdr space")
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	_, err = herdrRun("hc", hcTabArgs(runtime.GOOS, name, space, "tb"+hex.EncodeToString(id), os.Getenv("SSH_AUTH_SOCK"), resolve(argv))...)
	if err == nil && runtime.GOOS == "windows" {
		removeEnded()
	}
	return err
}

// herdrSpace is the space the Herdr app shows qissh's core terminal in, or
// "". It is read each time because the tab may have been moved.
func herdrSpace() (string, error) {
	out, err := herdrRun("hc", "get", os.Getenv("HC_TERMINAL_ID"), "--json")
	if err != nil {
		return "", err
	}
	var t struct {
		Labels map[string]string `json:"labels"`
	}
	if json.Unmarshal(out, &t) != nil {
		return "", fmt.Errorf("unexpected hc output: %s", strings.TrimSpace(string(out)))
	}
	return t.Labels["herdr.space"], nil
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
// kept, and `hc read` still shows the error. Its label lets removeEnded
// drop the records of sessions that ended well.
func hcTabArgs(goos, name, space, tab, agentSock string, argv []string) []string {
	args := []string{"run", "--json", "--bg", "--no-parent", "--no-notify",
		"--label=herdr.space=" + space, "--label=herdr.tab=" + tab}
	if goos == "windows" {
		kind := "tool"
		if isSSH(argv[0]) {
			kind = "ssh"
		}
		return append(append(args, "--label="+tabLabel+"="+kind, "--"), argv...)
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

// tabLabel marks the terminals qissh opens in herdr-core on Windows.
const tabLabel = "qissh.tab"

func isSSH(command string) bool {
	base := strings.ToLower(command[strings.LastIndexAny(command, `/\`)+1:])
	return strings.TrimSuffix(base, ".exe") == "ssh"
}

// removeEnded drops the records of qissh's own terminals that ended without
// an error to read, by holdScript's rule. Nothing watches a session end, as
// it can outlive qissh, so this runs when the next one opens. Failing to
// tidy up is no reason to report the new tab as failed.
func removeEnded() {
	for _, kind := range []string{"ssh", "tool"} {
		out, err := herdrRun("hc", "ls", "--all", "--json", "--label="+tabLabel+"="+kind)
		if err != nil {
			continue
		}
		var list struct {
			Terminals []struct {
				Address  string `json:"address"`
				State    string `json:"state"`
				ExitCode *int   `json:"exit_code"`
			} `json:"terminals"`
		}
		if json.Unmarshal(out, &list) != nil {
			continue
		}
		for _, t := range list.Terminals {
			if t.State != "finished" || t.ExitCode == nil {
				continue
			}
			code := *t.ExitCode
			if code == 0 || code == 130 || kind == "ssh" && code != 255 {
				_, _ = herdrRun("hc", "rm", t.Address)
			}
		}
	}
}

// herdrTUITab opens a tab in the herdr TUI and types argv into its shell,
// which stays open when the command ends. If the command can't be typed the
// tab is closed again.
func herdrTUITab(name string, argv []string) error {
	args := []string{"tab", "create", "--label", name, "--focus"}
	if ws := tuiWorkspace(); ws != "" {
		args = append(args, "--workspace", ws)
	}
	if dir, err := os.Getwd(); err == nil {
		args = append(args, "--cwd", dir)
	}
	out, err := herdrRun("herdr", args...)
	if err != nil {
		return err
	}
	var resp struct {
		Result struct {
			Tab struct {
				TabID string `json:"tab_id"`
			} `json:"tab"`
			RootPane struct {
				PaneID string `json:"pane_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &resp) != nil || resp.Result.RootPane.PaneID == "" {
		return fmt.Errorf("unexpected herdr output: %s", strings.TrimSpace(string(out)))
	}
	pane := resp.Result.RootPane.PaneID
	shell, err := waitForShell(pane)
	if err == nil {
		_, err = herdrRun("herdr", "pane", "run", pane, commandLine(shell, argv))
	}
	if err != nil && resp.Result.Tab.TabID != "" {
		_, _ = herdrRun("herdr", "tab", "close", resp.Result.Tab.TabID)
	}
	return err
}

// tuiWorkspace is the workspace qissh's pane is in now. HERDR_WORKSPACE_ID
// is the one it started in, which is wrong once the pane has been moved.
func tuiWorkspace() string {
	var resp struct {
		Result struct {
			Pane struct {
				WorkspaceID string `json:"workspace_id"`
			} `json:"pane"`
		} `json:"result"`
	}
	out, err := herdrRun("herdr", "pane", "current", "--current")
	if err == nil && json.Unmarshal(out, &resp) == nil && resp.Result.Pane.WorkspaceID != "" {
		return resp.Result.Pane.WorkspaceID
	}
	return os.Getenv("HERDR_WORKSPACE_ID")
}

// How long waitForShell waits; tests shorten these.
var (
	shellTimeout = 15 * time.Second
	shellPoll    = 100 * time.Millisecond
	shellQuiet   = 500 * time.Millisecond
)

// waitForShell waits until the shell in a new TUI pane is at its prompt and
// returns its name. Before that, a startup file that reads input would
// swallow the command, and herdr reports a pane's shell as there from the
// start.
//
// bash, zsh and fish switch the terminal to raw input while they read a
// command line, which a startup file asking a question doesn't. For shells
// that don't, and on Windows, a screen that has stopped changing has to do.
func waitForShell(pane string) (string, error) {
	deadline := time.Now().Add(shellTimeout)
	var screen string
	var since time.Time
	for {
		shell, pid := paneShell(pane)
		raw, known := rawInput(pid)
		if raw {
			return shell, nil
		}
		editsLines := known && (shell == "bash" || shell == "zsh" || shell == "fish")
		if !editsLines {
			out, err := herdrRun("herdr", "pane", "read", pane, "--source", "visible")
			now := strings.TrimSpace(string(out))
			if err != nil || now != screen {
				screen, since = now, time.Now()
			} else if screen != "" && time.Since(since) >= shellQuiet {
				return shell, nil
			}
		}
		if time.Now().After(deadline) {
			if editsLines {
				return "", fmt.Errorf("%s had no prompt after %v; is its startup file asking something?", shell, shellTimeout)
			}
			return shell, nil
		}
		time.Sleep(shellPoll)
	}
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
// platform's usual one if herdr can't say. pid is the process the pane was
// started with, or 0.
func paneShell(pane string) (name string, pid int) {
	var resp struct {
		Result struct {
			ProcessInfo struct {
				ShellPID  int `json:"shell_pid"`
				Processes []struct {
					Name string `json:"name"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	out, err := herdrRun("herdr", "pane", "process-info", "--pane", pane)
	if err == nil && json.Unmarshal(out, &resp) == nil {
		info := resp.Result.ProcessInfo
		pid = info.ShellPID
		if len(info.Processes) > 0 && info.Processes[0].Name != "" {
			return strings.TrimSuffix(strings.ToLower(info.Processes[0].Name), ".exe"), pid
		}
	}
	if runtime.GOOS == "windows" {
		return "pwsh", pid
	}
	return "sh", pid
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

var psQuotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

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
		// PowerShell takes the curly quotes for ' too, and any of them ends
		// the string unless doubled.
		return "'" + psQuotes.Replace(w) + "'"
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
