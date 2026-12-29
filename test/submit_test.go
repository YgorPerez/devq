package test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestMain(m *testing.M) { devqtest.Main(m) }

// fields is a request as a caller writes it.
type fields map[string]any

// valid returns a complete request, changed by with. A nil value removes the field.
func valid(with fields) string {
	f := fields{
		"device":    "tcl",
		"requester": "filmes, ticket 12, first server",
		"purpose":   "time to first frame",
		"build":     fields{"installed": true},
		"setup":     "finder signed in",
		"steps":     []string{"open the app", "play the first video"},
		"measure":   []string{"milliseconds to first frame"},
		"minutes":   15,
	}
	maps.Copy(f, with)
	maps.DeleteFunc(f, func(_ string, v any) bool { return v == nil })
	out, err := json.Marshal(f)
	if err != nil {
		panic(err)
	}
	return string(out)
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func refused(t *testing.T, r devqtest.Result, code int, wants ...string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("exit %d, want %d\n%s%s", r.Code, code, r.Stdout, r.Stderr)
	}
	contains(t, r.Stderr, wants...)
}

func TestSubmitListsEverythingMissing(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	r := w.Machine("WIN").RunInput(`{}`, "submit", "-")
	refused(t, r, 2, "device", "requester", "purpose", "build", "setup", "steps", "measure", "minutes")
	if w.Head() != "" {
		t.Error("a refused request reached the queue")
	}
}

func TestSubmitListsEveryUnusableField(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	for name, c := range map[string]struct {
		with  fields
		wants []string
	}{
		"several at once": {
			fields{"device": "toaster", "minutes": 0, "steps": nil, "urgency": "now", "colour": "red", "purpose": " "},
			[]string{"toaster", "firestick, firestick2, redmi, tcl", "minutes", "steps", "urgency", "colour", "purpose"},
		},
		"wrong types":            {fields{"minutes": "ten", "steps": "open", "unbroken": 1}, []string{"minutes", "steps", "unbroken"}},
		"urgent without reason":  {fields{"urgency": "urgent"}, []string{"urgency_reason"}},
		"owner without reason":   {fields{"urgency": "owner"}, []string{"urgency_reason"}},
		"two builds":             {fields{"build": fields{"installed": true, "page": "https://example.com"}}, []string{"build"}},
		"short hash":             {fields{"build": fields{"apk_sha256": "abc"}}, []string{"build.apk_sha256"}},
		"odd page":               {fields{"build": fields{"page": "example"}}, []string{"build.page"}},
		"unknown build field":    {fields{"build": fields{"apk": "x"}}, []string{"build", "apk"}},
		"login in the page":      {fields{"build": fields{"page": "https://me:pw@example.com"}}, []string{"build.page"}},
		"steps and script":       {fields{"script": "run.sh"}, []string{"steps", "script"}},
		"same device twice":      {fields{"second_device": "tcl"}, []string{"second_device"}},
		"unknown second device":  {fields{"second_device": "toaster"}, []string{"second_device"}},
		"short release commit":   {fields{"release_commit": "abc123"}, []string{"release_commit"}},
		"release without more":   {fields{"release_commit": strings.Repeat("ab", 20)}, []string{"release_lock", "release_notes"}},
		"release without commit": {fields{"release_lock": "ticket 1"}, []string{"release_commit"}},
		"the Owner's release":    {fields{"release_commit": strings.Repeat("ab", 20), "release_lock": "owner", "release_notes": []string{"new"}}, []string{"release_lock"}},
		"another format":         {fields{"format": 99}, []string{"format"}},
		"fields the queue owns":  {fields{"id": 4, "state": "done"}, []string{"id", "state"}},
		"an empty thing to do":   {fields{"steps": []string{""}, "measure": []string{}}, []string{"steps", "measure"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refused(t, w.Machine("WIN").RunInput(valid(c.with), "submit", "-"), 2, c.wants...)
		})
	}
	t.Run("not JSON", func(t *testing.T) {
		t.Parallel()
		refused(t, w.Machine("WIN").RunInput("hello", "submit", "-"), 2, "JSON")
	})
}
