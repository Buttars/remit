// Package watchd is the one long-running ai-ws process: it delivers queued
// messages to agents once they are idle, and follows every open PR until it
// merges, relaying review comments and failing checks to the agent. It blocks
// in-progress tasks whose agent is gone, returns rejected tasks to their
// agent and runs validate sessions; in repos that opt into pickup it also starts agents on tasks that
// can be picked up.
package watchd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/herdr"
	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/land"
	"github.com/Buttars/kybern/internal/logx"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

// ErrRunning means another watchd holds the lock.
var ErrRunning = errors.New("watchd is already running")

// Start is how to start watchd: as its user service, or by hand.
const Start = "systemctl --user start ai-ws-watchd, or remit watchd"

// Up reports whether a watchd holds its lock.
func Up(store state.Store) bool { return store.Held("watchd") }

// NotRunning is the warning a command that queues work gives when watchd
// isn't running to carry the work out: "" while it runs.
func NotRunning(store state.Store) string {
	if Up(store) {
		return ""
	}
	return "watchd is not running, so queued work waits until it starts\n  run: " + Start
}

// StateChangedError stops watchd once another binary migrates the state. It
// exits with a failure so its supervisor restarts it on the new binary.
type StateChangedError struct{ From, To int }

func (e StateChangedError) Error() string {
	return fmt.Sprintf("state layout changed from version %d to %d: watchd stopped; its service restarts it, or run: remit watchd", e.From, e.To)
}

type Daemon struct {
	R     run.Runner
	Store state.Store
	// Poll is how often GitHub is asked about PRs and finished workspaces are
	// pruned; Check how often td tasks and agents are checked (Poll when
	// zero); Tick how often queued messages and landings are tried.
	Poll, Check, Tick time.Duration
	Config            config.Dir

	// told is the last reason given, per repo and epic, for not validating
	// an epic, so the user hears it once rather than on every check.
	told map[string]string
}

// Run expects the state already prepared to this binary's layout.
func (d *Daemon) Run(ctx context.Context) error {
	unlock, ok, err := d.Store.TryLock("watchd")
	if err != nil {
		return err
	}
	if !ok {
		return ErrRunning
	}
	defer unlock()
	check := d.Check
	if check == 0 {
		check = d.Poll
	}
	var polled, checked time.Time
	broken := ""
	for {
		// An old watchd must never write a newer layout, so it leaves the
		// state to the binary that migrated it.
		now, err := d.Store.Version()
		if err != nil {
			return err
		}
		if mine := state.Current(); now != mine {
			return StateChangedError{From: mine, To: now}
		}
		// A config that doesn't parse would have repos fall back to defaults,
		// such as another harness, so nothing is done until it parses.
		if _, err := config.Load(d.Config); err != nil {
			if err.Error() != broken {
				warnf("%v; watchd does nothing until it parses (run: remit doctor)", err)
				herdr.Herdr{R: d.R}.Notify("remit: config", err.Error()+"; watchd waits until it parses. run: remit doctor", "request")
				broken = err.Error()
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(d.Tick):
			}
			continue
		}
		broken = ""
		if err := ws.Deliver(d.Store, herdr.Herdr{R: d.R}); err != nil {
			warnf("delivering messages: %v", err)
		}
		d.LandQueued()
		if time.Since(polled) >= d.Poll {
			d.PollAll()
			d.PruneAll()
			polled = time.Now()
		}
		if time.Since(checked) >= check {
			d.CheckAgents()
			checked = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(d.Tick):
		}
	}
}

func (d *Daemon) PollAll() {
	prs, err := d.Store.PRs()
	if err != nil {
		warnf("reading followed PRs: %v", err)
		return
	}
	for _, rec := range prs {
		if err := d.PollPR(rec); err != nil {
			warnf("%s %s: %v", rec.Repo, rec.Name, err)
		}
	}
}

