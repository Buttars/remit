package watchd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/pickup"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

// Running counts the sessions taking a slot: one per bookmark of open or
// in-progress tasks, and one per validating task or epic. An open task with a
// bookmark has an agent that has not started it yet. Blocked and other
// in-review tasks leave their slot free, as does an epic blocked on its gaps.
// The limit is per td database, so a task whose repo: label puts its bookmark
// in another repo still counts here.
func Running(tasks []td.Task) int {
	seen := map[string]bool{}
	for _, t := range tasks {
		if ws.IsValidating(t) || t.Type == "epic" && slices.Contains(t.Labels, ws.Validating) && t.Status != "blocked" && t.Status != "closed" {
			seen["validate "+t.ID] = true
		}
		if b := t.Label("bookmark"); b != "" && (t.Status == "open" || t.Status == "in_progress") {
			seen[b] = true
		}
	}
	return len(seen)
}

// ResumeLaunches finishes root's agent launches that stopped part way,
// whether pickup or `remit run` started them.
func (d *Daemon) ResumeLaunches(root string) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, root)
	if err != nil {
		return err
	}
	return repo.ResumeLaunches(td.TD{R: d.R, Dir: repo.Root}, func(l state.Launch) {
		repo.Notify(l.Name, startedOn(l.Task, l.On), "done")
	})
}

func startedOn(task, on string) string {
	if on == "" {
		return "started on " + task
	}
	return "started on " + task + ", stacked on " + on
}

// PickupRepo starts agents on root's tasks that can be picked up, until the
// repo runs max-sessions of them. It does nothing unless pickup is on for
// the repo.
func (d *Daemon) PickupRepo(root string) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, root)
	if err != nil {
		return err
	}
	if !repo.Settings.Pickup {
		return nil
	}
	tasks := td.TD{R: d.R, Dir: repo.Root}
	all, err := tasks.All()
	if err != nil {
		return err
	}
	known := repo.Settings.Known()
	if actions := pickup.NeedsInfoActions(all, known); len(actions) > 0 {
		if err := pickup.Apply(tasks, actions); err != nil {
			return err
		}
		if all, err = tasks.All(); err != nil {
			return err
		}
	}
	slots := repo.Settings.MaxSessions - Running(all)
	if slots <= 0 {
		return nil
	}
	now := time.Now()
	// Eligible without deps narrows the tasks worth a `td dep` call each.
	deps := map[string][]string{}
	for _, t := range pickup.Eligible(all, nil, known, now) {
		if deps[t.ID], err = tasks.Deps(t.ID); err != nil {
			return err
		}
	}
	eligible := pickup.Eligible(all, deps, known, now)
	if len(eligible) == 0 {
		return nil
	}
	byID := make(map[string]td.Task, len(all))
	for _, t := range all {
		byID[t.ID] = t
	}
	var failed []error
	for _, t := range eligible {
		if slots == 0 {
			break
		}
		on, skip, err := StackBase(repo, deps[t.ID], byID)
		if err != nil {
			return err
		}
		if skip != "" {
			warnf("%s: skipping %s: %s", repo.Root, t.ID, skip)
			continue
		}
		// Eligible has just applied the checks Force skips, so repeating them
		// would only cost another td list and td dep per launch.
		started := func(name string) { repo.Notify(name, startedOn(t.ID, on), "done") }
		name, err := repo.Launch(tasks, ws.Launch{Task: t.ID, On: on, NoWait: true, Force: true, Started: started})
		if err != nil && name == "" {
			// Nothing was labelled, so the task stays eligible; going on to
			// the next keeps one bad task from starving the rest.
			failed = append(failed, fmt.Errorf("launching %s: %w", t.ID, err))
			continue
		}
		slots--
		if err != nil {
			// Past the label, a failure is most likely herdr's, and would
			// strand every further task the same way.
			repo.Notify(name, "launching an agent for "+t.ID+" failed: "+err.Error()+". run: remit run "+t.ID, "request")
			return errors.Join(append(failed, fmt.Errorf("launching %s: %w", t.ID, err))...)
		}
	}
	return errors.Join(failed...)
}

// SplitDeps is StackBase's skip for a task whose dependencies' bookmarks
// diverge.
const SplitDeps = "its dependencies are on separate branches"

// StackBase picks the bookmark a task builds on: the one bookmark of its
// dependencies that has not reached trunk yet, or the topmost when they lie
// on one line. skip says why the task can't start yet: its dependencies are
// on separate branches, or one in review has no bookmark in this repo.
func StackBase(repo *ws.Repo, deps []string, byID map[string]td.Task) (on, skip string, err error) {
	var marks []string
	for _, id := range deps {
		dep := byID[id]
		inReview := dep.Status == "in_review"
		if r := dep.Label("repo"); r != "" && r != repo.Name {
			if inReview {
				return "", "dependency " + id + " is in review in repo " + r, nil
			}
			continue
		}
		b := dep.Label("bookmark")
		if b == "" {
			if inReview {
				return "", "dependency " + id + " is in review without a bookmark", nil
			}
			continue
		}
		if slices.Contains(marks, b) {
			continue
		}
		exists, err := repo.JJ.Has(jj.Bookmark(b))
		if err != nil {
			return "", "", err
		}
		if !exists {
			if inReview {
				return "", "dependency " + id + "'s bookmark " + b + " is missing", nil
			}
			continue
		}
		unlanded, err := repo.JJ.Has(jj.Bookmark(b) + " ~ ::trunk()")
		if err != nil {
			return "", "", err
		}
		if unlanded {
			marks = append(marks, b)
		}
	}
	switch len(marks) {
	case 0:
		return "", "", nil
	case 1:
		return marks[0], "", nil
	}
	split := SplitDeps
	revsets := make([]string, len(marks))
	for i, m := range marks {
		revsets[i] = jj.Bookmark(m)
	}
	heads, err := repo.JJ.Revs("heads(" + strings.Join(revsets, " | ") + ")")
	if err != nil || len(heads) != 1 {
		return "", split, err
	}
	names, err := repo.JJ.BookmarkNames(heads[0])
	if err != nil {
		return "", "", err
	}
	for _, m := range marks {
		if slices.Contains(names, m) {
			return m, "", nil
		}
	}
	return "", split, nil
}
