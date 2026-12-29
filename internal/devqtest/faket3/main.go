// Command faket3 stands in for the t3 command line. It appends each message it
// gets, as one JSON line, to the file named by FAKE_T3_LOG.
//
// With the file FAKE_T3_LOG.fails it takes no message and says what that file
// holds, and with FAKE_T3_LOG.fails-<thread> none for that thread. With the file FAKE_T3_LOG.hold it takes the message and then waits
// until that file is gone.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

func main() {
	log := os.Getenv("FAKE_T3_LOG")
	args := os.Args[1:]
	about(log, args)
	message, err := io.ReadAll(os.Stdin)
	if err != nil {
		fail(err)
	}
	// thread send --fresh --json --base-dir <folder> <thread> -
	if len(args) != 8 || !slices.Equal(args[:5], []string{"thread", "send", "--fresh", "--json", "--base-dir"}) || args[7] != "-" {
		fail(fmt.Errorf("faket3 does not know %q", args))
	}
	for _, which := range []string{".fails", ".fails-" + inFile(args[6])} {
		if why, err := os.ReadFile(log + which); err == nil {
			fail(fmt.Errorf("%s (thread %s)", why, args[6]))
		}
	}
	line, err := json.Marshal(map[string]string{"base": args[5], "thread": args[6], "message": string(message)})
	if err != nil {
		fail(err)
	}
	f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fail(err)
	}
	if _, err := fmt.Fprintln(f, string(line)); err != nil {
		fail(err)
	}
	if err := f.Close(); err != nil {
		fail(err)
	}
	for start := time.Now(); time.Since(start) < time.Minute; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(log + ".hold"); err != nil {
			fmt.Println(`{"status":"sent"}`)
			return
		}
	}
}

// about answers what changes nothing. The file FAKE_T3_LOG.old makes this a t3
// without --fresh, FAKE_T3_LOG.gone-<thread> hides that thread, and
// FAKE_T3_LOG.runs-<thread> is what it says of that thread's model.
func about(log string, args []string) {
	if slices.Equal(args, []string{"thread", "send", "--help"}) {
		if _, err := os.Stat(log + ".old"); err != nil {
			fmt.Println("  --fresh   Start a new provider session")
		}
		fmt.Println("  --json   Print JSON")
		os.Exit(255) // as the real one on Windows
	}
	if len(args) == 6 && slices.Equal(args[:5], []string{"thread", "configure", "--json", "--base-dir", args[4]}) {
		said, err := os.ReadFile(log + ".runs-" + inFile(args[5]))
		if err != nil {
			said = []byte(`{"instanceId":"claudeAgent","model":"claude-opus-5-6","options":[{"id":"effort","value":"medium"}]}`)
		}
		fmt.Println(string(said))
		os.Exit(0)
	}
	if len(args) == 8 && slices.Equal(args[:6], []string{"thread", "show", "--json", "--messages", "1", "--base-dir"}) {
		for _, which := range []string{".fails", ".gone-" + inFile(args[7])} {
			if _, err := os.Stat(log + which); err == nil {
				fail(fmt.Errorf("no thread %s", args[7]))
			}
		}
		fmt.Println(`{"messages":["private words"]}`)
		os.Exit(0)
	}
}

// inFile is the thread as it is in the name of a file: Windows allows no colon there.
func inFile(thread string) string { return strings.ReplaceAll(thread, ":", ".") }

func fail(err error) {
	fmt.Fprintln(os.Stderr, "Error:", err)
	os.Exit(1)
}
