package ui

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"

	"github.com/bferg314/qissh/internal/config"
	"github.com/bferg314/qissh/internal/launcher"
	"github.com/bferg314/qissh/internal/sshconfig"
)

// SSHArgv is the command that connects to alias: plain `ssh alias`, plus
// -F when qissh is pointed at another config file.
func SSHArgv(cfg *config.Config, alias string) []string {
	var args []string
	if cfg.CustomSSHConfig() {
		args = append(args, "-F", cfg.SSHConfigPath())
	}
	return append(append([]string{"ssh"}, args...), alias)
}

// connectMode is where sessions open now: auto picks zellij, then Windows
// Terminal, then herdr, then this terminal. The error is why auto couldn't
// tell whether herdr can show a tab; the mode is then this terminal.
func (a *App) connectMode() (string, error) {
	if a.cfg.ConnectMode != config.ConnectAuto {
		return a.cfg.ConnectMode, nil
	}
	switch {
	case launcher.InZellij():
		return config.ConnectZellij, nil
	case launcher.InWindowsTerminal():
		return config.ConnectWT, nil
	}
	ok, err := herdrTabs()
	if ok {
		return config.ConnectHerdr, nil
	}
	return config.ConnectInPlace, err
}

// connect opens a session to each alias.
func (a *App) connect(aliases ...string) tea.Cmd {
	if len(aliases) == 0 {
		return nil
	}
	mode, herdrErr := a.connectMode()
	switch mode {
	case config.ConnectZellij:
		if !launcher.InZellij() {
			return a.notify(2, "connect_mode is zellij, but qissh isn't running inside zellij")
		}
	case config.ConnectWT:
		if !launcher.InWindowsTerminal() {
			return a.notify(2, "connect_mode is wt, but qissh isn't running inside Windows Terminal")
		}
	case config.ConnectHerdr:
		if a.cfg.ConnectMode == config.ConnectAuto {
			break // auto has just checked
		}
		if ok, err := herdrTabs(); err != nil {
			return a.notify(2, "Can't open a herdr tab: %v", err)
		} else if !ok {
			return a.notify(2, "connect_mode is herdr, but qissh isn't running in a herdr space")
		}
	default:
		if len(aliases) > 1 && herdrErr != nil {
			return a.notify(2, "Can't open herdr tabs: %v", herdrErr)
		}
		if len(aliases) > 1 {
			return a.notify(2, "Opening several hosts at once needs zellij, Windows Terminal or herdr tabs")
		}
	}

	for _, alias := range aliases {
		_ = a.hist.Record(alias)
	}
	a.hosts.clearSelection()

	switch mode {
	case config.ConnectHerdr:
		var cmds []tea.Cmd
		for _, alias := range aliases {
			argv := SSHArgv(a.cfg, alias)
			cmds = append(cmds, func() tea.Msg {
				return tabOpenedMsg{alias: alias, err: herdrTab(alias, argv)}
			})
		}
		a.refresh()
		what := aliases[0] + " in a new tab"
		if len(aliases) > 1 {
			what = fmt.Sprintf("%d hosts in new tabs", len(aliases))
		}
		// One after another, so the tabs are in the order of the list.
		return tea.Batch(tea.Sequence(cmds...), a.notifyHerdr(what))
	case config.ConnectZellij, config.ConnectWT:
		var cmds []tea.Cmd
		for _, alias := range aliases {
			argv := SSHArgv(a.cfg, alias)
			var cmd *exec.Cmd
			if mode == config.ConnectZellij {
				cmd = launcher.ZellijTab(alias, argv)
			} else {
				cmd = launcher.WTTab(alias, argv)
			}
			cmds = append(cmds, func() tea.Msg {
				out, err := cmd.CombinedOutput()
				if err != nil {
					if line := firstLine(string(out)); line != "" {
						return tabOpenedMsg{alias: alias, err: errorString(line)}
					}
				}
				return tabOpenedMsg{alias: alias, err: err}
			})
		}
		a.refresh()
		if len(aliases) == 1 {
			cmds = append(cmds, a.notify(1, "Opened %s in a new tab", aliases[0]))
		} else {
			cmds = append(cmds, a.notify(1, "Opened %d hosts in new tabs", len(aliases)))
		}
		return tea.Batch(cmds...)
	}

	argv := SSHArgv(a.cfg, aliases[0])
	// When herdr didn't answer, the session was meant for a tab with qissh
	// still open beside it, so qissh at least comes back afterwards.
	if (a.cfg.StayOpen || herdrErr != nil) && mode == config.ConnectInPlace {
		a.refresh()
		alias := aliases[0]
		return tea.ExecProcess(exec.Command(argv[0], argv[1:]...), func(err error) tea.Msg {
			return sessionEndMsg{alias: alias, err: err, herdrErr: herdrErr}
		})
	}
	// Quit first and let main run ssh, so the session gets a clean terminal
	// rather than one qissh is about to redraw.
	a.outcome = Outcome{Argv: argv, ViaShell: mode == config.ConnectShell && a.cmdFile != ""}
	return tea.Quit
}

// notifyHerdr says what was opened, and that it's up to you to go there
// when herdr won't switch to it.
func (a *App) notifyHerdr(what string) tea.Cmd {
	if launcher.HerdrSwitches() {
		return a.notify(1, "Opened %s", what)
	}
	return a.notify(1, "Opened %s · herdr stays on this one", what)
}

