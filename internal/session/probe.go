package session

import (
	"encoding/hex"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/device"
)

// probeScript asks everything that says who uses the device. It wakes nothing
// and changes nothing.
const probeScript = `: devq-probe
echo '#power'; dumpsys power | grep -E 'mWakefulness=|UserActivityTime=|(SCREEN_[A-Z]*|FULL)_WAKE_LOCK '
echo '#window'; dumpsys window displays | grep -E 'mCurrentFocus|mFocusedApp'
echo '#activity'; dumpsys activity activities | grep -E 'ResumedActivity'
echo '#media'; dumpsys media_session | grep -E 'MEDIA SESSION SERVICE|package=|state=PlaybackState'
echo '#audio'; dumpsys audio | grep -E 'players:|state:started'
if [ "$(getprop ro.product.model)" = AFTMM ]; then
  echo '#flinger'; dumpsys media.audio_flinger | grep -E '^Output thread |^ +Standby:|^ +[0-9]+ Tracks'
fi
echo '#calls'; dumpsys telephony.registry 2>/dev/null | grep mCallState=
echo '#home'; cmd package resolve-activity --brief -a android.intent.action.MAIN -c android.intent.category.HOME 2>/dev/null | tail -n 1
echo '#id'; echo serial=$(getprop ro.serialno); echo model=$(getprop ro.product.model)
echo '#ps'; ps -A -o PID,USER,ARGS
echo '#net'; NET; ` + visited + `
echo '#human'; cat ` + folder + `devq.human 2>/dev/null
echo '#clock'; date +%s.%N; stat -c %Y ` + folder + `devq.closed 2>/dev/null
echo '#end'`

// netScript lists the open connections to the device's own adb.
func (l *link) netScript() string {
	ports := "15B3" // 5555
	if _, port, err := net.SplitHostPort(l.Serial); err == nil && port != "5555" {
		if n, err := strconv.Atoi(port); err == nil {
			ports += fmt.Sprintf("|%04X", n)
		}
	}
	return `grep -hE '^ *[0-9]+: [0-9A-F]+:(` + ports + `) [0-9A-F]+:[0-9A-F]+ 01 ' /proc/net/tcp /proc/net/tcp6 2>/dev/null`
}

// sight is what one look at the device found.
type sight struct {
	human       time.Time
	says        device.Identity
	wakefulness string
	input       *time.Duration // since somebody last touched it
	closed      *time.Duration // since a session of ours ended
	screenHeld  bool           // an app keeps the screen on
	front       []string       // activities, as package/class
	home        string         // the package of the home screen
	playing     []string       // packages with a playing or buffering media session
	paused      []string       // and those with a paused one
	sound       []int          // app uids whose sound is on
	mediaKnown  bool
	call        bool
	ps          []process
	peers       []string // other ends of the connections to its adb
	visit       bool     // one of them only asks who has the device
	clock       time.Time
}

type process struct{ pid, user, args string }

var (
	inputTime  = regexp.MustCompile(`UserActivityTime=\d+ \((?:(\d+) ms ago|now|in \d+ ms)\)`)
	component  = regexp.MustCompile(`([A-Za-z][\w]*(?:\.\w+)+)/([\w.$]+)`)
	playState  = regexp.MustCompile(`state=PlaybackState \{state=(?:[A-Z_]+\()?(\d+)`)
	soundOwner = regexp.MustCompile(`u/pid:(\d+)/`)
	psLine     = regexp.MustCompile(`^\s*(\d+)\s+(\S+)\s+(.+)$`)
)

