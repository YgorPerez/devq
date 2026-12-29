package test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

// archive is a ZIP file with these entries, name then content.
func archive(t *testing.T, entries ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for i := 0; i < len(entries); i += 2 {
		f, err := z.Create(entries[i])
		if err == nil {
			_, err = f.Write([]byte(entries[i+1]))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// apk is an app whose content depends on version.
func apk(t *testing.T, version string) []byte {
	t.Helper()
	return archive(t, "AndroidManifest.xml", version, "classes.dex", strings.Repeat(version, 5000))
}

// save writes a file in a new folder and returns its path.
func save(t *testing.T, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func sum(content []byte) string { return fmt.Sprintf("%x", sha256.Sum256(content)) }

func sameFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	} else if !bytes.Equal(got, want) {
		t.Errorf("%s has %d other bytes, want %d", path, len(got), len(want))
	}
}

// attach queues a request with these files and returns its id.
func attach(t *testing.T, m *devqtest.Machine, with fields, paths ...string) string {
	t.Helper()
	args := []string{"submit", "-"}
	for _, path := range paths {
		args = append(args, "--file", path)
	}
	return strings.TrimSpace(m.OKInput(valid(with), args...))
}

func noDrafts(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestTheKeeperGetsTheAttachedFiles(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	app, bundle := apk(t, "one"), archive(t, "run.sh", "echo hi", "data/case.json", "{}")
	id := attach(t, w.Machine("demo-note"), fields{"build": nil}, save(t, "app.apk", app), save(t, "steps.zip", bundle))

	win := w.Machine("WIN")
	if build, _ := show(t, win, id)["build"].(map[string]any); build["apk_sha256"] != sum(app) {
		t.Errorf("build is %v, want the attached APK", build)
	}
	dir := filepath.Join(t.TempDir(), "new")
	out := win.OK("download", id, "--to", dir)
	contains(t, out, filepath.Join(dir, "app.apk"), filepath.Join(dir, "steps.zip"))
	sameFile(t, filepath.Join(dir, "app.apk"), app)
	sameFile(t, filepath.Join(dir, "steps.zip"), bundle)

	again := win.OK("download", id, "--to", dir)
	if again != out {
		t.Errorf("a repeated download printed %q, want %q", again, out)
	}
	for _, path := range strings.Fields(win.OK("download", id)) {
		if !filepath.IsAbs(path) {
			t.Errorf("%q is not a full path", path)
		}
	}
	if gh.Uploads() != 2 {
		t.Errorf("%d uploads, want 2", gh.Uploads())
	}
}

func TestAFileIsUploadedOncePerContent(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	app := apk(t, "one")
	attach(t, w.Machine("demo-note"), runs(app), save(t, "app.apk", app))
	second := attach(t, w.Machine("WIN"), runs(app), save(t, "renamed.apk", app))
	third := queue(t, w.Machine("WIN"), runs(app)) // names the APK, brings no file
	if gh.Uploads() != 1 || len(gh.Assets()) != 1 {
		t.Errorf("%d uploads and %d files, want 1", gh.Uploads(), len(gh.Assets()))
	}
	dir := t.TempDir()
	w.Machine("WIN").OK("download", second, "--to", dir)
	sameFile(t, filepath.Join(dir, "renamed.apk"), app)
	dir = t.TempDir()
	w.Machine("WIN").OK("download", third, "--to", dir)
	sameFile(t, filepath.Join(dir, sum(app)[:12]+".apk"), app)
}

// runs names the APK a request runs on.
func runs(app []byte) fields { return fields{"build": fields{"apk_sha256": sum(app)}} }

func TestSubmitRefusesABuildThatIsNowhere(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	app := apk(t, "one")
	missing := []string{"build.apk_sha256", sum(app), "--file"}
	refused(t, win.RunInput(valid(runs(app)), "submit", "-"), 2, missing...)
	script := save(t, "run.sh", []byte("echo hi"))
	refused(t, win.RunInput(valid(runs(app)), "submit", "-", "--file", script), 2, missing...)
	if w.Head() != "" || gh.Uploads() > 0 {
		t.Error("a refused request reached the queue or GitHub")
	}
	id := attach(t, win, runs(app), save(t, "app.apk", app))
	queue(t, win, runs(app))
	win.OK("cancel", id)
	queue(t, win, runs(app)) // the second request still keeps it
	win.OK("cancel", "2")
	win.OK("cancel", "3")
	refused(t, win.RunInput(valid(runs(app)), "submit", "-"), 2, missing...)

	id = queue(t, win, nil)
	refused(t, win.Run("download", id), 1, "no files")
}

func TestSubmitRefusesAScriptThatIsNotAttached(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.GitHub()
	win := w.Machine("WIN")
	alone := save(t, "run.sh", []byte("echo hi"))
	bundle := save(t, "steps.zip", archive(t, "tests/run.sh", "echo hi", "tests/data.json", "{}"))
	ask := func(script string) string {
		return valid(fields{"steps": nil, "script": script, "build": fields{"installed": true}})
	}
	refused(t, win.RunInput(ask("run.sh --all"), "submit", "-"), 2, `script: "run.sh" is missing`, "--file")
	refused(t, win.RunInput(ask("other.sh"), "submit", "-", "--file", alone), 2, `"other.sh"`)
	refused(t, win.RunInput(ask("tests/data.json"), "submit", "-", "--file", bundle), 2, "data.json")
	win.OKInput(ask("./run.sh --all"), "submit", "-", "--file", alone)
	win.OKInput(ask("tests/run.sh"), "submit", "-", "--file", bundle)
}

func TestAFileNoOpenRequestUsesIsDeleted(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	one, two := apk(t, "one"), apk(t, "two")
	attach(t, win, runs(one), save(t, "app.apk", one))
	attach(t, win, runs(one), save(t, "app.apk", one))
	attach(t, win, runs(two), save(t, "app.apk", two))
	names := func(want ...string) {
		t.Helper()
		var got []string
		for _, a := range gh.Assets() {
			got = append(got, a.Name)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("GitHub holds %v, want %v", got, want)
		}
	}
	win.OK("next", "--device", "tcl")
	win.OKInput(measured, "finish", "1", "done", "--result", "-")
	names(sum(one), sum(two))
	win.OK("finish", "2", "returned", "--reason", "not needed") // it was in the same batch
	names(sum(two))
	win.OK("cancel", "3")
	names()
}

func TestAPausedRequestKeepsItsFiles(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	app := apk(t, "one")
	path := save(t, "app.apk", app)
	attach(t, win, runs(app), path)
	attach(t, win, runs(app), path)
	win.OK("next", "--device", "tcl")
	win.OKInput(`{"runs": 3}`, "pause", "1", "--progress", "-")
	if s := show(t, win, "1")["state"]; s != "paused" {
		t.Fatalf("request 1 is %v", s)
	}
	win.OK("cancel", "2")
	w.Now = w.Now.Add(48 * time.Hour)
	win.OK("clean")
	dir := t.TempDir()
	win.OK("download", "1", "--to", dir)
	sameFile(t, filepath.Join(dir, "app.apk"), app)
	win.OK("cancel", "1")
	if left := gh.Assets(); len(left) > 0 {
		t.Errorf("left behind: %v", left[0].Name)
	}
}

func TestCleanDeletesWhatInterruptedCommandsLeft(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	one, two, three := apk(t, "one"), apk(t, "two"), apk(t, "three")
	old := w.Now.Add(-48 * time.Hour)
	attach(t, win, runs(one), save(t, "app.apk", one))
	gh.Put(sum(two), two, old)
	gh.Put("uploading-abc", one, old)
	gh.Put("deleting-"+sum(two)+"-4", two, old)
	gh.Put(sum(three), three, w.Now) // its submit may be about to queue the request
	gh.Put("uploading-def", three, w.Now)
	gh.Put("notes.txt", []byte("not ours"), old)
	contains(t, win.OK("clean"), "3")
	var got []string
	for _, a := range gh.Assets() {
		got = append(got, a.Name)
	}
	want := []string{sum(one), sum(three), "uploading-def", "notes.txt"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("GitHub holds %v, want %v", got, want)
	}
}

func TestCleanKeepsEverythingWhileARequestCannotBeRead(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	app := apk(t, "one")
	attach(t, win, runs(app), save(t, "app.apk", app))
	w.Commit("requests/2.json", `{"format": 2, "id": 2}`)
	r := win.Run("cancel", "1")
	refused(t, r, 0, "request 1", "requests/2.json")
	refused(t, win.Run("clean"), 1, "requests/2.json")
	if len(gh.Assets()) != 1 {
		t.Error("a file was deleted")
	}
}

// The usual next step after a result is another request with the same build,
// while the keeper still cleans up.
func TestAFileUsedAgainDuringTheCleanUpStays(t *testing.T) {
	t.Parallel()
	for _, moment := range []string{"PATCH", "DELETE"} {
		t.Run(moment, func(t *testing.T) {
			t.Parallel()
			w := devqtest.New(t)
			gh := w.GitHub()
			win, note := w.Machine("WIN"), w.Machine("demo-note")
			app := apk(t, "one")
			path := save(t, "app.apk", app)
			attach(t, win, runs(app), path)
			hit := false
			gh.Before = func(method, _ string) {
				if method == moment && !hit {
					hit = true
					attach(t, note, runs(app), path)
				}
			}
			win.OK("cancel", "1")
			if !hit {
				t.Fatal("the clean-up did not get that far")
			}
			gh.Before = nil
			dir := t.TempDir()
			win.OK("download", "2", "--to", dir)
			sameFile(t, filepath.Join(dir, "app.apk"), app)
			win.OK("cancel", "2")
			if left := gh.Assets(); len(left) > 0 {
				t.Errorf("left behind: %v", left[0].Name)
			}
		})
	}
}

func TestOnlyBuildsAndScriptsGoToGitHub(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	recording := []byte("\x00\x00\x00\x18ftypmp42 private")
	for name, c := range map[string]struct {
		path  string
		wants []string
	}{
		"recording":             {save(t, "run.mp4", recording), []string{"run.mp4", "never go to GitHub"}},
		"log":                   {save(t, "logcat.txt", []byte("private")), []string{"logcat.txt", "never go to GitHub"}},
		"data without a script": {save(t, "logcat.json", []byte("{}")), []string{"logcat.json", "never go to GitHub"}},
		"recording as APK":      {save(t, "run.apk", recording), []string{"run.apk", "not an APK"}},
		"archive as APK":        {save(t, "run.apk", archive(t, "run.mp4", "private")), []string{"AndroidManifest.xml"}},
		"recording as script":   {save(t, "run.sh", recording), []string{"run.sh", "not a text"}},
		"recording in a bundle": {save(t, "b.zip", archive(t, "run.sh", "x", "out/run.mp4", "private")), []string{"out/run.mp4", "never go to GitHub"}},
		"log in a bundle":       {save(t, "b.zip", archive(t, "run.sh", "x", "LOG.TXT", "private")), []string{"LOG.TXT"}},
		"disguised in a bundle": {save(t, "b.zip", archive(t, "run.sh", string(recording))), []string{"run.sh", "not a text"}},
		"archive in a bundle":   {save(t, "b.zip", archive(t, "in.zip", "x")), []string{"in.zip"}},
		"path in a bundle":      {save(t, "b.zip", archive(t, "../run.sh", "x")), []string{"../run.sh"}},
		"empty":                 {save(t, "app.apk", nil), []string{"app.apk", "empty"}},
		"absent":                {filepath.Join(t.TempDir(), "gone.apk"), []string{"gone.apk"}},
		"odd name":              {save(t, "my app.apk", apk(t, "one")), []string{"my app.apk", "rename"}},
		"reserved name":         {save(t, "x", nil) + "/../con.apk", []string{"con.apk"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := win.RunInput(valid(nil), "submit", "-", "--file", c.path)
			if r.Code != 1 && r.Code != 2 {
				t.Errorf("exit %d", r.Code)
			}
			contains(t, r.Stderr, c.wants...)
		})
	}
	app := apk(t, "one")
	refused(t, win.RunInput(valid(runs([]byte("another"))), "submit", "-", "--file", save(t, "app.apk", app)), 2, "build.apk_sha256", sum(app))
	refused(t, win.RunInput(valid(runs(app)), "submit", "-", "--file", save(t, "app.apk", app), "--file", save(t, "APP.apk", app)), 2, "APP.apk")
	refused(t, win.RunInput(valid(fields{"build": nil}), "submit", "-", "--file", save(t, "a.apk", app), "--file", save(t, "b.apk", apk(t, "two"))), 2, "build")
	refused(t, win.RunInput(valid(fields{"follows": 9, "build": nil}), "submit", "-", "--file", save(t, "app.apk", app)), 2, "follows")
	if calls := gh.Calls(); len(calls) > 0 || w.Head() != "" {
		t.Errorf("GitHub was called: %v", calls)
	}
}

func TestAnInterruptedTransferIsReportedAndCanBeRepeated(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	gh := w.GitHub()
	win := w.Machine("WIN")
	app := apk(t, "one")
	path := save(t, "app.apk", app)
	gh.Cut = true
	r := win.RunInput(valid(runs(app)), "submit", "-", "--file", path)
	refused(t, r, 3, "app.apk", "nothing was queued", "again")
	if w.Head() != "" || len(gh.Assets()) > 0 {
		t.Error("the queue or GitHub changed")
	}
	if strings.Contains(r.Stderr, devqtest.GitHubToken) {
		t.Error("devq printed the token")
	}
	gh.Cut = false
	id := attach(t, win, runs(app), path)

	dir := t.TempDir()
	gh.Cut = true
	refused(t, win.Run("download", id, "--to", dir), 3, "app.apk", "again")
	noDrafts(t, dir)
	gh.Cut, gh.Damage = false, true
	refused(t, win.Run("download", id, "--to", dir), 1, "app.apk", "SHA-256")
	noDrafts(t, dir)
	gh.Damage = false
	win.OK("download", id, "--to", dir)
	sameFile(t, filepath.Join(dir, "app.apk"), app)
}

func TestDownloadOverwritesNothingAndStaysInItsFolder(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	w.GitHub()
	win := w.Machine("WIN")
	app := apk(t, "one")
	id := attach(t, win, runs(app), save(t, "app.apk", app))
	mine := save(t, "app.apk", []byte("mine"))
	refused(t, win.Run("download", id, "--to", filepath.Dir(mine)), 1, mine, "another content")
	sameFile(t, mine, []byte("mine"))

	good := win.OK("show", id, "--raw")
	var hostile []string
	names := []string{"../app.apk", "..", `a\\b.apk`, "/app.apk", "C:app.apk", "nul", `a\nb`}
	for i, name := range names {
		n := fmt.Sprint(i + 2)
		text := strings.Replace(good, `"app.apk"`, `"`+name+`"`, 1)
		hostile = append(hostile, "requests/"+n+".json", strings.Replace(text, `"id": 1`, `"id": `+n, 1))
	}
	w.Commit(hostile...)
	for i := range names {
		n := fmt.Sprint(i + 2)
		refused(t, win.Run("download", n, "--to", t.TempDir()), 1, "requests/"+n+".json", "file name")
	}
}

func TestAQueueWithoutAPlaceForFilesSaysSo(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	app := apk(t, "one")
	refused(t, w.Machine("WIN").RunInput(valid(runs(app)), "submit", "-", "--file", save(t, "app.apk", app)), 1, "no place for files")
}
