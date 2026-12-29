package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
)

// account is the GitHub account that owns the queue. The active account of a
// machine may be another one, so devq asks gh for this one by name and leaves
// the active one alone.
const account = "YgorPerez"

// loginError is the failure to get the account's token, before any contact
// with the remote.
type loginError struct{ err error }

func (e loginError) Error() string {
	return fmt.Sprintf("cannot sign in to the queue as %s, nothing was changed: %v\nSign that account in with: gh auth login", account, e.err)
}

func (e loginError) Unwrap() error { return e.err }

// login returns the variables that sign git in to the remote. The token goes
// in the environment, where no command line or message shows it, and git's
// credential helpers are off, so git never falls back on another account.
// A remote without a web address, or with its own login, needs none.
func (s *Store) login() ([]string, error) {
	remote, err := url.Parse(s.remote)
	if err != nil || remote.User != nil || !TakesToken(remote) {
		return nil, nil
	}
	if s.token == "" {
		if s.token, err = ghToken(remote.Host); err != nil {
			return nil, loginError{err}
		}
	}
	key := "http." + remote.Scheme + "://" + remote.Host + "/.extraHeader"
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + s.token))
	return gitConfig(
		"credential.helper", "",
		key, "", // drops the headers set elsewhere
		key, "Authorization: Basic "+basic,
	)
}

// Token returns the token of the queue's account on that host. Never print it.
func Token(host string) (string, error) {
	token, err := ghToken(host)
	if err != nil {
		return "", loginError{err}
	}
	return token, nil
}

// TakesToken says whether the token may be sent to this address. It keeps it off
// unencrypted connections, except to this machine.
func TakesToken(remote *url.URL) bool {
	return remote.Scheme == "https" || remote.Scheme == "http" && remote.Hostname() == "127.0.0.1"
}

func ghToken(host string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--user", account, "--hostname", host)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	proc.Hide(cmd)
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh auth token: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	token := strings.TrimSpace(stdout.String())
	if token == "" {
		return "", fmt.Errorf("gh auth token printed nothing")
	}
	return token, nil
}

// gitConfig returns the variables that add these keys and values to git's
// configuration, after those the caller's environment already adds.
func gitConfig(pairs ...string) ([]string, error) {
	const count = "GIT_CONFIG_COUNT"
	n := 0
	if set := os.Getenv(count); set != "" {
		var err error
		if n, err = strconv.Atoi(set); err != nil {
			return nil, fmt.Errorf("%s is not a number: %w", count, err)
		}
	}
	var out []string
	for i := 0; i < len(pairs); i += 2 {
		out = append(out,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, pairs[i]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, pairs[i+1]))
		n++
	}
	return append(out, fmt.Sprintf("%s=%d", count, n)), nil
}
