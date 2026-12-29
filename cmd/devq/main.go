// Command devq is the queue of the kept test devices. Under the name adb it is
// the guard in front of the real one.
package main

import (
	"os"

	"github.com/YgorPerez/devq/internal/command"
	"github.com/YgorPerez/devq/internal/guard"
)

func main() {
	if guard.Called() {
		os.Exit(guard.Main())
	}
	os.Exit(command.Main(os.Args[1:]))
}
