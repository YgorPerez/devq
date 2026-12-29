// Command fakerelease stands in for Finder's release command. What is published
// and who holds the lock are in state.json in the folder it is run with, and it
// appends each call to calls.log there.
//
// With the file hold it stops before it publishes until that file is gone, after
// it wrote held. With stop-at-teste it fails between the two channels. With
// broken every status fails.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type version struct {
	Code int    `json:"code"`
	Name string `json:"name"`
}

type lock struct {
	Who     string  `json:"who"`
	Since   string  `json:"since"`
	Version version `json:"version"`
}

type state struct {
	Lock    *lock   `json:"lock"`
	Teste   version `json:"teste"`
	Estavel int     `json:"estavel"`
}

func main() {
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error: vps.example:", err)
		os.Exit(1)
	}
}

func run(dir string, args []string) error {
	path := func(name string) string { return filepath.Join(dir, name) }
	exists := func(name string) bool { _, err := os.Stat(path(name)); return err == nil }
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	call, err := json.Marshal(map[string]any{"args": args, "notes": os.Getenv("FINDER_RELEASE_NOTES"), "in": filepath.Base(cwd)})
	if err != nil {
		return err
	}
	log, err := os.OpenFile(path("calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(log, string(call)); err != nil {
		return err
	}
	if err := log.Close(); err != nil {
		return err
	}
	var s state
	data, err := os.ReadFile(path("state.json"))
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return err
	}
	save := func() error {
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return os.WriteFile(path("state.json"), data, 0o600)
	}
	switch {
	case len(args) == 1 && args[0] == "status":
		if exists("broken") {
			return errors.New("the site does not answer")
		}
		out, err := json.Marshal(s)
		fmt.Printf("> node finder-release.ts status\n\n%s\n", out)
		return err
	case len(args) == 3 && args[0] == "publish":
		if s.Lock == nil || s.Lock.Who != args[2] {
			return errors.New("the release lock is not held")
		}
		if err := os.WriteFile(path("held"), nil, 0o600); err != nil {
			return err
		}
		for start := time.Now(); exists("hold") && time.Since(start) < time.Minute; {
			time.Sleep(5 * time.Millisecond)
		}
		s.Teste = s.Lock.Version
		if err := save(); err != nil {
			return err
		}
		if exists("stop-at-teste") {
			return errors.New("verify teste: failed")
		}
		s.Estavel, s.Lock = s.Lock.Version.Code, nil
		return save()
	}
	return fmt.Errorf("fakerelease does not know %q", args)
}