func (l *link) look() (*sight, error) {
	out, err := l.probeShell(strings.Replace(probeScript, "NET", l.netScript(), 1))
	if err != nil {
		return nil, err
	}
	parts := map[string][]string{}
	name := ""
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		if after, is := strings.CutPrefix(line, "#"); is {
			name = after
			parts[name] = nil
		} else if strings.TrimSpace(line) != "" {
			parts[name] = append(parts[name], line)
		}
	}
	if _, whole := parts["end"]; !whole {
		return nil, fmt.Errorf("%s: the answer broke off", l.device.Name)
	}
	s := &sight{says: identity(parts["id"])}
	if lines := parts["human"]; len(lines) > 0 {
		at, err := strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s has an unreadable human input time", l.device.Name)
		}
		s.human = time.Unix(at, 0)
	}
	for _, line := range parts["power"] {
		if _, value, is := strings.Cut(line, "mWakefulness="); is && s.wakefulness == "" {
			s.wakefulness = strings.TrimSpace(value)
		}
		if strings.Contains(line, "_WAKE_LOCK ") {
			s.screenHeld = true
		}
		if m := inputTime.FindStringSubmatch(line); m != nil {
			ms, _ := strconv.ParseInt(m[1], 10, 64) // "now" is 0
			if ago := time.Duration(ms) * time.Millisecond; s.input == nil || ago < *s.input {
				s.input = &ago
			}
		}
	}
	s.front = activities(parts["window"], "mCurrentFocus")
	if len(s.front) == 0 {
		s.front = activities(parts["window"], "mFocusedApp")
	}
	if len(s.front) == 0 {
		s.front = activities(parts["activity"], "")
	}
	if home := activities(parts["home"], ""); len(home) > 0 {
		s.home = packageOf(home[0])
	}
	owner := ""
	service := false
	for _, line := range parts["media"] {
		if strings.Contains(line, "MEDIA SESSION SERVICE") {
			service = true
		} else if _, value, is := strings.Cut(line, "package="); is {
			owner = strings.Fields(value + " ?")[0]
		}
		if m := playState.FindStringSubmatch(line); m != nil {
			switch {
			case (m[1] == "3" || m[1] == "6") && !slices.Contains(s.playing, owner):
				s.playing = append(s.playing, owner)
			case m[1] == "2" && !slices.Contains(s.paused, owner):
				s.paused = append(s.paused, owner)
			}
		}
	}
	players := false
	for _, line := range parts["audio"] {
		players = players || strings.Contains(line, "players:")
		if m := soundOwner.FindStringSubmatch(line); m != nil && strings.Contains(line, "state:started") {
			// Below 10000 are the system's own, some of which never stop.
			if uid, err := strconv.Atoi(m[1]); err == nil && uid%100000 >= 10000 && !slices.Contains(s.sound, uid) {
				s.sound = append(s.sound, uid)
			}
		}
	}
	s.mediaKnown = service && (players || s.says.Model == "AFTMM" && silentOutputs(parts["flinger"]))
	for _, line := range parts["calls"] {
		_, state, _ := strings.Cut(line, "mCallState=")
		s.call = s.call || strings.HasPrefix(state, "1") || strings.HasPrefix(state, "2")
	}
	for _, line := range parts["ps"] {
		if m := psLine.FindStringSubmatch(line); m != nil {
			s.ps = append(s.ps, process{m[1], m[2], strings.TrimSpace(m[3])})
		}
	}
	s.visit = slices.Contains(parts["net"], "VISIT")
	s.peers = peersIn(parts["net"])
	if len(parts["clock"]) == 0 {
		return nil, fmt.Errorf("%s does not tell its time", l.device.Name)
	}
	var known bool
	if s.clock, known = stamp(strings.TrimSpace(parts["clock"][0])); !known {
		return nil, fmt.Errorf("%s does not tell its time but %q", l.device.Name, parts["clock"][0])
	}
	now := s.clock.Unix()
	if len(parts["clock"]) > 1 {
		if closed, err := strconv.ParseInt(strings.TrimSpace(parts["clock"][1]), 10, 64); err == nil {
			ago := time.Duration(now-closed) * time.Second
			s.closed = &ago
		}
	}
	return s, nil
}

