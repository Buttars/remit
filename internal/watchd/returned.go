package watchd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

const (
	rejectedLog  = "Rejected"
	submittedLog = "Submitted for review"
)

func isRejection(msg string) bool {
	return msg == rejectedLog || strings.HasPrefix(msg, rejectedLog+": ")
}

// Rejection returns the log of a rejection the task has not moved on from: it
// is open, has a bookmark, and its newest log is td's reject entry. A task
// launched but not yet started is open with a bookmark too; the log tells the
// two apart.
func Rejection(t td.Task) (td.Log, bool) {
	if t.Status != "open" || t.Label("bookmark") == "" {
		return td.Log{}, false
	}
	last, ok := t.LastLog()
	if !ok || !isRejection(last.Message) {
		return td.Log{}, false
	}
	return last, true
}

// ReviewNote is what the agent is told about a rejection: the reason and the
// comments posted since the task was last submitted for review. `td review
// --reason` logs the reason instead of submittedLog, so the previous rejection
// also bounds the window, keeping earlier rounds' comments out.
func ReviewNote(t td.Task, rejected td.Log, comments []td.Comment) string {
	rejectedAt, _ := time.Parse(time.RFC3339Nano, rejected.Timestamp)
	var since time.Time
	for _, l := range t.Logs {
		at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
		if err == nil && at.Before(rejectedAt) && at.After(since) && (l.Message == submittedLog || isRejection(l.Message)) {
			since = at
		}
	}
	var b strings.Builder
	b.WriteString(t.ID + " was rejected")
	if reason := strings.TrimPrefix(rejected.Message, rejectedLog+": "); reason != rejected.Message {
		b.WriteString(": " + reason)
	}
	b.WriteString(".")
	var notes []string
	for _, c := range comments {
		at, err := time.Parse(time.RFC3339Nano, c.CreatedAt)
		if err == nil && at.After(since) {
			notes = append(notes, "- "+c.Text)
		}
	}
	if len(notes) > 0 {
		b.WriteString(" Review comments:\n" + strings.Join(notes, "\n") + "\n")
	} else {
		b.WriteString(" ")
	}
	b.WriteString("Address this in this workspace, then hand off and run `td review " + t.ID + "` again.")
	return b.String()
}

// returning reports whether an open task is rejected and its agent may still
// be on the way: ReturnRejected has not handed it back yet, or did so within
// ws.AgentGrace. Until then a missing agent is not a dead one.
func (d *Daemon) returning(repo *ws.Repo, tasks td.TD, t td.Task) (bool, error) {
	full, err := tasks.Show(t.ID)
	if err != nil {
		return false, err
	}
	rejected, ok := Rejection(full)
	if !ok {
		return false, nil
	}
	rec, err := d.Store.LoadReturned(repo.Root, t.ID)
	if err != nil {
		return false, err
	}
	return rec == nil || rec.Rejected != rejected.Timestamp || time.Since(rec.At) < ws.AgentGrace, nil
}

// BookmarkRepo is the repo holding t's bookmark: repo itself, or the
// registered repo its repo: label names. It is nil when that one is unknown.
func BookmarkRepo(r run.Runner, store state.Store, repo *ws.Repo, t td.Task) (*ws.Repo, error) {
	name := t.Label("repo")
	if name == "" || name == repo.Name {
		return repo, nil
	}
	roots, err := store.Repos()
	if err != nil {
		return nil, err
	}
	for _, root := range roots {
		if filepath.Base(root) == name {
			return ws.Open(r, store, repo.ConfigDir(), root)
		}
	}
	return nil, nil
}