// LandQueued lands the bookmarks the close hook queued as their last task closed,
// so `td approve` doesn't wait on a fetch, rebase, push and PR. Each request
// is tried once: Land reports its own failures with the command to retry.
func (d *Daemon) LandQueued() {
	reqs, err := d.Store.QueuedLands()
	if err != nil {
		warnf("reading queued landings: %v", err)
		return
	}
	for _, req := range reqs {
		if err := d.landQueued(req); err != nil {
			warnf("landing %s %s: %v", req.Repo, req.Name, err)
		}
		if err := d.Store.DoneLand(req); err != nil {
			warnf("dropping queued landing: %v", err)
		}
	}
}

func (d *Daemon) landQueued(req state.LandRequest) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, req.Repo)
	if err != nil {
		return err
	}
	l, err := land.New(d.R, repo, "")
	if err == nil {
		err = l.Land(req.Name)
	}
	if err != nil && !errors.Is(err, land.ErrNotLanded) {
		repo.Notify(req.Name, "not landed: "+err.Error()+"; run 'remit land "+req.Name+"' to retry", "request")
	}
	return nil
}

// PruneAll removes finished workspaces in every registered repo, so agents
// and the user don't have to run `remit prune`.
func (d *Daemon) PruneAll() {
	roots, err := d.Store.Repos()
	if err != nil {
		warnf("reading repos: %v", err)
		return
	}
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		repo, err := ws.Open(d.R, d.Store, d.Config, root)
		if err == nil {
			var l *land.Lander
			if l, err = land.New(d.R, repo, ""); err == nil {
				err = l.Prune("", false)
			}
		}
		if err != nil {
			warnf("pruning %s: %v", root, err)
		}
	}
}

// PollPR checks one followed PR. Errors leave it followed, to retry next poll.
func (d *Daemon) PollPR(rec state.PR) error {
	if _, err := os.Stat(rec.Repo); err != nil {
		return d.Store.DeletePR(rec.Repo, rec.Name)
	}
	repo, err := ws.Open(d.R, d.Store, d.Config, rec.Repo)
	if err != nil {
		return err
	}
	// The landing lock keeps a concurrent `remit land` from rewriting the record.
	unlock, err := d.Store.Lock("land-" + repo.Name + "-" + rec.Name)
	if err != nil {
		return err
	}
	defer unlock()
	l, err := land.New(d.R, repo, rec.Login)
	if err != nil {
		return err
	}
	pr, err := l.GH.View(rec.Number)
	if err != nil {
		return err
	}
	switch pr.State {
	case "MERGED":
		repo.Notify(rec.Name, "merged: "+pr.URL, "done")
		return l.Merged(rec.Name)
	case "CLOSED":
		repo.Notify(rec.Name, "closed without merging; workspace kept (remove it with 'remit done "+rec.Name+"')", "request")
		return d.Store.DeletePR(rec.Repo, rec.Name)
	}
	// A PR whose workspace is gone is still followed: its merge has to land
	// the bookmarks waiting on it, and comments for its missing agent reach
	// the user through Tell.

	inline, err := l.GH.InlineComments(pr.Number)
	if err != nil {
		return err
	}
	if count, authors, latest := Activity(pr, inline, rec.SeenAt); count > 0 {
		msg := fmt.Sprintf("PR %s has %d new review comment(s) from %s: gh pr view %d --comments, and inline ones with gh api repos/{owner}/{repo}/pulls/%d/comments. Fix them here, push with `jj git push -b %s`, and answer on the PR with `remit task reply -m \"...\"`. Never merge it.",
			pr.URL, count, strings.Join(authors, ", "), pr.Number, pr.Number, rec.Name)
		if err := repo.Tell(rec.Name, msg); err != nil {
			return err
		}
		rec.SeenAt = latest
	}
	if failing := pr.Failing(); len(failing) > 0 && pr.HeadRefOid != rec.FailingHead {
		msg := fmt.Sprintf("Checks are failing on PR %s: %s. Inspect them (gh pr checks %d; gh run view --log-failed), fix them in this workspace, and push with `jj git push -b %s`.",
			pr.URL, strings.Join(failing, ", "), pr.Number, rec.Name)
		if err := repo.Tell(rec.Name, msg); err != nil {
			return err
		}
		rec.FailingHead = pr.HeadRefOid
	}
	// UNKNOWN means GitHub is still computing mergeability; the next poll decides.
	switch pr.Mergeable {
	case "CONFLICTING":
		if pr.HeadRefOid != rec.ConflictHead {
			msg := fmt.Sprintf("PR %s conflicts with trunk. Resolve it in this workspace: `jj git fetch`, then `jj rebase -b %s -d 'trunk()'`, then resolve each commit in `jj log -r 'conflicts()'` keeping both trunk's changes and yours. Run the tests for the code you touched, and push with `jj git push -b %s`. Never move the bookmark or merge the PR.",
				pr.URL, rec.Name, rec.Name)
			if err := repo.Tell(rec.Name, msg); err != nil {
				return err
			}
			rec.ConflictHead = pr.HeadRefOid
		}
	case "MERGEABLE":
		rec.ConflictHead = ""
	}
	return d.Store.SavePR(rec)
}

