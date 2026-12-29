// Package assets keeps the builds and scripts of open requests on GitHub, as
// files of one release, named by their SHA-256.
//
// Nothing here is locked. Each step that others can see is one rename or one
// delete on GitHub, and asset ids are never used twice:
//
//   - An upload gets its final name only when it is whole.
//   - A clean-up first takes the final name away, then looks at the queue again.
//     A submit first queues its request, then looks for the final name again.
//     So one of the two always notices the other.
package assets

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/files"
	"github.com/YgorPerez/devq/internal/request"
	"github.com/YgorPerez/devq/internal/seam"
	"github.com/YgorPerez/devq/internal/store"
)

const (
	defaultAPI = "https://api.github.com/repos/YgorPerez/device-queue"
	tag        = "files" // of the release
	uploading  = "uploading-"
	deleting   = "deleting-"

	stall    = 2 * time.Minute // without a byte
	orphaned = time.Hour       // a file without a request may belong to a submit at work
	stale    = 24 * time.Hour  // no upload takes longer
)

// Unreachable is the failure to talk to GitHub, or a transfer that broke off.
type Unreachable struct{ Err error }

func (u Unreachable) Error() string { return "the connection to GitHub failed: " + u.Err.Error() }
func (u Unreachable) Unwrap() error { return u.Err }

// answer is a refusal by GitHub.
type answer struct {
	status  int
	message string
}

func (a answer) Error() string { return fmt.Sprintf("GitHub answered %d: %s", a.status, a.message) }

func refusedWith(err error, status int) bool {
	var a answer
	return errors.As(err, &a) && a.status == status
}

// Store is the release that holds the files.
type Store struct {
	api     *url.URL
	token   string
	release *release // once known
}

type release struct {
	ID        int64  `json:"id"`
	UploadURL string `json:"upload_url"`
}

type asset struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	State     string    `json:"state"`
	Size      int64     `json:"size"`
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Open signs in. The files are in the queue's own repository. A test's queue has
// no default place, so that it never touches the real files.
func Open() (*Store, error) {
	address := seam.Get("DEVQ_GITHUB_API")
	if address == "" {
		if remote := seam.Get("DEVQ_REMOTE"); remote != "" && remote != store.DefaultRemote {
			return nil, errors.New("this queue of a test has no place for files")
		}
		address = defaultAPI
	}
	api, err := url.Parse(address)
	if err != nil || !store.TakesToken(api) {
		return nil, fmt.Errorf("the address of the files is not an https address: %q", address)
	}
	token, err := store.Token("github.com")
	if err != nil {
		return nil, err
	}
	return &Store{api: api, token: token}, nil
}

// Put makes sure that GitHub holds the file, and uploads it only when it does not.
func (s *Store) Put(b Build) error {
	have, err := s.list()
	if err != nil {
		return err
	}
	if _, ok := named(have, b.SHA256); ok {
		return nil
	}
	if s.release == nil {
		if err := s.create(); err != nil {
			return err
		}
	}
	draft := uploading + strings.ToLower(rand.Text())
	a, err := s.upload(b, draft)
	if err != nil {
		return errors.Join(err, s.discard(draft))
	}
	err = s.rename(a.ID, b.SHA256)
	if refusedWith(err, http.StatusUnprocessableEntity) {
		// Another devq was faster with the same file, unless GitHub means something else.
		if have, listErr := s.list(); listErr == nil {
			if _, ok := named(have, b.SHA256); ok {
				err = nil
			}
		}
		return errors.Join(err, s.delete(a.ID))
	}
	if err != nil {
		return errors.Join(err, s.delete(a.ID))
	}
	return nil
}

