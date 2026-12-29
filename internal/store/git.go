// Package store keeps the queue on the branch "queue" of a Git remote. Each
// write is one commit pushed as a fast-forward, so the remote decides which of
// two writers was first and the other one looks again.
package store

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	mathrand "math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/dirs"
	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/seam"
)

const (
	// DefaultRemote is the repository that holds the queue.
	DefaultRemote = "https://github.com/YgorPerez/device-queue.git"

	branch = "refs/heads/queue"

	callLimit  = 2 * time.Minute // for one git command
	writeLimit = 3 * time.Minute // for one Update, however many writers compete
	stuckLimit = 5               // refused pushes in a row while the queue stands still
)

// Unreachable is the failure to talk to the remote.
type Unreachable struct {
	Remote string
	Err    error
	Pushed bool // a write was on its way, so it may have arrived
}

func (u *Unreachable) Error() string {
	outcome := "nothing was changed"
	if u.Pushed {
		outcome = "the change was being sent and may have arrived: check with devq list --all before you repeat it"
	}
	return fmt.Sprintf("cannot reach the queue at %s, %s: %v", u.Remote, outcome, u.Err)
}

func (u *Unreachable) Unwrap() error { return u.Err }

// Store is the queue on one remote, with a local copy of its history.
type Store struct {
	remote string
	repo   string            // local bare repository, shared by every devq of this user
	token  string            // of account, once asked for
	head   string            // the last commit whose files were read, which a watcher asks for again and again
	read   Files             // those files
	signs  map[string]string // the commit of each watcher's sign, as the last fetch saw it
}

// Files is the content of the queue branch, by path.
type Files map[string][]byte