// CheckAgents blocks in-progress tasks whose agent is gone, returns rejected
// tasks to their agent, validates tasks labelled for it and epics whose
// tasks are all in review, then starts agents in the slots left, in every
// registered repo (pickup only where the repo has opted in).
func (d *Daemon) CheckAgents() {
	roots, err := d.Store.Repos()
	if err != nil {
		warnf("reading repos: %v", err)
		return
	}
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			if err := d.Store.DeleteRepo(root); err != nil {
				warnf("forgetting %s: %v", root, err)
			}
			continue
		}
		// Before the agent check, which would block a task whose launch
		// stopped before its agent started.
		if err := d.ResumeLaunches(root); err != nil {
			warnf("finishing launches in %s: %v", root, err)
		}
		if err := d.CheckRepoAgents(root); err != nil {
			warnf("checking agents in %s: %v", root, err)
			// A dead agent still counts until it is blocked, and herdr
			// failing here would fail the launch after labelling the task.
			continue
		}
		if err := d.ReturnRejected(root); err != nil {
			warnf("returning rejected tasks in %s: %v", root, err)
		}
		if err := d.Validate(root); err != nil {
			warnf("validating tasks in %s: %v", root, err)
		}
		if err := d.ValidateEpics(root); err != nil {
			warnf("validating epics in %s: %v", root, err)
		}
		if err := d.PickupRepo(root); err != nil {
			warnf("picking up tasks in %s: %v", root, err)
		}
	}
}

// CheckRepoAgents blocks each in-progress task of root's td database whose
// bookmark's tab, or the agent in it, is gone. An open task with a bookmark
// counts as running too, so it is blocked the same way once ws.AgentGrace has
// passed since it was last updated (labelled, for a launch) and its agent has
// still not shown up, or, for a rejected task, since watchd returned it to an
// agent. A blocked task is neither, so it is blocked once. A
// herdr error stops the check before any task is blocked on its account.
func (d *Daemon) CheckRepoAgents(root string) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, root)
	if err != nil {
		return err
	}
	tasks := td.TD{R: d.R, Dir: repo.Root}
	open, err := tasks.Open()
	if err != nil {
		return err
	}
	for _, task := range open {
		bookmark := task.Label("bookmark")
		if bookmark == "" || task.Status != "in_progress" && (task.Status != "open" || Launching(task)) {
			continue
		}
		if task.Status == "open" {
			if wait, err := d.returning(repo, tasks, task); err != nil {
				return err
			} else if wait {
				continue
			}
		}
		name := repo.Name
		if r := task.Label("repo"); r != "" {
			name = r
		}
		label := "ai · " + name + "-" + bookmark
		tab, err := repo.Herdr.TabID(label)
		if err != nil {
			return err
		}
		reason := "agent gone: tab " + label + " closed"
		if tab != "" {
			agent, err := repo.Herdr.AgentInTab(tab)
			if err != nil {
				return err
			}
			if agent != nil {
				if name == repo.Name {
					if err := checkConflict(repo, tasks, task, bookmark); err != nil {
						return err
					}
				}
				continue
			}
			reason = "agent gone: no agent in tab " + label
		}
		reason += ". run: remit run " + task.ID
		// Told first: once blocked, the task is not checked again.
		repo.Notify(bookmark, task.ID+" blocked: "+reason, "request")
		if err := tasks.Block(task.ID, reason); err != nil {
			return fmt.Errorf("blocking %s: %w", task.ID, err)
		}
	}
	return nil
}

