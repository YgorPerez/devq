// Package command is what devq does when it is called: one file per group of
// commands, each listed in commands below.
package command

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/YgorPerez/devq/internal/store"
)

// Exit codes, part of the interface callers rely on. Those of wait are in wait.go.
const (
	exitFailed      = 1 // the command failed or was refused; stderr says why
	exitUsage       = 2 // the command line or the submitted request is unusable
	exitUnreachable = 3 // the queue or its files cannot be reached
	exitNothing     = 4 // nothing to do now: no request to claim, files left for offline machines only, another release at work
)

// env is the outside world of one call.
type env struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

type command struct {
	name  string
	usage string // arguments and flags
	about string
	run   func(e env, args []string) error
}

var commands []command

func init() {
	commands = []command{
		{"plan", "<request.json | -> [--file path]... [--json]", "show offline compatibility for each target as JSON", planRequest},
		{"capabilities", "[--json]", "show device capabilities from local keeper evidence as JSON", capabilities},
		{"validate", "<request.json | -> [--file path]...", "check a request and its files offline", validate},
		{"submit", "<request.json | -> [--file path]...", "queue a request; prints its id. --file sends an APK, a script or a .zip of scripts along", submit},
		{"list", "[--device name] [--all] [--json]", "show the open requests in the order they run and why, or all of them", list},
		{"stage", "<id> <readiness | installation | measurement | recovery | restoration> [--outcome matched|mismatched|verified|unverified] [--keeper name] [--machine name]", "for keepers: mark the start of a stage or report restoration", stage},
		{"rollback-check", "", "check every queue record for legacy reader compatibility", rollbackCheck},
		{"metrics", "[--events] [--compare-days 7]", "print 30 days of per-target metrics as JSON, optionally including sanitized events", metrics},
		{"explain", "<id>", "explain the request's current stage, evidence and next step as JSON", explain},
		{"show", "<id> [--raw]", "print one request with wait evidence as JSON; --raw gives just the stored request", show},
		{"cancel", "<id> [--reason text]", "withdraw a request that is not running", cancel},
		{"history", "<id>... [--after cursor]", "print retained transitions as JSON", history},
		{"wait", "<id>... [--events] [--after cursor] [--notify requester-thread] [--every 20s] [--limit 2h]", "wait for all results as JSON, or stream one event per line with --events, --after or --notify\n      first nonzero outcome in argument order: 0 done, 10 failed, 11 returned, 12 cancelled,\n      13 the limit passed, 14 the tests passed but the release did not reach both channels", wait},
		{"next", "--device <name> [--retry cursor] [--keeper name] [--machine name]", "for keepers: claim the next batch and print it as JSON, in the order to run it\n      --retry requires the first request's latest safe pause checkpoint\n      exit code 4 when there is none to run now", next},
		{"finish", "<id> <done | failed | returned> [--reason text] [--return-class avoidable|unavoidable] [--result file | -] [--release] [--send path]... [--keeper name] [--machine name]",
			"for keepers: close a claimed request; done needs a result, a JSON object,\n      failed and returned need a reason. --send gives the requester a recording or a log,\n      which the result calls file-1.mp4, file-2.txt and so on.\n      --release says that every device test passed, and starts the release the request asks for", finish},
		{"renew", "<id> [--minutes 15] [--keeper name] [--machine name]",
			"for keepers: renew the current ID and retained batch for that many minutes from now;\n      check pause_at, pause_due and released IDs before starting another run", renew},
		{"pause", "<id> (--progress file|- [--human] [--left minutes] [--send path]...) | --unstarted [--keeper name] [--machine name]",
			"for keepers: end the block; the progress, a JSON object, replaces the last one\n      and comes back from next; the rest of the batch waits again.\n      --send keeps the block's recordings here until the request closes", pause},
		{"grant", "<device> busy|playback --actor <opaque-id> [--source command|message] [--request id --debug-sha256 digest --version version --plays n --seconds n [--resume-seconds n]]", "release earlier activity or record a fixed HDMI budget for the keeper", grant},
		{"in-use", "<device>", "say whether a person uses the device and why, as JSON, before you claim a request;\n      exit code 0 free, 5 in use, 6 a request or a session has it, 7 it cannot be reached", inUse},
		{"session", sessionUsage, sessionAbout, sessionCommand},
		{"guard", guardUsage, guardAbout, guardCommand},
		{"download", "<id> [--to folder]", "for keepers: get the files that came with a request, checked, and print their paths", download},
		{"fetch", "<id> [--to folder] [--every 5s] [--limit 2m] [--again]", "get the recordings and logs of a result on this machine and print their paths;\n      exit code 13 when they have not arrived yet", fetch},
		{"send", "[id]", "for keepers: send the results' files that are still here to whoever waits for them;\n      exit code 4 when only offline machines are left", send},
		{"watch", "", "wake this machine's keepers when their devices have work, until it is stopped; needs settings, see the README", watch},
		{"release", "", "publish Finder for the requests whose tests passed, on the machine whose settings say how;\n      devq watch runs it", release},
		{"install", installUsage, installAbout, install},
		{"uninstall", "", "put this machine back as it was before install; results and keys are kept", uninstall},
		{"doctor", "[--devices] [--rebuild]", doctorAbout, doctor},
		{"clean", "", "delete the files on GitHub that no open request uses", clean},
	}
}

