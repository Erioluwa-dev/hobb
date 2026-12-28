package platform

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// StdinIsTerminal reports whether a person can answer a prompt on stdin: a
// real console, or the pipe Git Bash (mintty) uses in place of one.
func StdinIsTerminal() bool {
	// NUL is also a character device, but reading it gives EOF, which the
	// prompt treats as "no".
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		return true
	}
	h := windows.Handle(os.Stdin.Fd())
	if t, err := windows.GetFileType(h); err != nil || t != windows.FILE_TYPE_PIPE {
		return false
	}
	// FILE_NAME_INFO: a uint32 byte length, then the name in UTF-16.
	var buf [2 + windows.MAX_PATH]uint16
	err := windows.GetFileInformationByHandleEx(h, windows.FileNameInfo,
		(*byte)(unsafe.Pointer(&buf[0])), uint32(len(buf)*2))
	if err != nil {
		return false
	}
	n := min(int(*(*uint32)(unsafe.Pointer(&buf[0])))/2, windows.MAX_PATH)
	return isMsysPty(windows.UTF16ToString(buf[2 : 2+n]))
}

// isMsysPty matches the pipe names msys2 and cygwin give a terminal's stdin,
// such as `\msys-1888ae32e00d56aa-pty0-from-master`. An ordinary pipe (`|`,
// a subprocess, an agent's shell) has a different name and is not a person.
func isMsysPty(name string) bool {
	parts := strings.Split(name, "-")
	if len(parts) < 5 {
		return false
	}
	if parts[0] != `\msys` && parts[0] != `\cygwin` {
		return false
	}
	return strings.HasPrefix(parts[2], "pty") && parts[len(parts)-1] == "master" &&
		(parts[len(parts)-2] == "from" || parts[len(parts)-2] == "to")
}
