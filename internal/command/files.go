package command

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/YgorPerez/devq/internal/assets"
	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/files"
	"github.com/YgorPerez/devq/internal/guard"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/seam"
)

// The folders in devq's own folder, each with one folder per request.
const (
	downloadDir = "files"    // builds, on the keeper's machine
	keptDir     = "results"  // recordings and logs, on the machine that ran the test
	refusedDir  = "refused"  // what a keeper handed in too late
	receivedDir = "received" // those of keptDir on the requester's machine
)

// folderOf is a request's own folder, absolute.
func folderOf(kind string, id int) (string, error) {
	home, err := dirs.Cache()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, kind, strconv.Itoa(id)), nil
}

// target is the folder a caller chose, or the request's own one.
func target(chosen, kind string, id int) (string, error) {
	if chosen != "" {
		return filepath.Abs(chosen)
	}
	return folderOf(kind, id)
}

// thisMachine is the name the tailnet knows this machine by.
func thisMachine() (string, error) {
	if name := seam.Get("DEVQ_MACHINE"); name != "" {
		return name, nil
	}
	if i, err := guard.ReadInstalled(); err != nil {
		return "", err
	} else if i != nil && i.Machine != "" {
		return i.Machine, nil
	}
	name, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("this machine has no name, give it one with devq install --machine: %w", err)
	}
	return name, nil
}

// getRequest reads the queue and returns the request the command line names.
func getRequest(e env, flags *flag.FlagSet, args []string) (*opened, *request.Request, error) {
	id, err := parseID(flags, args)
	if err != nil {
		return nil, nil, err
	}
	o, err := openQueue(e)
	if err != nil {
		return nil, nil, err
	}
	q, err := o.store.Load()
	if err != nil {
		return nil, nil, err
	}
	r, err := q.Get(id)
	return o, r, err
}

func (e env) printPaths(dir string, list []request.File) error {
	for _, f := range list {
		if _, err := fmt.Fprintln(e.stdout, filepath.Join(dir, f.Name)); err != nil {
			return err
		}
	}
	return nil
}

func download(e env, args []string) error {
	flags := newFlags()
	to := flags.String("to", "", "")
	_, r, err := getRequest(e, flags, args)
	if err != nil {
		return err
	}
	if len(r.Files) == 0 {
		return fmt.Errorf("request %d brings no files", r.ID)
	}
	dir, err := target(*to, downloadDir, r.ID)
	if err != nil {
		return err
	}
	var stored *assets.Store
	for _, f := range r.Files {
		if have, err := files.Has(dir, f); err != nil {
			return err
		} else if have {
			continue
		}
		if stored == nil {
			if stored, err = assets.Open(); err != nil {
				return err
			}
		}
		if err := stored.Fetch(f, dir); err != nil {
			return transferError(fmt.Errorf("%s was not downloaded, run the command again: %w", f.Name, err))
		}
	}
	return e.printPaths(dir, r.Files)
}

func clean(e env, args []string) error {
	if _, err := parse(newFlags(), args); err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	n, err := o.clean(nil)
	if err != nil {
		return transferError(err)
	}
	_, err = fmt.Fprintf(e.stdout, "Deleted %d files that no open request uses.\n", n)
	return err
}

func (o *opened) clean(own []string) (int, error) {
	stored, err := assets.Open()
	if err != nil {
		return 0, err
	}
	return stored.Clean(o.now, own, func() (map[string]bool, error) {
		q, err := o.store.Load()
		if err != nil {
			return nil, err
		}
		if broken := q.Broken(); len(broken) > 0 {
			return nil, fmt.Errorf("nothing is deleted while it is unknown what a request needs: %w", errors.Join(broken...))
		}
		used := map[string]bool{}
		for _, r := range q.Requests {
			for _, f := range r.Files {
				used[f.SHA256] = used[f.SHA256] || !r.State.Closed()
			}
		}
		return used, nil
	})
}

// cleanAfter deletes the files of a request that has just closed. The request
// stays closed when that fails: the next clean-up deletes them.
func (o *opened) cleanAfter(r *request.Request) {
	if len(r.Files) == 0 {
		return
	}
	var own []string
	for _, f := range r.Files {
		own = append(own, f.SHA256)
	}
	if _, err := o.clean(own); err != nil {
		fmt.Fprintf(o.stderr, "warning: request %d is closed, but its files may still be on GitHub until the next devq clean: %v\n", r.ID, err)
	}
	dir, err := folderOf(downloadDir, r.ID)
	if err == nil {
		err = os.RemoveAll(dir)
	}
	if err != nil {
		fmt.Fprintf(o.stderr, "warning: the downloaded files of request %d stay here: %v\n", r.ID, err)
	}
}
