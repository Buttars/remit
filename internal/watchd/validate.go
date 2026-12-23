package watchd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/pickup"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

// reviewKey tells one review of a task from the next: the timestamp of its
// newest rejection, "" before the first. Every review after the first follows
// a rejection, and `td review --reason` logs no fixed submit message to key on.
func reviewKey(t td.Task) string {
	key := ""
	var at time.Time
	for _, l := range t.Logs {
		ts, err := time.Parse(time.RFC3339Nano, l.Timestamp)
		if err == nil && isRejection(l.Message) && ts.After(at) {
			key, at = l.Timestamp, ts
		}
	}
	return key
}

// Validate moves root's validate-labelled tasks through Validating: it clears
// validations that are over, restarts those whose session is gone, and starts
// a validate session on each such task that enters review, as slots allow.
func (d *Daemon) Validate(root string) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, root)
	if err != nil {
		return err
	}
	tasks := td.TD{R: d.R, Dir: repo.Root}
	open, err := tasks.Open()
	if err != nil {
		return err
	}
	recs, err := d.Store.Validations(repo.Root)
	if err != nil {
		return err
	}
	var failed []error
	for _, rec := range recs {
		if rec.Cleared || rec.Epic {
			continue
		}
		if err := d.followValidation(repo, tasks, open, rec); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", rec.Task, err))
		}
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	if open, err = tasks.Open(); err != nil {
		return err
	}
	slots := repo.Settings.MaxSessions - Running(open)
	for _, t := range open {
		if slots <= 0 {
			break
		}
		if t.Status != "in_review" || !slices.Contains(t.Labels, ws.ValidateLabel) || slices.Contains(t.Labels, ws.Validating) ||
			t.Label("bookmark") == "" || t.Label("repo") != "" && t.Label("repo") != repo.Name {
			continue
		}
		full, err := tasks.Show(t.ID)
		if err != nil {
			return err
		}
		key := reviewKey(full)
		rec, err := d.Store.LoadValidation(repo.Root, t.ID)
		if err != nil {
			return err
		}
		if rec != nil && rec.Rejected == key && rec.Verdict != "" {
			continue
		}
		started := func(name string) { repo.Notify(t.Label("bookmark"), "validating "+t.ID+" in "+name, "done") }
		name, err := repo.LaunchValidate(tasks, full, key, started)
		if err != nil && name == "" {
			failed = append(failed, fmt.Errorf("validating %s: %w", t.ID, err))
			continue
		}
		slots--
		if err != nil {
			repo.Notify(name, "starting validation of "+t.ID+" failed: "+err.Error(), "request")
			return errors.Join(append(failed, fmt.Errorf("validating %s: %w", t.ID, err))...)
		}
	}
	return errors.Join(failed...)
}

// followValidation clears a validation once its verdict is in and its session
// has finished its turn, or once its task has left Validating without one. A
// session gone before its verdict is cleared and forgotten, so the task is
// validated afresh.
func (d *Daemon) followValidation(repo *ws.Repo, tasks td.TD, open []td.Task, rec state.Validation) error {
	i := slices.IndexFunc(open, func(t td.Task) bool { return t.ID == rec.Task })
	tab, alive, idle, err := session(repo, rec.Name)
	if err != nil {
		return err
	}
	if rec.Verdict != "" {
		if alive && !idle {
			return nil
		}
		return repo.ClearValidation(rec)
	}
	if i >= 0 && open[i].Status == "in_review" && !slices.Contains(open[i].Labels, ws.Validating) {
		// Its launch stopped before labelling the task: start it afresh.
		if err := repo.ClearValidation(rec); err != nil {
			return err
		}
		return d.Store.DeleteValidation(repo.Root, rec.Task)
	}
	if i < 0 || !ws.IsValidating(open[i]) {
		if i >= 0 && slices.Contains(open[i].Labels, ws.Validating) {
			if err := tasks.RemoveLabel(rec.Task, ws.Validating); err != nil {
				return err
			}
		}
		repo.Notify(rec.Name, "validation of "+rec.Task+" stopped: the task left review", "done")
		return repo.ClearValidation(rec)
	}
	if alive || tab != "" && time.Since(rec.Since) < ws.AgentGrace {
		return nil
	}
	repo.Notify(open[i].Label("bookmark"), "validate session for "+rec.Task+" is gone without a verdict; starting a new one", "request")
	// Unlabelled first: a cleared record is not followed again, so the label
	// would stay and keep the task from being validated afresh.
	if err := tasks.RemoveLabel(rec.Task, ws.Validating); err != nil {
		return err
	}
	if err := repo.ClearValidation(rec); err != nil {
		return err
	}
	return d.Store.DeleteValidation(repo.Root, rec.Task)
}

