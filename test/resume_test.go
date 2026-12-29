package test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest"
)

func TestSharedWaitReconnects(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	queue(t, m, nil)
	queue(t, m, nil)
	m.OK("cancel", "2")
	m.OK("next", "--device", "tcl")
	m.OK("finish", "1", "failed", "--reason", "failed test")
	note := w.Machine("NOTE")
	note.WatchGit()
	restore := w.TakeDown()
	p := note.Start("", "wait", "2", "1", "2", "--every", "20ms", "--limit", "30s")
	for start := time.Now(); time.Since(start) < 5*time.Second && strings.Count(strings.Join(note.GitCalls(), " "), "ls-remote") < 2; {
		time.Sleep(20 * time.Millisecond)
	}
	restore()
	r := p.Wait()
	refused(t, r, 12, "again", "failed")
	if strings.Count(r.Stdout, `"id": 2`) != 1 || !strings.Contains(r.Stdout, `"id": 1`) {
		t.Fatal(r.Stdout)
	}
}

func TestHistoryResume(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	id := queue(t, m, nil)
	first := m.Run("wait", id, "--events", "--limit", "1ms")
	refused(t, first, 13, "still waiting")
	cursor := object(t, first.Stdout)["cursor"].(string)
	m.OK("cancel", id, "--reason", "private-marker")
	resumed := w.Machine("NOTE").Run("wait", id, "--after", cursor)
	refused(t, resumed, 12, "cancelled")
	last := object(t, resumed.Stdout)
	if last["reason"] != "cancelled" || strings.Contains(resumed.Stdout, "private-marker") {
		t.Fatal(resumed.Stdout)
	}
	if got := m.OK("history", id, "--after", last["cursor"].(string)); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
	refused(t, m.Run("history", id, "--after", "bogus"), 1, "cursor")
}

func TestNoticeReceipts(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	m.SetUpWatch("", "tcl")
	id := queue(t, m, nil)
	m.OK("next", "--device", "tcl")
	m.OK("stage", id, "restoration", "--outcome", "unverified")
	args := []string{"wait", id, "--notify", "requester", "--limit", "1ms"}
	back := m.RefuseThread("requester", "offline")
	refused(t, m.Run(args...), 1, "offline")
	back()
	if len(m.Messages()) != 0 {
		t.Fatal("escalated before requester")
	}
	refused(t, m.Run(args...), 13, "running")
	refused(t, m.Run(args...), 13, "running")
	got := m.Messages()
	if len(got) != 2 || got[0].Thread != "requester" || len(m.Alerts()) != 1 {
		t.Fatal(got)
	}
	contains(t, got[0].Message, "devq show 1", "unverified")
	m.OK("finish", id, "returned", "--reason", "private-marker")
	refused(t, m.Run(args...), 11, "returned")
	if len(m.Messages()) != 3 || len(m.Alerts()) != 1 || strings.Contains(m.Messages()[2].Message, "private-marker") {
		t.Fatal(m.Messages())
	}
	contains(t, m.OK("metrics"), `"notices": 3`, `"owner_notices": 1`)
}

func TestRetryCheckpoint(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	id := queue(t, m, nil)
	m.OK("next", "--device", "tcl")
	m.OKInput(`{"completed":["install"],"next":"measure"}`, "pause", id, "--progress", "-")
	history := m.OK("history", id)
	var rows []map[string]any
	if err := json.Unmarshal([]byte(history), &rows); err != nil {
		t.Fatal(err)
	}
	cursor := rows[len(rows)-1]["cursor"].(string)
	retry := []string{"next", "--device", "tcl", "--retry", cursor}
	refused(t, m.Run("next", "--device", "tcl", "--retry", rows[0]["cursor"].(string)), 1, "checkpoint")
	contains(t, m.OK(retry...), "install", "measure")
	m.OKInput(measured, "finish", id, "done", "--result", "-")
	refused(t, m.Run(retry...), 4, "no request")
}

func TestResolvedRestorationNeedsNoIntervention(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	m.SetUpWatch("", "tcl")
	id := queue(t, m, nil)
	m.OK("next", "--device", "tcl")
	m.OK("stage", id, "restoration", "--outcome", "unverified")
	m.OK("stage", id, "restoration", "--outcome", "verified")
	m.OKInput(measured, "finish", id, "done", "--result", "-")
	m.OK("wait", id, "--notify", "requester")
	if len(m.Alerts()) != 0 || len(m.Messages()) != 1 {
		t.Fatal(m.Messages())
	}
}

func TestLostNoticeAcknowledgement(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	m.SetUpWatch("", "tcl")
	id := queue(t, m, nil)
	m.OK("cancel", id)
	release := m.HoldT3()
	defer release()
	args := []string{"wait", id, "--notify", "requester"}
	p := m.Start("", args...)
	devqtest.Until(t, "requester gets the notice", func() bool { return len(m.Messages()) == 1 })
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	other := w.Machine("NOTE")
	other.SetUpWatch("", "tcl")
	refused(t, other.Run(args...), 1, "uncertain")
	if len(other.Messages()) != 0 {
		t.Fatal("delivered twice")
	}
}

func TestUnsafeRetryCannotClaim(t *testing.T) {
	t.Parallel()
	w := devqtest.New(t)
	m := w.Machine("WIN")
	id := queue(t, m, nil)
	m.OK("next", "--device", "tcl")
	m.OKInput(`{"completed":["install"],"next":"install"}`, "pause", id, "--progress", "-")
	var rows []struct{ Cursor string }
	if err := json.Unmarshal([]byte(m.OK("history", id)), &rows); err != nil {
		t.Fatal(err)
	}
	refused(t, m.Run("next", "--device", "tcl", "--retry", rows[len(rows)-1].Cursor), 1, "completed")
	refused(t, m.Run("next", "--device", "tcl", "--retry", ""), 2, "cursor")
	if show(t, m, id)["state"] != "paused" {
		t.Fatal("unsafe checkpoint was claimed")
	}
}
