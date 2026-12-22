//go:build unix

package launcher

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/termios"
	"golang.org/x/sys/unix"
)

// rawInput reports whether the terminal of process pid hands over keys as
// they are typed rather than line by line. known is false if that can't be
// read. Tests replace it.
var rawInput = func(pid int) (raw, known bool) {
	if pid <= 0 {
		return false, false
	}
	out, err := exec.Command("ps", "-o", "tty=", "-p", strconv.Itoa(pid)).Output()
	name := strings.TrimSpace(string(out))
	if err != nil || name == "" || strings.HasPrefix(name, "?") {
		return false, false
	}
	tty, err := os.OpenFile("/dev/"+name, os.O_RDONLY|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, false
	}
	defer tty.Close()
	t, err := termios.GetTermios(int(tty.Fd()))
	if err != nil {
		return false, false
	}
	return t.Lflag&unix.ICANON == 0, true
}