func (s *Store) upload(b Build, name string) (*asset, error) {
	// GitHub gives the address as a template: https://.../assets{?name,label}
	base, _, _ := strings.Cut(s.release.UploadURL, "{")
	to, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if !store.TakesToken(to) || to.Hostname() != s.api.Hostname() && !strings.HasSuffix(to.Hostname(), ".github.com") {
		return nil, fmt.Errorf("GitHub names an unexpected address for uploads: %s", to.Host)
	}
	to.RawQuery = url.Values{"name": {name}}.Encode()
	f, err := os.Open(b.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	hash := sha256.New()
	a := new(asset)
	if err := s.call(http.MethodPost, to, io.TeeReader(f, hash), b.Size, a); err != nil {
		return nil, err
	}
	sent := hex.EncodeToString(hash.Sum(nil))
	switch {
	case sent != b.SHA256:
		return nil, errors.New("the file changed while it was sent")
	case a.State != "uploaded" || a.Size != b.Size || a.Digest != "" && a.Digest != "sha256:"+sent:
		return nil, fmt.Errorf("GitHub got other bytes: %d of %d, state %q", a.Size, b.Size, a.State)
	}
	return a, nil
}

// discard deletes what a failed upload may have left.
func (s *Store) discard(name string) error {
	have, err := s.list()
	if a, ok := named(have, name); ok {
		err = s.delete(a.ID)
	}
	if err != nil {
		return fmt.Errorf("the broken upload stays until the next clean-up: %w", err)
	}
	return nil
}

// Fetch saves the file in the folder, checked by its SHA-256.
func (s *Store) Fetch(f request.File, dir string) error {
	have, err := s.list()
	if err != nil {
		return err
	}
	a, ok := named(have, f.SHA256)
	if !ok {
		// A clean-up at work may hold it for a moment.
		i := slices.IndexFunc(have, func(a asset) bool { return strings.HasPrefix(a.Name, deleting+f.SHA256) })
		if i < 0 {
			return errors.New("GitHub no longer has it: its requester must submit it again")
		}
		a = have[i]
	}
	body, stop, err := s.open(http.MethodGet, s.at("/releases/assets/%d", a.ID), nil, 0, "application/octet-stream")
	if err != nil {
		return err
	}
	defer stop()
	return files.Save(dir, f, body)
}

// Clean deletes the files that no open request uses and returns how many. used
// reads from the queue which SHA-256 are in use. A file that is not in own is
// left for an hour, because a submit may have sent it and not yet queued its
// request.
func (s *Store) Clean(now time.Time, own []string, used func() (map[string]bool, error)) (int, error) {
	have, err := s.list()
	if err != nil {
		return 0, err
	}
	inUse, err := used()
	if err != nil {
		return 0, err
	}
	var gone int
	var taken []asset // by this clean-up or by one that ended early
	for _, a := range have {
		age := now.Sub(a.CreatedAt)
		rest, wasDeleting := strings.CutPrefix(a.Name, deleting)
		rest, _, _ = strings.Cut(rest, "-") // the asset's id follows
		switch {
		case strings.HasPrefix(a.Name, uploading):
			if age < stale {
				continue
			}
			if err := s.delete(a.ID); err != nil {
				return gone, err
			}
			gone++
		case wasDeleting && isSHA256(rest):
			if now.Sub(a.UpdatedAt) >= orphaned {
				a.Name = rest
				taken = append(taken, a)
			}
		case isSHA256(a.Name) && !inUse[a.Name] && (slices.Contains(own, a.Name) || age >= orphaned):
			err := s.rename(a.ID, fmt.Sprintf("%s%s-%d", deleting, a.Name, a.ID))
			if refusedWith(err, http.StatusNotFound) {
				continue // another clean-up has deleted it
			}
			if err != nil {
				return gone, err
			}
			taken = append(taken, a)
		}
	}
	if len(taken) == 0 {
		return gone, nil
	}
	// Whoever queued a request before this look is seen here. Whoever queues
	// one later looks for the file later too, and uploads it again.
	inUse, err = used()
	if err != nil {
		return gone, err
	}
	for _, a := range taken {
		if inUse[a.Name] {
			err := s.rename(a.ID, a.Name)
			if err == nil {
				continue
			}
			if !refusedWith(err, http.StatusUnprocessableEntity) {
				return gone, err
			}
			// It was uploaded again in the meantime, so this copy is too many.
		}
		if err := s.delete(a.ID); err != nil {
			return gone, err
		}
		gone++
	}
	return gone, nil
}

var sha256Name = regexp.MustCompile(`^[0-9a-f]{64}$`)

func isSHA256(name string) bool { return sha256Name.MatchString(name) }

func named(have []asset, name string) (asset, bool) {
	i := slices.IndexFunc(have, func(a asset) bool { return a.Name == name && a.State == "uploaded" })
	if i < 0 {
		return asset{}, false
	}
	return have[i], true
}

// list returns every file, or none while there is no release.
func (s *Store) list() ([]asset, error) {
	if s.release == nil {
		r := new(release)
		err := s.call(http.MethodGet, s.at("/releases/tags/%s", tag), nil, 0, r)
		if refusedWith(err, http.StatusNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		s.release = r
	}
	const size = 100
	var all []asset
	for page := 1; ; page++ {
		at := s.at("/releases/%d/assets", s.release.ID)
		at.RawQuery = fmt.Sprintf("per_page=%d&page=%d", size, page)
		var some []asset
		if err := s.call(http.MethodGet, at, nil, 0, &some); err != nil {
			return nil, err
		}
		all = append(all, some...)
		if len(some) < size {
			return all, nil
		}
	}
}

func (s *Store) create() error {
	body, err := json.Marshal(map[string]any{
		"tag_name": tag, "name": "Files of open requests", "prerelease": true, "make_latest": "false",
		"body": "Builds and scripts that devq keeps here while a request needs them.",
	})
	if err != nil {
		return err
	}
	r := new(release)
	err = s.call(http.MethodPost, s.at("/releases"), bytes.NewReader(body), int64(len(body)), r)
	if refusedWith(err, http.StatusUnprocessableEntity) { // another devq has just made it
		if _, listErr := s.list(); listErr == nil && s.release != nil {
			return nil
		}
	}
	if err != nil {
		return err
	}
	s.release = r
	return nil
}

func (s *Store) rename(id int64, name string) error {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return err
	}
	return s.call(http.MethodPatch, s.at("/releases/assets/%d", id), bytes.NewReader(body), int64(len(body)), nil)
}

func (s *Store) delete(id int64) error {
	err := s.call(http.MethodDelete, s.at("/releases/assets/%d", id), nil, 0, nil)
	if refusedWith(err, http.StatusNotFound) {
		return nil
	}
	return err
}

func (s *Store) at(path string, args ...any) *url.URL {
	return s.api.JoinPath(fmt.Sprintf(path, args...))
}

// call makes one request and reads its JSON answer into out.
func (s *Store) call(method string, to *url.URL, body io.Reader, size int64, out any) error {
	answer, stop, err := s.open(method, to, body, size, "application/vnd.github+json")
	if err != nil {
		return err
	}
	defer stop()
	if out == nil {
		return nil
	}
	return json.NewDecoder(answer).Decode(out)
}

// client keeps the token from the storage address that GitHub redirects to.
var client = &http.Client{CheckRedirect: func(next *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	if next.URL.Host != via[0].URL.Host {
		next.Header.Del("Authorization")
	}
	return nil
}}

// open makes one request and returns the body of a good answer. Call stop at
// the end. It gives up only when nothing moves, as a build may take long.
func (s *Store) open(method string, to *url.URL, body io.Reader, size int64, accept string) (_ io.Reader, stop func(), err error) {
	ctx, cancel := context.WithCancelCause(context.Background())
	timer := time.AfterFunc(stall, func() { cancel(fmt.Errorf("nothing moved for %v", stall)) })
	broken := func(err error) error {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return Unreachable{err}
	}
	defer func() {
		if err != nil {
			timer.Stop()
			cancel(nil)
		}
	}()
	if body != nil {
		body = moving{body, timer, func(err error) error { return err }}
	}
	in, err := http.NewRequestWithContext(ctx, method, to.String(), body)
	if err != nil {
		return nil, nil, err
	}
	if body != nil {
		in.ContentLength = size
		in.Header.Set("Content-Type", "application/octet-stream")
	}
	in.Header.Set("Accept", accept)
	in.Header.Set("Authorization", "Bearer "+s.token)
	in.Header.Set("User-Agent", "devq")
	in.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	out, err := client.Do(in)
	if err != nil {
		var wrapped *url.Error // it repeats the address, which may be signed
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return nil, nil, broken(err)
	}
	if out.StatusCode >= 300 {
		defer out.Body.Close()
		return nil, nil, answer{out.StatusCode, reason(out.Body)}
	}
	return moving{out.Body, timer, broken}, func() {
		timer.Stop()
		cancel(nil)
		out.Body.Close()
	}, nil
}

// moving puts off the timer with each read.
type moving struct {
	io.Reader
	timer *time.Timer
	wrap  func(error) error
}

func (m moving) Read(p []byte) (int, error) {
	n, err := m.Reader.Read(p)
	m.timer.Reset(stall)
	if err != nil && err != io.EOF {
		err = m.wrap(err)
	}
	return n, err
}

// reason is what an error answer says, short.
func reason(body io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(body, 4096))
	if err != nil {
		return "no reason, " + err.Error()
	}
	var said struct {
		Message string
		Errors  []struct{ Code, Message string }
	}
	if json.Unmarshal(data, &said) != nil || said.Message == "" {
		return fmt.Sprintf("%.200q", data)
	}
	for _, e := range said.Errors {
		said.Message += ", " + strings.TrimSpace(e.Code+" "+e.Message)
	}
	return said.Message
}