// checkConflict blocks task when its own commits on bookmark, or its agent's
// working copy, are conflicted, as jj leaves them when it rebases them onto a
// rewritten parent, and tells the agent which files to resolve. Commits under
// another bookmark belong to that bookmark's task, not this one.
func checkConflict(repo *ws.Repo, tasks td.TD, task td.Task, bookmark string) error {
	own := jj.Bookmark(bookmark)
	if info, err := os.Stat(repo.Dir(bookmark)); err == nil && info.IsDir() {
		own += " | " + jj.WorkingCopy(bookmark)
	}
	revset := "(trunk()..(" + own + ")) ~ ::(bookmarks() ~ " + jj.Bookmark(bookmark) + ")"
	change, files, err := repo.JJ.FirstConflict(revset)
	if err != nil || change == "" {
		return err
	}
	reason := "rebase conflict in " + change + ": " + strings.Join(files, ", ")
	// Told first: once blocked, the task is not checked again.
	repo.Notify(bookmark, task.ID+" blocked: "+reason, "request")
	msg := fmt.Sprintf("Your base was rewritten and the rebase left commit %s conflicted in %s. %s is blocked until you resolve it: fix the conflicts in this workspace (jj new %s, edit the files, jj squash), then run `td unblock %s && td start %s` and carry on.",
		change, strings.Join(files, ", "), task.ID, change, task.ID, task.ID)
	if err := repo.Tell(bookmark, msg); err != nil {
		return err
	}
	if err := tasks.Block(task.ID, reason); err != nil {
		return fmt.Errorf("blocking %s: %w", task.ID, err)
	}
	return nil
}

// Launching reports whether an open task was updated within ws.AgentGrace, so
// its agent may still be starting. A missing or unreadable time counts as old.
func Launching(t td.Task) bool {
	at, err := time.Parse(time.RFC3339Nano, t.UpdatedAt)
	return err == nil && time.Since(at) < ws.AgentGrace
}

// Activity counts review activity newer than seen, leaving out the agent's own
// replies (they end with land.Marker), and returns its authors and the newest
// timestamp. GitHub timestamps are RFC 3339 in UTC, so they order as strings.
func Activity(pr *gh.PR, inline []gh.InlineComment, seen string) (count int, authors []string, latest string) {
	type item struct{ who, at, body string }
	var items []item
	for _, r := range pr.Reviews {
		items = append(items, item{r.Author.Login, r.SubmittedAt, r.Body})
	}
	for _, c := range pr.Comments {
		items = append(items, item{c.Author.Login, c.CreatedAt, c.Body})
	}
	for _, c := range inline {
		items = append(items, item{c.User.Login, c.CreatedAt, c.Body})
	}
	who := map[string]bool{}
	latest = seen
	for _, it := range items {
		if it.at == "" || it.at <= seen || strings.Contains(it.body, land.Marker) {
			continue
		}
		count++
		who[it.who] = true
		if it.at > latest {
			latest = it.at
		}
	}
	for w := range who {
		authors = append(authors, w)
	}
	sort.Strings(authors)
	return count, authors, latest
}

// warnf reports what watchd carries on past. The service's stderr goes to
// the journal, which remit log does not read, so it is logged as well.
func warnf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "watchd: "+format+"\n", args...)
	logx.Printf(format, args...)
}
