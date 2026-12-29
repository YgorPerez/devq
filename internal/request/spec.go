// Package request holds the format of a request: what a caller asks for, what
// the queue adds to it, and which state may follow which.
package request

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/YgorPerez/devq/internal/device"
)

// Format is the version of the request format this program reads and writes.
const Format = 1

// Urgency says how early a request goes.
type Urgency string

const (
	Owner  Urgency = "owner"
	Urgent Urgency = "urgent"
	Normal Urgency = "normal"
)

// Spec is what the caller of submit writes.
type Spec struct {
	Requirements  *Requirements `json:"requirements,omitempty"`
	Format        int           `json:"format"`
	Device        string        `json:"device"`
	SecondDevice  string        `json:"second_device,omitempty"`
	Requester     string        `json:"requester"`
	Purpose       string        `json:"purpose"`
	Build         Build         `json:"build"`
	Setup         string        `json:"setup"`
	Steps         []string      `json:"steps,omitempty"`
	Script        string        `json:"script,omitempty"`
	Measure       []string      `json:"measure"`
	Apps          []string      `json:"apps,omitempty"` // the packages the test opens
	Minutes       int           `json:"minutes"`
	Unbroken      bool          `json:"unbroken,omitempty"`
	Quiet         bool          `json:"quiet,omitempty"` // nothing looks at the device during the run
	Urgency       Urgency       `json:"urgency"`
	UrgencyReason string        `json:"urgency_reason,omitempty"`
	ReleaseCommit string        `json:"release_commit,omitempty"`
	ReleaseLock   string        `json:"release_lock,omitempty"`  // the name that holds the release lock
	ReleaseNotes  []string      `json:"release_notes,omitempty"` // what is new, for those who use the app
	Follows       int           `json:"follows,omitempty"`
}

// Build is what the test runs on. Exactly one field is set.
type Build struct {
	APK       string `json:"apk_sha256,omitempty"`
	Page      string `json:"page,omitempty"`
	Installed bool   `json:"installed,omitempty"`
}

// Pool returns eligible alternatives until a keeper claims this request.
func (s Spec) Pool() []string {
	switch s.Device {
	case "tv":
		return []string{"firestick", "firestick2", "tcl"}
	case "firetv":
		return []string{"firestick", "firestick2"}
	}
	return nil
}

// Devices lists alternatives for a pool, required devices otherwise.
func (s Spec) Devices() []string {
	if pool := s.Pool(); pool != nil {
		return pool
	}
	if s.SecondDevice == "" {
		return []string{s.Device}
	}
	return []string{s.Device, s.SecondDevice}
}

// KeeperDevice is the device whose keeper runs the request: the TCL when it
// takes part, otherwise the first device.
func (s Spec) KeeperDevice() string {
	if s.SecondDevice == "tcl" {
		return s.SecondDevice
	}
	return s.Device
}

// Problems is everything wrong with a request, one line per field.
type Problems []string

func (p Problems) Error() string {
	return "the request is refused:\n  " + strings.Join(p, "\n  ")
}

func (p *Problems) add(field, format string, args ...any) {
	*p = append(*p, field+": "+fmt.Sprintf(format, args...))
}

// Parse reads what a caller wrote. The error lists every problem, not the
// first. apks are the SHA-256 of the APKs that come with the request: the only
// one is the build when the caller names none.
func Parse(data []byte, apks ...string) (Spec, error) {
	data = bytes.TrimPrefix(data, []byte("\ufeff")) // PowerShell writes one
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return Spec{}, Problems{"the request is not a JSON object: " + err.Error()}
	}
	spec := Spec{Format: Format, Urgency: Normal}
	var problems Problems
	broken := map[string]bool{} // fields already reported
	value := reflect.ValueOf(&spec).Elem()
	for i := range value.NumField() {
		name, _, _ := strings.Cut(value.Type().Field(i).Tag.Get("json"), ",")
		field, given := raw[name]
		delete(raw, name)
		if !given || string(field) == "null" {
			continue
		}
		if err := strict(field, value.Field(i).Addr().Interface()); err != nil {
			problems.add(name, "%v", err)
			broken[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		problems.add(name, "is not a field of a request")
	}
	if !broken["build"] {
		if spec.Build == (Build{}) && len(apks) == 1 {
			spec.Build.APK = apks[0]
		} else if spec.Build.APK != "" && len(apks) > 0 && !slices.Contains(apks, spec.Build.APK) {
			problems.add("build.apk_sha256", "is not the attached APK, whose SHA-256 is %s", strings.Join(apks, " or "))
		}
	}
	spec.check(func(field, format string, args ...any) {
		if !broken[field] {
			problems.add(field, format, args...)
		}
	})
	if len(problems) > 0 {
		return Spec{}, problems
	}
	return spec, nil
}

func strict(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	err := d.Decode(into)
	if wrong, ok := err.(*json.UnmarshalTypeError); ok {
		return fmt.Errorf("must be %s, not %s", kind(wrong.Type), wrong.Value)
	}
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func kind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Int:
		return "a whole number"
	case reflect.Bool:
		return "true or false"
	case reflect.Slice:
		return "a list of texts"
	case reflect.Struct:
		return "an object"
	default:
		return "a text"
	}
}