// Open prepares the local copy. The remote is DefaultRemote,
// except in tests; the copy lives in dirs.Cache.
func Open() (*Store, error) {
	s, err := locate()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(s.repo); err == nil {
		return s, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return s, s.create(filepath.Dir(s.repo))
}

// locate says where the queue and its local copy are.
func locate() (*Store, error) {
	s := &Store{remote: seam.Get("DEVQ_REMOTE")}
	if s.remote == "" {
		s.remote = DefaultRemote
	}
	home, err := dirs.Cache()
	if err != nil {
		return nil, err
	}
	key := sha256.Sum256([]byte(s.remote))
	s.repo = filepath.Join(home, fmt.Sprintf("queue-%x.git", key[:6]))
	return s, nil
}

// create makes the local copy under another name first, so that no other devq
// sees half of it.
func (s *Store) create(home string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	draft, err := os.MkdirTemp(home, "new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(draft)
	if _, err := s.gitIn(draft, nil, nil, "init", "--quiet", "--bare", "--template=", "."); err != nil {
		return err
	}
	if err := os.Rename(draft, s.repo); err != nil {
		if _, statErr := os.Stat(s.repo); statErr != nil {
			return err
		}
		// Another devq made it in the meantime.
	}
	return nil
}

// Read returns the files of the queue as they are on the remote now.
func (s *Store) Read() (Files, error) {
	head, err := s.fetch()
	if err != nil {
		return nil, s.unreachable(err, false)
	}
	return s.files(head)
}

// Update changes the queue. It gives change the current files and pushes the
// files change returns, where nil content deletes one. When another writer was
// faster it calls change again with the new files. When change fails, nothing
// is written and its error is returned as it is.
func (s *Store) Update(message string, now time.Time, change func(Files) (Files, error)) error {
	head, err := s.fetch()
	if err != nil {
		return s.unreachable(err, false)
	}
	deadline := time.Now().Add(writeLimit)
	stuck := 0
	for attempt := 0; ; attempt++ {
		files, err := s.files(head)
		if err != nil {
			return err
		}
		changed, err := change(files)
		if err != nil {
			return err
		}
		commit, err := s.commit(head, message, now, changed)
		if err != nil {
			return err
		}
		_, pushErr := s.gitRemote("push", "--quiet", s.remote, commit+":"+branch)
		if pushErr == nil {
			// Only saves the next command a fetch, which repairs a failure here.
			_ = s.writeRefs(func() error { return s.arrived(commit) })
			return nil
		}
		// The remote refused the push, or its answer got lost. Look which.
		after, err := s.fetch()
		if err != nil {
			return s.unreachable(errors.Join(pushErr, err), !rejected(pushErr))
		}
		if after != "" {
			if _, err := s.git(nil, "merge-base", "--is-ancestor", commit, after); err == nil {
				return nil
			}
		}
		if after != head {
			stuck = 0
		} else if stuck++; stuck == stuckLimit {
			return fmt.Errorf("the queue refused the change, nothing was changed: %w", pushErr)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("other writers were faster for %v, nothing was changed: %w", writeLimit, pushErr)
		}
		head = after
		time.Sleep(mathrand.N(time.Duration(min(attempt+1, 10)) * 50 * time.Millisecond))
	}
}

// rejected says that the remote answered a push, with a no.
func rejected(pushErr error) bool {
	return strings.Contains(pushErr.Error(), "[rejected]") || strings.Contains(pushErr.Error(), "[remote rejected]")
}

func (s *Store) unreachable(err error, pushed bool) error {
	var login loginError
	if errors.Is(err, exec.ErrNotFound) || errors.As(err, &login) && !pushed {
		return err // git or the login is missing here, the remote is not to blame
	}
	s.token = "" // it may have been replaced: ask again next time
	return &Unreachable{Remote: redact(s.remote), Err: err, Pushed: pushed}
}

// fetch brings the queue's history here and returns its last commit, or ""
// while the branch does not exist.
func (s *Store) fetch() (string, error) {
	head, err := s.lookAt(s.repo)
	if err != nil {
		return "", err
	}
	if head == "" {
		return "", nil
	}
	if head == s.head || s.complete(head) {
		return head, nil
	}
	return head, s.writeRefs(func() error {
		if s.complete(head) {
			return nil // another devq has just brought it
		}
		if _, err := s.gitRemote("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", s.remote, branch); err != nil {
			return err
		}
		return s.arrived(head)
	})
}

// lookAt asks the remote for the queue's last commit and the signs, with git
// running in that folder. It brings nothing here.
func (s *Store) lookAt(dir string) (head string, err error) {
	login, err := s.login()
	if err != nil {
		return "", err
	}
	out, err := s.gitIn(dir, nil, login, "ls-remote", s.remote, branch, signRefs+"*")
	if err != nil {
		return "", err
	}
	s.signs = map[string]string{}
	for line := range strings.Lines(string(out)) {
		if sha, ref, _ := strings.Cut(strings.TrimSpace(line), "\t"); ref == branch {
			head = sha
		} else if machine, is := strings.CutPrefix(ref, signRefs); is {
			s.signs[machine] = sha
		}
	}
	return head, nil
}

// arrived marks a commit as complete here, by moving the local branch to it.
// The next fetch then asks only for what is newer.
func (s *Store) arrived(commit string) error {
	_, err := s.git(nil, "update-ref", branch, commit)
	return err
}

// complete says whether the commit is here with all it holds. That the commit
// itself is here proves nothing: git writes it before its files, and a fetch
// may be at work or may have been killed. The local branch moves only after
// that, so whatever it reaches is whole.
func (s *Store) complete(commit string) bool {
	_, err := s.git(nil, "merge-base", "--is-ancestor", commit, branch)
	return err == nil
}

// writeRefs is locked for work that moves refs. Every devq moves them under
// the lock, so a lock file of git's own is left from a git that was killed, and
// git would refuse to work until it is gone.
func (s *Store) writeRefs(f func() error) error {
	return s.locked(func() error {
		for _, name := range []string{branch, "packed-refs"} {
			if err := os.Remove(filepath.Join(s.repo, filepath.FromSlash(name)+".lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return f()
	})
}

// files returns what the commit holds. Nobody may change it.
func (s *Store) files(commit string) (Files, error) {
	files := Files{}
	if commit == "" {
		return files, nil
	}
	if commit == s.head {
		return s.read, nil
	}
	out, err := s.git(nil, "archive", "--format=tar", commit)
	if err != nil {
		return nil, err
	}
	for r := tar.NewReader(bytes.NewReader(out)); ; {
		h, err := r.Next()
		if err == io.EOF {
			s.head, s.read = commit, files
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if files[h.Name], err = io.ReadAll(r); err != nil {
			return nil, err
		}
	}
}

// commit writes a commit on top of parent and returns it. The random line keeps
// two equal changes, made at once from the same parent, two different commits:
// otherwise both pushes would succeed and both callers would believe they won.
func (s *Store) commit(parent, message string, now time.Time, changed Files) (string, error) {
	nonce := rand.Text()
	ref := "refs/devq/" + nonce // needed by fast-import, gone when it ends
	message += "\n\nWrite: " + nonce + "\n"

	var in bytes.Buffer
	fmt.Fprintf(&in, "feature done\ncommit %s\nmark :1\n", ref)
	fmt.Fprintf(&in, "committer devq <devq@localhost> %d +0000\ndata %d\n%s\n", now.Unix(), len(message), message)
	if parent != "" {
		fmt.Fprintf(&in, "from %s\n", parent)
	}
	for path, content := range changed {
		if content == nil {
			fmt.Fprintf(&in, "D %s\n", path)
			continue
		}
		fmt.Fprintf(&in, "M 100644 inline %s\ndata %d\n%s\n", path, len(content), content)
	}
	fmt.Fprintf(&in, "\nget-mark :1\nreset %s\nfrom %s\n\ndone\n", ref, strings.Repeat("0", 40))
	var out []byte
	err := s.writeRefs(func() (err error) {
		out, err = s.git(&in, "fast-import", "--quiet")
		return err
	})
	return strings.TrimSpace(string(out)), err
}

func (s *Store) git(stdin io.Reader, args ...string) ([]byte, error) {
	return s.gitIn(s.repo, stdin, nil, args...)
}

// gitRemote runs a git command that talks to the remote.
func (s *Store) gitRemote(args ...string) ([]byte, error) {
	login, err := s.login()
	if err != nil {
		return nil, err
	}
	return s.gitIn(s.repo, nil, login, args...)
}

func (s *Store) gitIn(dir string, stdin io.Reader, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"-c", "gc.autoDetach=false", // leave no process behind
		"-c", "core.autocrlf=false",
	}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(gitEnviron(),
		"LC_ALL=C",
		"GIT_TERMINAL_PROMPT=0", // fail instead of asking for a login
		"GCM_INTERACTIVE=never",
	)
	cmd.Env = append(cmd.Env, env...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	proc.Hide(cmd)
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("no answer after %v", callLimit)
	}
	said := strings.ReplaceAll(strings.TrimSpace(stderr.String()), s.remote, redact(s.remote))
	if said != "" {
		err = fmt.Errorf("%w: %s", err, said)
	}
	return nil, fmt.Errorf("git %s: %w", args[0], err)
}

// gitEnviron is the environment without what would point git at another
// repository, as when devq runs inside a Git hook.
func gitEnviron() []string {
	var out []string
	for _, kv := range os.Environ() {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_COMMON_DIR", "GIT_NAMESPACE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH":
		default:
			out = append(out, kv)
		}
	}
	return out
}

// redact removes a login from an address.
func redact(remote string) string {
	u, err := url.Parse(remote)
	if err != nil || u.User == nil {
		return remote
	}
	u.User = nil
	return u.String()
}