// session reports on validate session name's tab: its ID ("" when gone),
// whether an agent runs there and whether that agent is idle (true when none
// does).
func session(repo *ws.Repo, name string) (tab string, alive, idle bool, err error) {
	tab, err = repo.Herdr.TabID(repo.TabLabel(name))
	if err != nil || tab == "" {
		return tab, false, false, err
	}
	agent, err := repo.Herdr.AgentInTab(tab)
	if err != nil {
		return "", false, false, err
	}
	return tab, agent != nil, agent == nil || agent.Idle(), nil
}

// GapReport prefixes the comment `remit task verdict gap` posts on an epic.
const GapReport = "Gap report: "

// ValidateEpics validates every epic of root against its outcomes once all
// its tasks are in review or approved, on the top of their stack. It follows
// the validations already running first: clearing those that are over,
// restarting those whose session is gone. An epic is validated again whenever
// its tasks change state: fix tasks are added, or a rejected task is back in
// review.
func (d *Daemon) ValidateEpics(root string) error {
	repo, err := ws.Open(d.R, d.Store, d.Config, root)
	if err != nil {
		return err
	}
	tasks := td.TD{R: d.R, Dir: repo.Root}
	all, err := tasks.All()
	if err != nil {
		return err
	}
	recs, err := d.Store.Validations(repo.Root)
	if err != nil {
		return err
	}
	var failed []error
	for _, rec := range recs {
		if !rec.Epic || rec.Cleared {
			continue
		}
		if err := d.followEpicValidation(repo, tasks, all, rec); err != nil {
			failed = append(failed, fmt.Errorf("epic %s: %w", rec.Task, err))
		}
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	if all, err = tasks.All(); err != nil {
		return err
	}
	slots := repo.Settings.MaxSessions - Running(all)
	byID := make(map[string]td.Task, len(all))
	children := map[string][]string{}
	for _, t := range all {
		byID[t.ID] = t
		if t.ParentID != "" {
			children[t.ParentID] = append(children[t.ParentID], t.ID)
		}
	}
	for _, epic := range all {
		if slots <= 0 {
			break
		}
		if epic.Type != "epic" || epic.Status == "closed" || epic.Status == "blocked" ||
			slices.Contains(epic.Labels, ws.Validating) || slices.Contains(epic.Labels, pickup.NeedsInfo) ||
			!allInReview(children[epic.ID], byID) {
			continue
		}
		if len(pickup.EpicMissing(epic, repo.Settings.Known())) > 0 {
			continue
		}
		v, skip, err := d.epicValidation(repo, tasks, epic.ID, children[epic.ID], byID)
		if err != nil {
			failed = append(failed, fmt.Errorf("epic %s: %w", epic.ID, err))
			continue
		}
		if skip != "" {
			d.tellOnce(repo, epic.ID, "epic "+epic.ID+" is not validated: "+skip)
			continue
		}
		rec, err := d.Store.LoadValidation(repo.Root, epic.ID)
		if err != nil {
			return err
		}
		if rec != nil && (!rec.Cleared || rec.Key == v.Key) {
			continue
		}
		started := func(name string) { repo.Notify(name, "validating epic "+epic.ID+" on "+v.Bookmark, "done") }
		name, err := repo.LaunchEpicValidate(tasks, epic.ID, v, started)
		if err != nil && name == "" {
			failed = append(failed, fmt.Errorf("validating epic %s: %w", epic.ID, err))
			continue
		}
		slots--
		delete(d.told, repo.Root+" "+epic.ID)
		if err != nil {
			repo.Notify(name, "starting validation of epic "+epic.ID+" failed: "+err.Error(), "request")
			return errors.Join(append(failed, fmt.Errorf("validating epic %s: %w", epic.ID, err))...)
		}
	}
	return errors.Join(failed...)
}

// allInReview reports whether an epic with tasks ids has them all in review
// or approved, at least one still in review.
func allInReview(ids []string, byID map[string]td.Task) bool {
	review := false
	for _, id := range ids {
		switch byID[id].Status {
		case "in_review":
			review = true
		case "closed":
		default:
			return false
		}
	}
	return review
}

// epicValidation finds what epic, whose tasks are ids, is validated on. skip
// says why it can't be: its tasks are on separate branches, or one in review
// has no bookmark in this repo.
func (d *Daemon) epicValidation(repo *ws.Repo, tasks td.TD, epic string, ids []string, byID map[string]td.Task) (ws.EpicValidation, string, error) {
	on, skip, err := StackBase(repo, ids, byID)
	if err != nil || skip != "" {
		return ws.EpicValidation{}, skip, err
	}
	if on == "" {
		return ws.EpicValidation{}, "its tasks in review have no work that is not on trunk", nil
	}
	v := ws.EpicValidation{Bookmark: on}
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		t, err := tasks.Show(id)
		if err != nil {
			return v, "", err
		}
		keys = append(keys, id+"@"+reviewKey(t))
		if v.TopTask == "" && t.Status == "in_review" && t.Label("bookmark") == on {
			v.TopTask = id
		}
	}
	slices.Sort(keys)
	v.Key = strings.Join(keys, " ")
	comments, err := tasks.Comments(epic)
	if err != nil {
		return v, "", err
	}
	v.Revalidate = slices.ContainsFunc(comments, func(c td.Comment) bool { return strings.HasPrefix(c.Text, GapReport) })
	return v, "", nil
}

