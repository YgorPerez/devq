package command

import (
	"fmt"
	"regexp"

	"github.com/YgorPerez/devq/internal/session"
	"github.com/YgorPerez/devq/internal/store"
)

func playbackKey(id int) string { return fmt.Sprintf("playback/%d", id) }

func grant(e env, args []string) error {
	flags := newFlags()
	var g store.Grant
	flags.IntVar(&g.Request, "request", 0, "")
	flags.StringVar(&g.DebugSHA, "debug-sha256", "", "")
	flags.StringVar(&g.Version, "version", "", "")
	flags.IntVar(&g.Plays, "plays", 0, "")
	flags.IntVar(&g.Seconds, "seconds", 0, "")
	flags.IntVar(&g.ResumeSeconds, "resume-seconds", 0, "")
	actor := flags.String("actor", "", "")
	source := flags.String("source", "command", "")
	pos, err := parse(flags, args, "the device", "the scope")
	if err != nil {
		return err
	}
	if err := knownDevice(pos[0]); err != nil {
		return err
	}
	switch pos[1] {
	case "busy":
		if g != (store.Grant{}) {
			return usageError("busy does not accept playback options")
		}
	case "playback":
		if g.Request < 1 || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(g.DebugSHA) || !versionName.MatchString(g.Version) || g.Plays < 1 || g.Seconds < 1 || g.ResumeSeconds < 0 || g.ResumeSeconds > g.Seconds {
			return usageError("playback needs request, debug SHA-256, version, plays, seconds and optional brief resume seconds")
		}
	default:
		return usageError("expected scope busy or playback")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`).MatchString(*actor) {
		return usageError("--actor needs an opaque person or agent id")
	}
	if *source != "command" && *source != "message" {
		return usageError("--source must be command or a direct keeper message")
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	g.Actor, g.Target, g.Scope, g.Source, g.At = *actor, pos[0], pos[1], *source, o.now
	if err := o.change("Record "+g.Scope+" grant for "+g.Target, func(q *queue) error {
		key := g.Target + "/" + g.Scope
		if g.Scope == "playback" {
			key = playbackKey(g.Request)
			if _, exists := q.Grants[key]; exists {
				return fmt.Errorf("request already has a playback grant")
			}
			r, err := q.Get(g.Request)
			if err != nil {
				return err
			}
			if r.ClosedAt != nil || r.Device != g.Target || r.SecondDevice != "" || (r.Build.APK != "" && r.Build.APK != g.DebugSHA) {
				return fmt.Errorf("expected one open request on this device and build")
			}
		}
		q.Grants[key] = g
		return nil
	}); err != nil {
		return err
	}
	return e.printJSON(g)
}

// The queue transaction spends a numbered slot before granting permission.
// A retry after a lost acknowledgement cannot spend the next slot.
func playback(e env, args []string) error {
	flags := newFlags()
	holder := holderFlags(flags)
	slot := flags.String("use", "", "")
	fixed := flags.Bool("fixed-hdmi", false, "")
	digest := flags.String("debug-sha256", "", "")
	version := flags.String("version", "", "")
	id, err := parseID(flags, args)
	if err != nil {
		return err
	}
	o, err := openQueue(e)
	if err != nil {
		return err
	}
	var result struct {
		store.Grant
		Remaining int    `json:"remaining"`
		Allowed   int    `json:"allowed_seconds,omitempty"`
		Limits    string `json:"limits"`
	}
	check := func(q *queue) error {
		r, err := q.held(id, holder)
		if err != nil {
			return err
		}
		g, ok := q.Grants[playbackKey(id)]
		if !ok {
			return fmt.Errorf("no playback grant for request %d", id)
		}
		if g.Scope != "playback" || g.Target != r.Device || g.Request != id || r.SecondDevice != "" || !q.now.Before(r.Run.LeaseUntil) {
			return fmt.Errorf("outside the playback grant or lease")
		}
		if why, off := q.ownersDevice(r); off {
			return fmt.Errorf("playback paused: %s", why)
		}
		if *slot != "" {
			if !*fixed || g.DebugSHA != *digest || g.Version != *version || (r.Build.APK != "" && r.Build.APK != g.DebugSHA) {
				return fmt.Errorf("fixed HDMI and exact debug build required")
			}
			s, err := session.Find(g.Target)
			if err != nil {
				return err
			}
			if s.Holder != r.Run.String() {
				return fmt.Errorf("the keeper does not hold this session")
			}
			if _, _, err = s.Tell(session.Order{Do: "playing", Request: id}); err != nil {
				return err
			}
			switch {
			case *slot == "resume":
				if g.Resumed || g.ResumeSeconds == 0 || g.Used == 0 {
					return fmt.Errorf("resume unavailable or spent")
				}
				g.Resumed = true
				result.Allowed = g.ResumeSeconds
			case g.Used >= g.Plays:
				return fmt.Errorf("playback budget exhausted")
			case *slot != fmt.Sprintf("play-%d", g.Used+1):
				return fmt.Errorf("playback slot spent or out of order")
			default:
				g.Used++
				result.Allowed = g.Seconds
			}
			q.Grants[playbackKey(id)] = g
		}
		result.Grant = g
		result.Remaining = g.Plays - g.Used
		result.Limits = "fixed HDMI only when zero is impossible, no unmute, no volume increase"
		return nil
	}
	if *slot == "" {
		q, err := o.load()
		if err != nil {
			return err
		}
		if err = check(q); err != nil {
			return err
		}
	} else if err = o.change(fmt.Sprintf("Spend a playback slot for request %d", id), check); err != nil {
		return err
	}
	return e.printJSON(result)
}
