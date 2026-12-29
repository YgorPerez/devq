package command

import (
	_ "embed"
	"fmt"
	"io"
	"slices"
	"strings"
)

var (
	//go:embed help/keeper.md
	playbook string
	//go:embed help/request.md
	requestGuide string
)

// topics are the texts for agents, by the name they have in devq help.
var topics = map[string]string{"keeper": playbook, "request": requestGuide}

// helpOn prints the list of commands, a text for agents or one command.
func helpOn(e env, args []string) int {
	if len(args) == 0 {
		help(e.stdout)
		return 0
	}
	if text, is := topics[args[0]]; is {
		io.WriteString(e.stdout, text)
		return 0
	}
	if i := slices.IndexFunc(commands, func(c command) bool { return c.name == args[0] }); i >= 0 {
		commands[i].help(e.stdout)
		return 0
	}
	fmt.Fprintf(e.stderr, "devq help: there is nothing on %q: use keeper, request or the name of a command\n", args[0])
	return exitUsage
}

func (c command) help(w io.Writer) {
	fmt.Fprintf(w, "devq %s\n    %s\n", strings.TrimSpace(c.name+" "+c.usage), c.about)
}

func help(w io.Writer) {
	fmt.Fprintln(w, `devq queues tests for the kept devices.

  devq help request
      how to queue a test and get its result, with an example for each kind
  devq help keeper
      the playbook of a device's keeper`)
	for _, c := range commands {
		fmt.Fprintf(w, "\n  devq %s\n      %s\n", strings.TrimSpace(c.name+" "+c.usage), c.about)
	}
}
