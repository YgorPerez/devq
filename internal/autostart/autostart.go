// Package autostart has the system start "devq watch" when the user signs in,
// without a window, and again when it ends.
package autostart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
)

// ErrMissing says that nothing starts the watcher here.
var ErrMissing = errors.New("nothing starts the watcher when you sign in")

func run(program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = environ()
	cmd.WaitDelay = time.Second
	proc.Hide(cmd)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		said := strings.Join(strings.Fields(out.String()+" "+errs.String()), " ")
		return out.String(), fmt.Errorf("%s %s: %w: %s", program, strings.Join(args, " "), err, said)
	}
	return out.String(), nil
}
