package store

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// OnBranch fetches a branch of origin in another repository on this machine,
// signed in as the queue's account, and says whether it contains the commit.
func OnBranch(checkout, branch, commit string) (bool, error) {
	s := &Store{}
	origin, err := s.gitIn(checkout, nil, nil, "remote", "get-url", "origin")
	if err != nil {
		return false, err
	}
	s.remote = strings.TrimSpace(string(origin))
	login, err := s.login()
	if err != nil {
		return false, err
	}
	fetched := "refs/remotes/origin/" + branch
	if _, err := s.gitIn(checkout, nil, login, "fetch", "--quiet", "--no-tags", "origin", "+refs/heads/"+branch+":"+fetched); err != nil {
		return false, fmt.Errorf("cannot fetch %s in %s: %w", branch, checkout, err)
	}
	// A commit that the fetch did not bring is on no branch we know.
	if kind, err := s.gitIn(checkout, nil, nil, "cat-file", "-t", commit); err != nil || strings.TrimSpace(string(kind)) != "commit" {
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return false, err
		}
		return false, nil
	}
	_, err = s.gitIn(checkout, nil, nil, "merge-base", "--is-ancestor", commit, fetched)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}
