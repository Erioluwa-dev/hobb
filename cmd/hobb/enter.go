package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/scope"
)

// The exit code that says the command was not started: sysexits' EX_TEMPFAIL.
const exitNoRoom = 75

func enterCmd(args []string, stderr io.Writer) int {
	return enterWith(args, stderr, int32(os.Getppid()), scope.New().Enter)
}

// enterWith runs inside an agent's tool call, in front of its command: only a
// refusal may keep that command from running.
func enterWith(args []string, stderr io.Writer, parent int32, enter func(int32, string, time.Duration) error) (code int) {
	fs := flag.NewFlagSet("enter", flag.ContinueOnError)
	fs.SetOutput(stderr)
	session := fs.String("session", "", "id of the agent session the command belongs to")
	wait := fs.Duration("wait", 0, "how long to wait for memory (default 10s, 60s with --background)")
	background := fs.Bool("background", false, "nobody is waiting for the command")
	// For the line the hook writes: an agent's permission check cannot read a
	// line that compares $?, so the answer is success or failure alone.
	gate := fs.Bool("gate", false, "exit 0 only if the command must not start, and non-zero otherwise")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "wait" })
	if fs.NArg() > 0 || !scope.Valid(*session) || *wait < 0 {
		fmt.Fprintln(stderr, "enter takes --session <id> (8 to 64 letters, digits and dashes), and may take --wait <duration> and --background")
		return 2
	}
	if !given {
		*wait = 10 * time.Second
		if *background {
			*wait = time.Minute
		}
	}
	admitted, refusedCode := 0, exitNoRoom
	if *gate {
		admitted, refusedCode = 1, 0
	}
	debug := func(why any) {
		if os.Getenv("HOBB_DEBUG") != "" {
			fmt.Fprintf(stderr, "hobb enter: %v\n", why)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			debug(r)
			code = admitted
		}
	}()
	err := enter(parent, *session, *wait)
	var refused *scope.Refusal
	switch {
	case errors.As(err, &refused):
		fmt.Fprintf(stderr, "hobb: NOT started: %s; retry later or run it smaller\n", refused.Short)
		return refusedCode
	case err != nil:
		debug(err)
	}
	return admitted
}