// stamp reads seconds since 1970 with a fraction. An older date command does not
// know %N; then it is the end of that second.
func stamp(text string) (time.Time, bool) {
	whole, fraction, _ := strings.Cut(text, ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	nanos, err := strconv.ParseInt((fraction + "000000000")[:9], 10, 64)
	if err != nil || fraction == "" {
		nanos = 999_999_999
	}
	return time.Unix(seconds, nanos), true
}

func activities(lines []string, with string) []string {
	var found []string
	for _, line := range lines {
		if m := component.FindString(line); m != "" && strings.Contains(line, with) && !slices.Contains(found, m) {
			found = append(found, m)
		}
	}
	return found
}

func packageOf(activity string) string {
	name, _, _ := strings.Cut(activity, "/")
	return name
}

// peersIn returns the address at the other end of each connection.
func peersIn(lines []string) []string {
	var peers []string
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		address, _, _ := strings.Cut(f[2], ":")
		raw, err := hex.DecodeString(address)
		if err != nil || len(raw)%4 != 0 {
			peers = append(peers, f[2])
			continue
		}
		for i := 0; i < len(raw); i += 4 { // each word is in the device's byte order
			slices.Reverse(raw[i : i+4])
		}
		peers = append(peers, net.IP(raw).String())
	}
	slices.Sort(peers)
	return peers
}

// Verdict says whether a person uses a device.
type Verdict struct {
	HumanUntil time.Time `json:"-"`
	Device     string    `json:"device"`
	InUse      bool      `json:"in_use"`
	Why        []string  `json:"why"`
	// Unclear means that a signal could not be read and the device therefore
	// counts as in use.
	Unclear bool     `json:"unclear,omitempty"`
	Screen  string   `json:"screen,omitempty"`
	Front   []string `json:"front,omitempty"`
	// IdleMinutes is how long ago somebody last touched it.
	IdleMinutes *int `json:"idle_minutes,omitempty"`
	// Says is what the device says it is.
	Says device.Identity `json:"-"`
}

// How long after the last touch a sign of use still counts. Playing with sound
// and a call count as long as they last.
const (
	touchCounts = 2 * time.Minute  // on the home screen
	appCounts   = 30 * time.Minute // an app that shows something and does nothing
	doubtCounts = 4 * time.Hour    // what may be somebody who only watches
)

// tvInput are apps that show a TV channel or an HDMI input, whose picture and
// sound Android does not see.
var tvInput = regexp.MustCompile(`(?i)(^|\.)(tv|livetv|wwtv|tvcenter|tvinput|tvplayer)(\.|$)`)

// harmless are the system's own windows.
var harmless = []string{"android", "com.android.systemui"}