// launch runs tool t for alias.
func (a *App) launch(t config.Tool, alias string) tea.Cmd {
	if !available(t.Cmd) {
		return a.notify(2, "%s: %q not found on PATH", t.Name, t.Cmd)
	}
	v := launcher.Vars{Alias: alias}
	if res := a.res(alias); res != nil && res.Err == nil {
		v.HostName, v.User, v.Port = res.HostName, res.User, res.Port
	}
	cmd := launcher.Command(t, v)
	if t.Mode == config.ModeTerminal {
		if launcher.InZellij() && !t.InPlace {
			tab := launcher.ZellijTab(alias+" · "+t.Name, cmd.Args)
			return tea.Batch(func() tea.Msg {
				out, err := tab.CombinedOutput()
				if err != nil && firstLine(string(out)) != "" {
					err = errorString(firstLine(string(out)))
				}
				return toolExitMsg{name: t.Name, err: err}
			}, a.notify(1, "Opened %s for %s in a new tab", t.Name, alias))
		}
		if !t.InPlace && !launcher.InZellij() {
			// If herdr doesn't answer the tool runs here, and qissh comes back.
			if ok, _ := herdrTabs(); ok {
				return tea.Batch(func() tea.Msg {
					return tabOpenedMsg{alias: alias + " · " + t.Name, err: herdrTab(alias+" · "+t.Name, cmd.Args)}
				}, a.notifyHerdr(t.Name+" for "+alias+" in a new tab"))
			}
		}
		return tea.ExecProcess(cmd, func(err error) tea.Msg { return toolExitMsg{name: t.Name, err: err} })
	}
	if err := launcher.Detach(cmd); err != nil {
		return a.notify(2, "%s: %v", t.Name, err)
	}
	return a.notify(1, "Opened %s in %s", alias, t.Name)
}

// edit opens the file defining loc in the editor, at its line. The config
// is reloaded when a terminal editor exits; the file watcher catches
// changes made in a detached one.
func (a *App) edit(loc sshconfig.Location) tea.Cmd {
	return a.editFile(loc.File.Path, loc.LineNo())
}

func (a *App) editFile(path string, line int) tea.Cmd {
	t := launcher.Editor(path, line)
	cmd := exec.Command(t.Cmd, t.Args...)
	if t.Mode == config.ModeTerminal {
		return tea.ExecProcess(cmd, func(err error) tea.Msg { return editorExitMsg{err: err} })
	}
	if err := launcher.Detach(cmd); err != nil {
		return a.notify(2, "%s: %v", t.Name, err)
	}
	return a.notify(1, "Opened %s in %s", config.TildePath(path), t.Name)
}

// editCurrent opens the row under the cursor in the editor, or the main
// config when the list is empty (to add the first host).
func (a *App) editCurrent() tea.Cmd {
	r := a.hosts.current()
	switch {
	case r == nil:
		return a.editFile(a.ssh.Path, 1)
	case r.rule != nil:
		return a.edit(r.rule.Location)
	}
	return a.edit(r.host.Location)
}

// Tests replace these, so they don't open tabs in the herdr they run in.
var (
	herdrTabs = launcher.HerdrTabs
	herdrTab  = launcher.HerdrTab
)

// writeClipboard writes the local clipboard; tests replace it.
var writeClipboard = clipboard.WriteAll

// available reports whether a command is on PATH, and localUser is who
// you are on this machine (whom ssh logs in as when a host sets no User).
// Tests replace both so they don't depend on the machine they run on.
var (
	available = config.Available
	localUser = func() string {
		u, err := user.Current()
		if err != nil {
			return ""
		}
		name := u.Username
		if i := strings.LastIndexAny(name, `\/`); i >= 0 {
			name = name[i+1:] // Windows: DOMAIN\user
		}
		return name
	}
)

// copyText puts s on the clipboard: through the terminal (OSC 52, which
// reaches your own machine even over SSH) and, when not over SSH, the
// local clipboard as well, for terminals that ignore OSC 52.
func (a *App) copyText(what, s string) tea.Cmd {
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		_ = writeClipboard(s)
	}
	return tea.Batch(tea.SetClipboard(s), a.notify(1, "Copied %s", what))
}

// copyCurrent offers what can be copied from the host under the cursor.
func (a *App) copyCurrent() tea.Cmd {
	h := a.hosts.currentHost()
	if h == nil {
		return nil
	}
	p := &actionPopup{title: "Copy from " + h.Alias}
	add := func(key, label, value string) {
		if value != "" {
			p.actions = append(p.actions, popupAction{key: key, label: label, note: shorten(value, 48),
				run: func() tea.Cmd { return a.copyText(label, value) }})
		}
	}
	add("c", "ssh command", joinArgs(SSHArgv(a.cfg, h.Alias)))
	add("a", "alias", h.Alias)
	if res := a.res(h.Alias); res != nil && res.Err == nil {
		add("h", "hostname", res.HostName)
		if res.User != "" {
			add("u", "user@hostname", res.User+"@"+res.HostName)
		}
	}
	add("b", "config block", blockText(h.Location))
	a.popup = p
	return nil
}

// blockText is the block as written in the file.
func blockText(loc sshconfig.Location) string {
	var s string
	for _, l := range loc.Lines() {
		s += l.Text + "\n"
	}
	return s
}

type errorString string

func (e errorString) Error() string { return string(e) }