var (
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitHex = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// PackageName is what an Android app is called.
var PackageName = regexp.MustCompile(`^[A-Za-z]\w*(\.\w+)+$`)

// MaxMinutes is the longest estimate.
const MaxMinutes = 24 * 60

func (s Spec) check(problem func(field, format string, args ...any)) {
	text := func(field, value, what string) {
		if blank(value) {
			problem(field, "is missing: %s", what)
		}
	}
	devices := strings.Join(device.Names(), ", ") + ", tv, firetv"

	if s.Format != Format {
		problem("format", "%d is not supported, this devq uses %d", s.Format, Format)
	}
	if blank(s.Device) {
		problem("device", "is missing: one of %s", devices)
	} else if _, ok := device.Find(s.Device); !ok && s.Pool() == nil {
		problem("device", "%q is not a kept device: use one of %s", s.Device, devices)
	}
	if s.SecondDevice != "" {
		if s.Pool() != nil {
			problem("second_device", "requires a specific first device")
		}
		if _, ok := device.Find(s.SecondDevice); !ok {
			problem("second_device", "%q is not a kept device: use one of %s", s.SecondDevice, devices)
		} else if s.SecondDevice == s.Device {
			problem("second_device", "is the same as device")
		}
	}
	text("requester", s.Requester, "who asks, such as project, ticket and T3 server")
	text("purpose", s.Purpose, "what the test is for")
	s.Build.check(problem)
	if s.Requirements != nil {
		s.Requirements.check(s.Build, problem)
	}
	text("setup", s.Setup, "the setup key, equal for requests that can share one setup")
	switch {
	case len(s.Steps) > 0 && s.Script != "":
		problem("steps", "is given together with script: use one")
	case s.Script != "":
		text("script", s.Script, "it is blank")
	case len(s.Steps) == 0:
		problem("steps", "is missing: a list of steps, or script instead")
	case slices.ContainsFunc(s.Steps, blank):
		problem("steps", "has a blank step")
	}
	if len(s.Measure) == 0 {
		problem("measure", "is missing: a list of what to measure or check")
	} else if slices.ContainsFunc(s.Measure, blank) {
		problem("measure", "has a blank entry")
	}
	for _, app := range s.Apps {
		if !PackageName.MatchString(app) {
			problem("apps", "%q is not the name of an Android package, such as com.example.app", app)
		}
	}
	if s.Minutes < 1 || s.Minutes > MaxMinutes {
		problem("minutes", "must be the estimate on the device, from 1 to %d", MaxMinutes)
	}
	switch s.Urgency {
	case Normal:
	case Owner, Urgent:
		text("urgency_reason", s.UrgencyReason, fmt.Sprintf("why this is %q", s.Urgency))
	default:
		problem("urgency", "%q is not one of owner, urgent, normal", s.Urgency)
	}
	s.checkRelease(problem)
	if s.Follows < 0 {
		problem("follows", "must be the id of a request")
	}
}

func (b Build) check(problem func(field, format string, args ...any)) {
	given := 0
	for _, is := range []bool{b.APK != "", b.Page != "", b.Installed} {
		if is {
			given++
		}
	}
	if given != 1 {
		problem("build", `needs exactly one of {"apk_sha256": "..."}, {"page": "https://..."}, {"installed": true}`)
		return
	}
	if b.APK != "" && !sha256Hex.MatchString(b.APK) {
		problem("build.apk_sha256", "must be the SHA-256 of the APK, 64 lower-case hex digits")
	}
	if b.Page != "" {
		page, err := url.Parse(b.Page)
		switch {
		case err != nil || page.Host == "" || (page.Scheme != "http" && page.Scheme != "https"):
			problem("build.page", "must be an http or https address")
		case page.User != nil:
			problem("build.page", "carries a login, which must not enter the queue")
		}
	}
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }
