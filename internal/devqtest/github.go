package devqtest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHubToken is what a machine's fake gh prints once its world has a GitHub.
const GitHubToken = "gho_filesMadeUpForThisTest"

// Asset is one file of the fake GitHub release.
type Asset struct {
	ID        int       `json:"id"`
	Name      string    `json:"name"`
	State     string    `json:"state"`
	Size      int       `json:"size"`
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Content   []byte    `json:"-"`
}

// GitHub is the part of GitHub's release API that devq uses. It listens on
// this machine only and serves downloads from a second address, as the real
// one does, where the token must not appear.
type GitHub struct {
	// Before, when set, sees each call before it is served. It may run devq.
	Before func(method, path string)
	// Cut makes uploads and downloads break in the middle.
	Cut bool
	// Damage changes a byte of each download.
	Damage bool

	w        *World
	url      string
	mu       sync.Mutex
	released bool
	assets   []*Asset
	last     int
	calls    []string
	bodies   []byte
}

// GitHub gives the world a fake GitHub that every machine uses from here on.
func (w *World) GitHub() *GitHub {
	w.T.Helper()
	g := &GitHub{w: w}
	storage := httptest.NewServer(http.HandlerFunc(g.storage))
	api := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) { g.serve(out, in, storage.URL) }))
	w.T.Cleanup(storage.Close)
	w.T.Cleanup(api.Close)
	g.url = api.URL
	w.Env = append(w.Env, "DEVQ_GITHUB_API="+api.URL+"/repos/o/r", "FAKE_GH_TOKEN="+GitHubToken)
	return g
}

// Assets returns the stored files, oldest first.
func (g *GitHub) Assets() []Asset {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []Asset
	for _, a := range g.assets {
		out = append(out, *a)
	}
	return out
}

// Put stores a file directly, as an interrupted devq may have left it.
func (g *GitHub) Put(name string, content []byte, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.released = true
	g.put(name, content, at)
}

// Calls returns "METHOD path" of each call so far.
func (g *GitHub) Calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// Received returns every byte sent to GitHub in names and bodies.
func (g *GitHub) Received() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(g.calls, "\n") + string(g.bodies)
}

// Uploads counts the uploads so far.
func (g *GitHub) Uploads() int {
	n := 0
	for _, call := range g.Calls() {
		if strings.HasPrefix(call, "POST /upload") {
			n++
		}
	}
	return n
}

func (g *GitHub) put(name string, content []byte, at time.Time) *Asset {
	g.last++
	a := &Asset{ID: g.last, Name: name, State: "uploaded", Size: len(content),
		Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(content)), CreatedAt: at, UpdatedAt: at, Content: content}
	g.assets = append(g.assets, a)
	return a
}

func (g *GitHub) named(name string) bool {
	return slices.ContainsFunc(g.assets, func(a *Asset) bool { return a.Name == name })
}

func (g *GitHub) serve(out http.ResponseWriter, in *http.Request, storage string) {
	call := in.Method + " " + in.URL.RequestURI()
	if g.Before != nil {
		g.Before(in.Method, in.URL.Path)
	}
	if g.Cut && in.Method == http.MethodPost && in.URL.Path == "/upload" {
		io.CopyN(io.Discard, in.Body, 10)
		panic(http.ErrAbortHandler)
	}
	body, err := io.ReadAll(in.Body)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
	g.bodies = append(g.bodies, body...)
	answer := func(code int, v any) {
		out.WriteHeader(code)
		if v != nil {
			json.NewEncoder(out).Encode(v)
		}
	}
	refuse := func(code int, message string) {
		answer(code, map[string]any{"message": message, "errors": []map[string]string{{"code": message}}})
	}
	if err != nil {
		refuse(400, err.Error())
		return
	}
	if in.Header.Get("Authorization") != "Bearer "+GitHubToken {
		refuse(401, "Bad credentials")
		return
	}
	release := map[string]any{"id": 5, "upload_url": g.url + "/upload{?name,label}"}
	path := strings.TrimPrefix(in.URL.Path, "/repos/o/r")
	id, _ := strconv.Atoi(strings.TrimPrefix(path, "/releases/assets/"))
	i := slices.IndexFunc(g.assets, func(a *Asset) bool { return a.ID == id })
	switch {
	case path == "/releases/tags/files" && g.released:
		answer(200, release)
	case path == "/releases" && in.Method == http.MethodPost:
		g.released = true
		answer(201, release)
	case path == "/releases/5/assets":
		size, _ := strconv.Atoi(in.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(in.URL.Query().Get("page"))
		from := min((page-1)*size, len(g.assets))
		answer(200, append([]*Asset{}, g.assets[from:min(from+size, len(g.assets))]...))
	case path == "/upload":
		name := in.URL.Query().Get("name")
		if g.named(name) {
			refuse(422, "already_exists")
			return
		}
		answer(201, g.put(name, body, g.w.Now))
	case i < 0:
		refuse(404, "Not Found")
	case in.Method == http.MethodDelete:
		g.assets = slices.Delete(g.assets, i, i+1)
		answer(204, nil)
	case in.Method == http.MethodPatch:
		var to struct{ Name string }
		if err := json.Unmarshal(body, &to); err != nil {
			refuse(400, err.Error())
		} else if g.named(to.Name) {
			refuse(422, "already_exists")
		} else {
			g.assets[i].Name, g.assets[i].UpdatedAt = to.Name, g.w.Now
			answer(200, g.assets[i])
		}
	case in.Header.Get("Accept") == "application/octet-stream":
		http.Redirect(out, in, fmt.Sprintf("%s/%d", storage, id), http.StatusFound)
	default:
		answer(200, g.assets[i])
	}
}

func (g *GitHub) storage(out http.ResponseWriter, in *http.Request) {
	if in.Header.Get("Authorization") != "" {
		g.w.T.Error("the token was sent on to the storage address")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range g.assets {
		if in.URL.Path != fmt.Sprintf("/%d", a.ID) {
			continue
		}
		content := slices.Clone(a.Content)
		if g.Damage {
			content[len(content)/2] ^= 1
		}
		out.Header().Set("Content-Length", strconv.Itoa(len(content)))
		if g.Cut {
			out.Write(content[:len(content)/2])
			panic(http.ErrAbortHandler)
		}
		out.Write(content)
		return
	}
	http.NotFound(out, in)
}