// ownGuard are the commands that look at the guard themselves, or only say how
// it is.
var ownGuard = []string{"rollback-check", "plan", "capabilities", "validate", "guard", "watch", "install", "uninstall", "doctor"}

// exitError ends devq with a chosen code. An empty message prints nothing.
type exitError struct {
	code int
	msg  string
}

func (e exitError) Error() string { return e.msg }

func usageError(format string, args ...any) error {
	return exitError{exitUsage, fmt.Sprintf(format, args...)}
}

// Main runs devq with these arguments and returns its exit code.
func Main(args []string) int {
	e := env{os.Stdin, os.Stdout, os.Stderr}
	if len(args) == 0 {
		help(e.stderr)
		return exitUsage
	}
	switch args[0] {
	case "help", "-h", "--help":
		return helpOn(e, args[1:])
	}
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == args[0] })
	if i < 0 {
		fmt.Fprintf(e.stderr, "devq: no command %q\n\n", args[0])
		help(e.stderr)
		return exitUsage
	}
	c := commands[i]
	if !slices.Contains(ownGuard, c.name) {
		e.healGuard()
	}
	err := c.run(e, args[1:])
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		c.help(e.stdout)
		return 0
	}
	code := exitFailed
	var exit exitError
	var unreachable *store.Unreachable
	if errors.As(err, &exit) {
		code = exit.code
	} else if errors.As(err, &unreachable) {
		code = exitUnreachable
	}
	if msg := err.Error(); msg != "" {
		fmt.Fprintf(e.stderr, "devq %s: %s\n", c.name, msg)
	}
	return code
}

// parse reads flags placed before, between or after the positional arguments,
// and refuses any other number of those.
func parse(flags *flag.FlagSet, args []string, positional ...string) ([]string, error) {
	got, err := arguments(flags, args)
	if err != nil {
		return nil, err
	}
	if len(got) < len(positional) {
		return nil, usageError("missing %s", strings.Join(positional[len(got):], " and "))
	}
	if len(got) > len(positional) {
		return nil, usageError("unexpected %q", got[len(positional)])
	}
	return got, nil
}

func arguments(flags *flag.FlagSet, args []string) ([]string, error) {
	flags.SetOutput(io.Discard)
	var got []string
	for {
		if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil, err
		} else if err != nil {
			return nil, usageError("%v", err)
		}
		if flags.NArg() == 0 {
			break
		}
		got = append(got, flags.Arg(0))
		args = flags.Args()[1:]
	}
	return got, nil
}

func newFlags() *flag.FlagSet { return flag.NewFlagSet("", flag.ContinueOnError) }

// input reads the file with that name, or stdin for "-".
func (e env) input(name string) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(e.stdin)
	}
	return os.ReadFile(name)
}
