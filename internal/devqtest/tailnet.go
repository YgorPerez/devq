package devqtest

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// JoinTailnet gives the machine a fake tailscale. Files sent to it land in its
// Inbox under free names, as on Windows in the Downloads folder.
func (m *Machine) JoinTailnet() {
	m.w.T.Helper()
	if err := os.MkdirAll(m.Inbox(), 0o700); err != nil {
		m.w.T.Fatal(err)
	}
	m.Env = append(m.Env, "DEVQ_INBOX="+m.Inbox(), "DEVQ_TAILSCALE_SOCKET=")
}

// JoinTailnetOnLinux is JoinTailnet for a machine whose Tailscale service
// keeps the files until somebody asks for them.
func (m *Machine) JoinTailnetOnLinux() {
	t := m.w.T
	t.Helper()
	m.JoinTailnet()
	dir, err := os.MkdirTemp("", "ts") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(m.localAPI)}}
	server.Start()
	t.Cleanup(server.Close)
	m.Env = append(m.Env, "DEVQ_TAILSCALE_SOCKET="+socket, "DEVQ_INBOX="+filepath.Join(dir, "none"))
}

func (m *Machine) localAPI(out http.ResponseWriter, in *http.Request) {
	if _, err := os.Stat(m.log("operator") + ".missing"); err == nil {
		http.Error(out, "file access denied", http.StatusForbidden)
		return
	}
	name, ok := strings.CutPrefix(in.URL.EscapedPath(), "/localapi/v0/files/")
	name, err := url.PathUnescape(name)
	if !ok || err != nil || in.Host != "local-tailscaled.sock" {
		http.Error(out, "misconfigured", http.StatusBadRequest)
		return
	}
	if name == "" {
		type waiting struct {
			Name string
			Size int64
		}
		var list []waiting // null when empty, as the real one
		entries, err := os.ReadDir(m.Inbox())
		if err != nil {
			m.w.T.Error(err)
		}
		for _, e := range entries {
			if info, err := e.Info(); err == nil {
				list = append(list, waiting{e.Name(), info.Size()})
			}
		}
		json.NewEncoder(out).Encode(list)
		return
	}
	path := filepath.Join(m.Inbox(), filepath.Base(name))
	if in.Method == http.MethodDelete {
		if err := os.Remove(path); err != nil {
			http.Error(out, err.Error(), http.StatusInternalServerError)
			return
		}
		out.WriteHeader(http.StatusNoContent)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(out, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	io.Copy(out, f)
}

// Inbox is the folder where files sent to the machine land.
func (m *Machine) Inbox() string { return filepath.Join(m.w.dir, "tailnet", m.Name) }

// GoOffline takes the machine off the tailnet and returns what brings it back.
func (m *Machine) GoOffline() (restore func()) {
	m.w.T.Helper()
	mark := m.Inbox() + ".offline"
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		m.w.T.Fatal(err)
	}
	return func() {
		if err := os.Remove(mark); err != nil {
			m.w.T.Fatal(err)
		}
	}
}

// Waiting returns the names of the files in the machine's Inbox.
func (m *Machine) Waiting() []string {
	m.w.T.Helper()
	entries, err := os.ReadDir(m.Inbox())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.w.T.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TailscaleCalls returns one line per call the machine's fake tailscale received.
func (m *Machine) TailscaleCalls() []string { return m.calls("tailscale") }

// NotOperator makes the Tailscale service refuse this user its inbox.
func (m *Machine) NotOperator() (restore func()) {
	m.w.T.Helper()
	path := m.log("operator") + ".missing"
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		m.w.T.Fatal(err)
	}
	return func() { os.Remove(path) }
}