// ReturnRejected hands each rejected task of root back to its agent once per
// rejection, as a queued message. A tab the user closed is never reopened: a
// task whose agent is gone is blocked instead, and its review note kept for
// `remit run`, which restarts it.
func (d *Daemon) ReturnRejected(root string) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, root)
	if err != nil {
		return err
	}
	tasks := td.TD{R: d.R, Dir: repo.Root}
	open, err := tasks.Open()
	if err != nil {
		return err
	}
	var failed []error
	for _, t := range open {
		if t.Label("bookmark") == "" {
			continue
		}
		var err error
		switch t.Status {
		case "open":
			err = d.returnTask(repo, tasks, t)
		case "blocked":
			err = d.markBlocked(repo, tasks, t)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", t.ID, err))
		}
	}
	return errors.Join(failed...)
}

// returnTask returns one rejected task. Its rejection counts as returned once
// the message is queued or the task blocked: delivery is watchd's loop's job,
// so a herdr hiccup there can't make it queue the message twice.
func (d *Daemon) returnTask(repo *ws.Repo, tasks td.TD, t td.Task) error {
	full, err := tasks.Show(t.ID)
	if err != nil {
		return err
	}
	rejected, ok := Rejection(full)
	if !ok {
		return nil
	}
	if rec, err := d.Store.LoadReturned(repo.Root, t.ID); err != nil {
		return err
	} else if rec != nil && rec.Rejected == rejected.Timestamp {
		return nil
	}
	bookmark := t.Label("bookmark")
	mark := func() error { return d.Store.MarkReturned(repo.Root, t.ID, rejected.Timestamp) }
	target, err := BookmarkRepo(d.R, d.Store, repo, t)
	if err != nil {
		return err
	}
	if target == nil {
		repo.Notify(bookmark, t.ID+" rejected, but repo "+t.Label("repo")+" is not registered, so its session can't be told. run: remit pickup on, in repo "+t.Label("repo"), "request")
		return mark()
	}
	comments, err := tasks.Comments(t.ID)
	if err != nil {
		return err
	}
	note := ReviewNote(full, rejected, comments)
	tab, err := target.Herdr.TabID(target.TabLabel(bookmark))
	if err != nil {
		return err
	}
	reason := "agent gone: tab " + target.TabLabel(bookmark) + " closed"
	if tab != "" {
		agent, err := target.Herdr.AgentInTab(tab)
		if err != nil {
			return err
		}
		if agent != nil {
			if err := d.Store.Enqueue(state.Message{Repo: target.Root, Name: bookmark, Text: note}); err != nil {
				return err
			}
			target.Notify(bookmark, t.ID+" rejected; returned to its agent", "done")
			return mark()
		}
		reason = "agent gone: no agent in tab " + target.TabLabel(bookmark)
	}
	if target != repo {
		// The restarted agent's td would read the other repo's database,
		// where the task is not.
		repo.Notify(bookmark, t.ID+" rejected, and its agent in repo "+target.Name+" is gone. decide: return the review to it by hand", "request")
		return mark()
	}
	if err := d.Store.SaveReturnNote(repo.Root, t.ID, note); err != nil {
		return err
	}
	resume := ". run: remit run " + t.ID
	// Told first: once blocked, the task is not returned again.
	repo.Notify(bookmark, t.ID+" rejected, and its agent is gone"+resume, "request")
	if err := tasks.Block(t.ID, "rejected; "+reason+resume); err != nil {
		return fmt.Errorf("blocking: %w", err)
	}
	return mark()
}

// markBlocked records the return of a task that returnTask blocked but was
// stopped before recording it: a blocked task with a kept review note.
func (d *Daemon) markBlocked(repo *ws.Repo, tasks td.TD, t td.Task) error {
	if note, err := d.Store.ReturnNote(repo.Root, t.ID); err != nil || note == "" {
		return err
	}
	full, err := tasks.Show(t.ID)
	if err != nil {
		return err
	}
	key := reviewKey(full)
	if key == "" {
		return nil
	}
	if rec, err := d.Store.LoadReturned(repo.Root, t.ID); err != nil || rec != nil && rec.Rejected == key {
		return err
	}
	return d.Store.MarkReturned(repo.Root, t.ID, key)
}
