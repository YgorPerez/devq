package command

import "strings"

// problem names something that only the Owner can end, for as long as it lasts.
type problem string

const (
	queueLost    problem = "queue"
	primaryMute  problem = "primary" // T3 on the primary takes no message
	sendFails    problem = "send"
	releaseFails problem = "release"
	guardLost    problem = "guard"
)

// problemKind is a problem that several devices or requests can have.
type problemKind string

const (
	stuckKeeper problemKind = "keeper"
	refusedWake problemKind = "wake"
	blindLook   problemKind = "look"
	outOfReach  problemKind = "away"
	unreadable  problemKind = "unreadable"
	lateRelease problemKind = "release of"
)

func (k problemKind) of(subject string) problem { return problem(string(k) + " " + subject) }

func (p problem) is(k problemKind) bool { return strings.HasPrefix(string(p), string(k)+" ") }