// tellOnce notifies the user why an epic is not validated, once per reason,
// rather than on every check.
func (d *Daemon) tellOnce(repo *ws.Repo, epic, why string) {
	key := repo.Root + " " + epic
	if d.told[key] == why {
		return
	}
	if d.told == nil {
		d.told = map[string]string{}
	}
	d.told[key] = why
	repo.Notify(repo.Name, why, "request")
}

// followEpicValidation clears an epic's validation once its session has
// finished its turn after a pass or after steering, and stops one whose epic
// closed or one of whose tasks left review before a verdict. A session gone
// before its verdict is replaced. One gone while its gaps wait on the user
// leaves its epic unblocked, so a fresh session revalidates it with the gap
// report to go on.
func (d *Daemon) followEpicValidation(repo *ws.Repo, tasks td.TD, all []td.Task, rec state.Validation) error {
	tab, alive, idle, err := session(repo, rec.Name)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(t td.Task) bool { return t.ID == rec.Task })
	open := i >= 0 && all[i].Status != "closed"
	labelled := i >= 0 && slices.Contains(all[i].Labels, ws.Validating)
	switch rec.Verdict {
	case "pass", "steered":
		if alive && !idle {
			return nil
		}
		return repo.ClearValidation(rec)
	case "gap":
		if alive {
			return nil
		}
		repo.Notify(rec.Name, "validate session for epic "+rec.Task+" is gone before its gaps were steered; validating it afresh", "request")
		if open && all[i].Status == "blocked" {
			if err := tasks.Unblock(rec.Task); err != nil {
				return err
			}
		}
	default:
		byID := make(map[string]td.Task, len(all))
		var ids []string
		for _, t := range all {
			byID[t.ID] = t
			if t.ParentID == rec.Task {
				ids = append(ids, t.ID)
			}
		}
		switch {
		case !open:
			repo.Notify(rec.Name, "validation of epic "+rec.Task+" stopped: the epic is closed", "done")
		case !allInReview(ids, byID):
			repo.Notify(rec.Name, "validation of epic "+rec.Task+" stopped: one of its tasks left review", "done")
		case alive || tab != "" && time.Since(rec.Since) < ws.AgentGrace:
			return nil
		default:
			repo.Notify(rec.Name, "validate session for epic "+rec.Task+" is gone without a verdict; starting a new one", "request")
		}
	}
	// Unlabelled first: a cleared record is not followed again, so the label
	// would stay and keep the epic from being validated afresh. Its key goes
	// too, should the record outlive a stop before it is deleted.
	if labelled {
		if err := tasks.RemoveLabel(rec.Task, ws.Validating); err != nil {
			return err
		}
	}
	rec.Key = ""
	if err := repo.ClearValidation(rec); err != nil {
		return err
	}
	return d.Store.DeleteValidation(repo.Root, rec.Task)
}
