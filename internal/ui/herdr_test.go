package ui

import (
	"reflect"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/bferg314/qissh/internal/config"
)

// fakeHerdr puts qissh in herdr and records the tabs it opens.
func fakeHerdr(t *testing.T) *[]string {
	t.Helper()
	tabs := &[]string{}
	oldTabs, oldTab := herdrTabs, herdrTab
	herdrTabs = func() bool { return true }
	herdrTab = func(name string, argv []string) error {
		*tabs = append(*tabs, name+": "+strings.Join(argv, " "))
		return nil
	}
	t.Cleanup(func() { herdrTabs, herdrTab = oldTabs, oldTab })
	return tabs
}

// runAll runs cmd and the commands inside batches and sequences, skipping
// the toast's timer.
func runAll(cmd tea.Cmd) {
	if cmd == nil || strings.Contains(runtime.FuncForPC(reflect.ValueOf(cmd).Pointer()).Name(), ".Tick") {
		return
	}
	msg := reflect.ValueOf(cmd())
	if !msg.IsValid() || msg.Kind() != reflect.Slice {
		return
	}
	for i := range msg.Len() {
		if c, ok := msg.Index(i).Interface().(tea.Cmd); ok {
			runAll(c)
		}
	}
}

func TestHerdrOpensTabs(t *testing.T) {
	tabs := fakeHerdr(t)
	for _, mode := range []string{config.ConnectAuto, config.ConnectHerdr} {
		*tabs = nil
		e := newTestApp(t, 120, 30)
		a := e.a
		a.cfg.ConnectMode = mode
		runAll(a.connect("elm", "oak2"))
		want := []string{"elm: ssh -F " + e.sshPath + " elm", "oak2: ssh -F " + e.sshPath + " oak2"}
		if !reflect.DeepEqual(*tabs, want) {
			t.Errorf("%s: opened %q, want %q", mode, *tabs, want)
		}
		if len(a.Outcome().Argv) != 0 || !strings.Contains(a.toast.text, "2 hosts in new tabs") {
			t.Errorf("%s: qissh stays open: %+v %q", mode, a.Outcome(), a.toast.text)
		}
		if e.hist.Get("elm") == nil || e.hist.Get("oak2") == nil {
			t.Errorf("%s: connections not recorded", mode)
		}
	}
}

func TestZellijBeforeHerdr(t *testing.T) {
	fakeHerdr(t)
	a := newTestApp(t, 120, 30).a
	a.cfg.ConnectMode = config.ConnectAuto
	if got := a.connectMode(); got != config.ConnectHerdr {
		t.Errorf("in herdr: %s", got)
	}
	t.Setenv("ZELLIJ", "0")
	if got := a.connectMode(); got != config.ConnectZellij {
		t.Errorf("in zellij in herdr: %s", got)
	}
}

func TestHerdrModeOutsideHerdr(t *testing.T) {
	a := newTestApp(t, 120, 30).a
	a.cfg.ConnectMode = config.ConnectHerdr
	press(a, "enter")
	if len(a.Outcome().Argv) != 0 || !strings.Contains(a.toast.text, "isn't running in a herdr space") {
		t.Fatalf("%+v %q", a.Outcome(), a.toast.text)
	}
	press(a, "4")
	if s := screen(a); !strings.Contains(s, "not in herdr now") {
		t.Errorf("settings should warn:\n%s", s)
	}
}

func TestHerdrToolTab(t *testing.T) {
	tabs := fakeHerdr(t)
	a := newTestApp(t, 120, 30).a
	available = func(string) bool { return true }
	tool := config.Tool{Name: "SFTP", Cmd: "sftp", Args: []string{"{alias}"}, Mode: config.ModeTerminal}
	runAll(a.launch(tool, "elm"))
	if want := []string{"elm · SFTP: sftp elm"}; !reflect.DeepEqual(*tabs, want) {
		t.Errorf("opened %q, want %q", *tabs, want)
	}
	*tabs = nil
	tool.InPlace = true
	if a.launch(tool, "elm") == nil || len(*tabs) != 0 {
		t.Errorf("in_place keeps it here: %q", *tabs)
	}
}