// judge decides, for a session whose tests open these apps, if there is one.
func (l *link) judge(s *sight, tests []string, released, now time.Time) Verdict {
	v := Verdict{Device: l.device.Name, Says: s.says, Screen: s.wakefulness, Front: s.front}
	if s.input != nil {
		minutes := int(*s.input / time.Minute)
		v.IdleMinutes = &minutes
	}
	var over []string
	// counts adds a sign of use, unless the last touch is too long ago for it.
	counts := func(limit time.Duration, format string, args ...any) {
		text := fmt.Sprintf(format, args...)
		if limit > 0 && s.input != nil && *s.input >= limit {
			over = append(over, fmt.Sprintf("%s, but nobody touched it for %d minutes", text, *v.IdleMinutes))
			return
		}
		v.InUse = true
		v.Why = append(v.Why, text)
	}
	unclear := func(limit time.Duration, text string) {
		before := len(v.Why)
		counts(limit, "%s", text)
		v.Unclear = v.Unclear || len(v.Why) > before
	}

	awake := s.wakefulness == "Awake"
	if s.call {
		v.HumanUntil = now.Add(touchCounts)
		counts(0, "a phone call")
	}
	// A home screen plays previews by itself; a person who watches one touched
	// the device to get there, which counts below.
	home := func(name string) bool { return name == s.home }
	if sound := slices.DeleteFunc(l.names(s.sound), home); len(sound) > 0 {
		counts(0, "%s plays sound", strings.Join(sound, ", "))
	} else if playing := slices.DeleteFunc(slices.Clone(s.playing), home); len(playing) > 0 {
		counts(doubtCounts, "%s says it is playing, without sound", strings.Join(playing, ", "))
	}
	if !s.mediaKnown {
		unclear(doubtCounts, "cannot tell whether something plays")
	}
	if !slices.Contains([]string{"Awake", "Asleep", "Dozing", "Dreaming"}, s.wakefulness) {
		unclear(0, "cannot tell whether the screen is on")
	}
	// The last touch may be the last test's own. Only an ordinary close
	// leaves this marker. A physical takeover removes it.
	ours := s.input != nil && s.closed != nil && *s.input >= *s.closed-2*time.Second
	if awake {
		if s.input == nil {
			unclear(0, "cannot tell when somebody last touched it")
		} else if !ours && *s.input < touchCounts {
			if !s.call {
				v.HumanUntil = now.Add(touchCounts - *s.input)
			}
			counts(0, "somebody touched it %d seconds ago", int(*s.input/time.Second))
		}
		if len(s.front) == 0 {
			unclear(doubtCounts, "cannot tell which app is in front")
		}
		for _, activity := range s.front {
			name := packageOf(activity)
			switch {
			case name == s.home || slices.Contains(harmless, name):
			case tvInput.MatchString(name):
				counts(doubtCounts, "%s is in front and may show TV or HDMI", name)
			case slices.Contains(s.paused, name) && !slices.Contains(tests, name):
				counts(doubtCounts, "%s is in front with something paused", name)
			case s.screenHeld:
				counts(doubtCounts, "%s is in front and keeps the screen on", name)
			default:
				counts(appCounts, "%s is in front", name)
			}
		}
	}
	// A remote key can leave dumpsys power unchanged. Never let a
	// previously released HDMI session reclaim the device on that evidence.
	if !s.human.IsZero() && !released.After(s.human) {
		released = time.Time{}
		if !s.human.After(now) && now.Sub(s.human) < touchCounts {
			if until := s.human.Add(touchCounts); until.After(v.HumanUntil) {
				v.HumanUntil = until
			}
			counts(0, "human input on the device")
		}
	}
	if v.InUse && !v.Unclear && !s.call && !released.IsZero() && !released.After(now) && s.input != nil && (ours || *s.input > now.Sub(released)) {
		v.InUse = false
		v.Why = []string{"earlier use released for the keeper"}
		return v
	}
	if !v.InUse {
		v.Why = over
		if len(over) == 0 && awake {
			v.Why = []string{"it shows its home screen"}
		} else if len(over) == 0 {
			v.Why = []string{"the screen is off"}
			if s.wakefulness == "Dreaming" {
				v.Why = []string{"it shows its screensaver"}
			}
		}
	}
	return v
}

// names returns the packages behind these uids.
func (l *link) names(uids []int) []string {
	var names []string
	if len(uids) == 0 {
		return nil
	}
	out, err := l.shell("pm list packages -U")
	for _, uid := range uids {
		name := fmt.Sprintf("uid %d", uid)
		for line := range strings.Lines(out) {
			pkg, id, is := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "package:"), " uid:")
			if err == nil && is && id == strconv.Itoa(uid) {
				name = pkg
				break
			}
		}
		names = append(names, name)
	}
	return names
}

// Fire OS on the AFTMM lacks the audio player list. Accept only complete
// AudioFlinger reports with every output in standby and no tracks.
func silentOutputs(lines []string) bool {
	if len(lines) == 0 || len(lines)%3 != 0 {
		return false
	}
	for len(lines) > 0 {
		if !strings.HasPrefix(lines[0], "Output thread ") || strings.TrimSpace(lines[1]) != "Standby: yes" || strings.TrimSpace(lines[2]) != "0 Tracks" {
			return false
		}
		lines = lines[3:]
	}
	return true
}

func identity(lines []string) device.Identity {
	var got device.Identity
	for _, line := range lines {
		switch key, value, _ := strings.Cut(strings.TrimSuffix(line, "\r"), "="); key {
		case "serial":
			got.Serial = value
		case "model":
			got.Model = device.ADBModel(value)
		}
	}
	return got
}
