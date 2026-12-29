package devqtest

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Server is the world's remote behind a login, as GitHub serves it. It listens
// on this machine only.
type Server struct {
	URL    string
	mu     sync.Mutex
	logins []string
}

// Serve puts the remote behind HTTP. Only this token, with any user name, may
// read or write. Machines keep using the path unless their Env says otherwise.
func (w *World) Serve(token string) *Server {
	w.T.Helper()
	w.Git("config", "http.receivepack", "true")
	backend := &cgi.Handler{
		Path: filepath.Join(w.git("--exec-path"), exe("git-http-backend")),
		Env: []string{
			"GIT_PROJECT_ROOT=" + filepath.Dir(w.Remote), "GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_GLOBAL=" + gitConf, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH"),
		},
	}
	s := &Server{}
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
		user, password, given := in.BasicAuth()
		if given {
			s.mu.Lock()
			s.logins = append(s.logins, user+":"+password)
			s.mu.Unlock()
		}
		if password != token {
			out.Header().Set("WWW-Authenticate", `Basic realm="queue"`)
			http.Error(out, "sign in", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(out, in)
	}))
	w.T.Cleanup(server.Close)
	s.URL = server.URL + "/" + filepath.Base(w.Remote)
	return s
}

// Host is the server's address as gh is asked about it.
func (s *Server) Host() string {
	return strings.Split(strings.TrimPrefix(s.URL, "http://"), "/")[0]
}

// Logins returns every user:password the server was given.
func (s *Server) Logins() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.logins...)
}
