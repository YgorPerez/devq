package taildrop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Arrived is one of devq's files on this machine that nobody has taken yet.
type Arrived struct {
	SHA256 string // by its name; the content may differ
	Size   int64
	Open   func() (io.ReadCloser, error)
	Remove func() error
}

// A second copy gets a number, as in "name (1)".
var ours = regexp.MustCompile(`^devq-([1-9][0-9]*)-([0-9a-f]{64})(?: ?\([0-9]+\))?$`)

// List returns the files that arrived for that request. It looks in the folder
// where the Tailscale app puts what it receives, which is Downloads, and in the
// inbox of the Tailscale service, where files wait on Linux. DEVQ_INBOX and
// DEVQ_TAILSCALE_SOCKET replace the two. An empty one is not looked at.
func List(request int) ([]Arrived, error) {
	folder, set := os.LookupEnv("DEVQ_INBOX")
	if !set {
		var err error
		if folder, err = downloads(); err != nil {
			return nil, fmt.Errorf("cannot find the Downloads folder, set DEVQ_INBOX: %w", err)
		}
	}
	socket, set := os.LookupEnv("DEVQ_TAILSCALE_SOCKET")
	if !set {
		socket = defaultSocket
	}
	var found []Arrived
	if folder != "" {
		some, err := inFolder(folder, request)
		if err != nil {
			return nil, err
		}
		found = some
	}
	if socket != "" {
		some, err := service(socket).list(request)
		if err != nil {
			return nil, fmt.Errorf("cannot look in Tailscale's inbox: %w", err)
		}
		found = append(found, some...)
	}
	return found, nil
}

// match returns the SHA-256 in the name of a file for that request.
func match(name string, request int) (string, bool) {
	m := ours.FindStringSubmatch(name)
	if m == nil || m[1] != strconv.Itoa(request) {
		return "", false
	}
	return m[2], true
}

func inFolder(folder string, request int) ([]Arrived, error) {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []Arrived
	for _, e := range entries {
		sha256, ok := match(e.Name(), request)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		path := filepath.Join(folder, e.Name())
		found = append(found, Arrived{sha256, info.Size(),
			func() (io.ReadCloser, error) { return os.Open(path) },
			func() error { return os.Remove(path) }})
	}
	return found, nil
}

// service is the local API of the Tailscale service, at the path of its
// socket. "tailscale file get" would empty the whole inbox, the API takes one
// file at a time.
type service string

func (s service) list(request int) ([]Arrived, error) {
	body, err := s.call(http.MethodGet, "")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var waiting []struct {
		Name string
		Size int64
	}
	if err := json.NewDecoder(body).Decode(&waiting); err != nil {
		return nil, err
	}
	var found []Arrived
	for _, w := range waiting {
		if sha256, ok := match(w.Name, request); ok {
			found = append(found, Arrived{sha256, w.Size,
				func() (io.ReadCloser, error) { return s.call(http.MethodGet, w.Name) },
				func() error {
					body, err := s.call(http.MethodDelete, w.Name)
					if err != nil {
						return err
					}
					return body.Close()
				}})
		}
	}
	return found, nil
}

func (s service) call(method, name string) (io.ReadCloser, error) {
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: time.Minute,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", string(s))
		},
	}}
	in, err := http.NewRequest(method, "http://local-tailscaled.sock/localapi/v0/files/"+url.PathEscape(name), nil)
	if err != nil {
		return nil, err
	}
	out, err := client.Do(in)
	if err != nil {
		return nil, err
	}
	if out.StatusCode < 300 {
		return out.Body, nil
	}
	defer out.Body.Close()
	said, err := io.ReadAll(io.LimitReader(out.Body, 500))
	if err != nil {
		return nil, err
	}
	err = fmt.Errorf("%s: %s", out.Status, strings.TrimSpace(string(said)))
	if out.StatusCode == http.StatusForbidden {
		err = fmt.Errorf("%w (this user must be Tailscale's operator: sudo tailscale set --operator=$USER)", err)
	}
	return nil, err
}
