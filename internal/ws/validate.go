package ws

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
)

// Validation is a status between In review and approval (ADR-0005). td has no
// custom statuses, so a validating task is in_review with the Validating
// label. Only tasks labelled ValidateLabel are validated.
const (
	ValidateLabel = "validate"
	Validating    = "validating"
	// ValidateAgent is the agent validate sessions run in.
	ValidateAgent = "validate"
)

// IsValidating reports whether t is in the Validating status.
func IsValidating(t td.Task) bool {
	return t.Status == "in_review" && slices.Contains(t.Labels, Validating)
}

// ValidatePrompt is a validate session's first prompt.
func ValidatePrompt(task, bookmark string) string {
	return "Validate " + task + ": check the work on bookmark " + bookmark + ", checked out in this workspace, against what " + task +
		" was meant to deliver (td show " + task + "). Don't change the work. Give your verdict with `remit task verdict pass -m \"<what you checked>\"`, or `remit task verdict fail -m \"<what is missing or wrong>\"`, which returns it to its build session."
}

// LaunchValidate starts a validate session on task t, which is in review on
// its bookmark: a workspace and bookmark stacked on the build's last commit,
// and a tab running the validate agent. rejected is the review's key
// (state.Validation.Rejected). started runs once the session is set up, just
// before its tab opens.
func (r *Repo) LaunchValidate(tasks td.TD, t td.Task, rejected string, started func(name string)) (string, error) {
	bookmark := t.Label("bookmark")
	rec := state.Validation{Task: t.ID, Rejected: rejected}
	return r.launchValidation(tasks, rec, bookmark, bookmark+"-validate", ValidatePrompt(t.ID, bookmark), started)
}

// EpicValidation is what an epic is validated on: the top bookmark of its
// stack and the task there, which fix tasks stack on. Key is the state of the
// epic's tasks (state.Validation.Key); Revalidate is set once gaps have been
// reported on it.
type EpicValidation struct {
	Bookmark, TopTask, Key string
	Revalidate             bool
}

// LaunchEpicValidate starts a validate session on epic, whose tasks are all in
// review or approved, on the top of their stack.
func (r *Repo) LaunchEpicValidate(tasks td.TD, epic string, v EpicValidation, started func(name string)) (string, error) {
	rec := state.Validation{Task: epic, Epic: true, Key: v.Key}
	return r.launchValidation(tasks, rec, v.Bookmark, v.Bookmark+"-validate-epic", EpicValidatePrompt(epic, v), started)
}

// EpicValidatePrompt is an epic validate session's first prompt.
func EpicValidatePrompt(epic string, v EpicValidation) string {
	p := "Validate epic " + epic + ": check the work on bookmark " + v.Bookmark + ", the top of the epic's stack, checked out in this workspace, against each of " + epic +
		"'s outcomes, its acceptance criteria (td show " + epic + "). Don't change the work."
	if v.Revalidate {
		p += " Gaps were found before: read the gap reports and accepted gaps in `td comments " + epic +
			"`, check that the fixes closed them, and check every outcome again, not only those."
	}
	return p + " If every outcome is met, run `remit task verdict pass -m \"<what you checked>\"`." +
		" Otherwise run `remit task verdict gap -m \"<report>\"`, the report giving for each gap what is missing, the evidence and your recommended fixes;" +
		" it blocks " + epic + " and asks the user to steer. Then wait for the user. Once they decide, create each fix they agree to as a specified task in the epic:" +
		" `td create \"<fix>\" --type task --parent " + epic + " -d \"<goal>\" --acceptance \"<criteria>\" --depends-on <id>`," +
		" the first depending on " + v.TopTask + " and each next one on the one before, so they stack on " + v.Bookmark + "." +
		" Record each gap they dismiss with `td comment " + epic + " \"Accepted gap: <gap>\"`, then run `remit task verdict steered`." +
		" If they dismiss every gap, run `remit task verdict pass -m \"<what you checked>\"` instead."
}

// launchValidation opens rec's validate session on bookmark, as name or the
// first free name after it, with prompt as its first prompt.
func (r *Repo) launchValidation(tasks td.TD, rec state.Validation, bookmark, name, prompt string, started func(name string)) (string, error) {
	b := jj.Bookmark(bookmark)
	if ok, err := r.JJ.Has(b); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("no bookmark %s to validate %s on", bookmark, rec.Task)
	}
	// Commits the build made past its bookmark land with it (Advance), so
	// they are part of what is validated. Without a build workspace the
	// revset fails: the bookmark is all there is.
	base := b
	last := jj.WorkingCopy(bookmark) + "-"
	if ok, err := r.JJ.Has(b + " & ::(" + last + ")"); err == nil && ok {
		base = last
	}
	name, err := Unique(name, func(n string) (bool, error) {
		if r.exists(n) {
			return true, nil
		}
		return r.JJ.BookmarkTaken(n)
	})
	if err != nil {
		return "", err
	}
	// The record comes first, so watchd finds and clears whatever a launch
	// stopped part way leaves behind; the prompt is queued before the tab
	// opens, so no agent is left waiting for one.
	dir := r.Dir(name)
	rec.Repo, rec.Name, rec.Since = r.Root, name, time.Now().UTC()
	if err := r.Store.SaveValidation(rec); err != nil {
		return "", err
	}
	undo := func(err error) (string, error) {
		return "", errors.Join(err, r.dropValidate(name), r.Store.DeleteValidation(r.Root, rec.Task))
	}
	if err := r.JJ.WorkspaceAdd(name, dir, base); err != nil {
		return undo(err)
	}
	if err := r.JJ.BookmarkCreate(name, jj.WorkingCopy(name)); err != nil {
		return undo(err)
	}
	if err := tasks.AddLabel(rec.Task, Validating); err != nil {
		return undo(err)
	}
	if err := r.Store.SaveRepo(r.Root); err != nil {
		return name, err
	}
	note, err := r.allowEnv(name)
	if err != nil {
		return name, err
	}
	if note != "" {
		prompt += " " + note
	}
	if err := r.Store.Enqueue(state.Message{Repo: r.Root, Name: name, Text: prompt}); err != nil {
		return name, err
	}
	started(name)
	agent := agentSession(r.Settings, ValidateAgent, "")
	return name, r.openAgentTab(r.where(""), name, agent, []string{"TD_TASK=" + rec.Task}, false)
}

// Verdict ends the validation of task id: a pass comments verdict on the
// task, a fail rejects it with verdict as the reason, which watchd returns to
// its build session. Either way the task leaves Validating; watchd removes
// the validate workspace once its session is idle. An epic passes, from a
// gap too once the user has dismissed every gap, but never fails: its gaps
// go to the user (Gap).
func (r *Repo) Verdict(tasks td.TD, id string, pass bool, verdict string) error {
	rec, err := r.Store.LoadValidation(r.Root, id)
	if err != nil {
		return err
	}
	if rec != nil && rec.Epic && !rec.Cleared && (rec.Verdict == "" || rec.Verdict == "gap") {
		return r.epicPass(tasks, rec, pass, verdict)
	}
	if rec == nil || rec.Verdict != "" || rec.Cleared {
		return fmt.Errorf("no validation of %s is waiting for a verdict", id)
	}
	t, err := tasks.Show(id)
	if err != nil {
		return err
	}
	if !IsValidating(t) {
		return fmt.Errorf("%s is %s, not validating", id, t.Status)
	}
	rec.Verdict = "fail"
	if pass {
		rec.Verdict = "pass"
		err = tasks.Comment(id, "Validated: "+verdict)
	} else {
		err = tasks.Reject(id, verdict)
	}
	if err != nil {
		return err
	}
	if err := tasks.RemoveLabel(id, Validating); err != nil {
		return err
	}
	if err := r.Store.SaveValidation(*rec); err != nil {
		return err
	}
	bookmark := t.Label("bookmark")
	if pass {
		r.Notify(bookmark, id+" passed validation; ready to approve", "request")
	} else {
		r.Notify(bookmark, id+" failed validation: "+verdict, "done")
	}
	return nil
}

func (r *Repo) epicPass(tasks td.TD, rec *state.Validation, pass bool, verdict string) error {
	if !pass {
		return fmt.Errorf("epic %s can't fail validation: report its gaps with remit task verdict gap -m TEXT", rec.Task)
	}
	if rec.Verdict == "gap" {
		if err := tasks.Unblock(rec.Task); err != nil {
			return err
		}
	}
	if err := tasks.Comment(rec.Task, "Validated: "+verdict); err != nil {
		return err
	}
	if err := tasks.RemoveLabel(rec.Task, Validating); err != nil {
		return err
	}
	rec.Verdict = "pass"
	if err := r.Store.SaveValidation(*rec); err != nil {
		return err
	}
	r.Notify(rec.Name, "epic "+rec.Task+" passed validation", "request")
	return nil
}

func (r *Repo) epicValidation(id, want string) (*state.Validation, error) {
	rec, err := r.Store.LoadValidation(r.Root, id)
	if err != nil {
		return nil, err
	}
	if rec == nil || !rec.Epic || rec.Cleared || rec.Verdict != want {
		state := "waiting for a verdict"
		if want == "gap" {
			state = "waiting on reported gaps"
		}
		return nil, fmt.Errorf("no validation of epic %s is %s", id, state)
	}
	return rec, nil
}

// Gap reports the gaps validation found in epic id: it posts report on the
// epic and blocks it, so the user steers them in the validate session's tab.
// The epic stays Validating until the session runs Steered or a pass.
func (r *Repo) Gap(tasks td.TD, id, report string) error {
	rec, err := r.epicValidation(id, "")
	if err != nil {
		return err
	}
	if err := tasks.Comment(id, "Gap report: "+report); err != nil {
		return err
	}
	if err := tasks.Block(id, "validation found gaps; steer them in tab "+r.TabLabel(rec.Name)); err != nil {
		return err
	}
	rec.Verdict = "gap"
	if err := r.Store.SaveValidation(*rec); err != nil {
		return err
	}
	r.Notify(rec.Name, "epic "+id+" has gaps; steer them in its validate session", "request")
	return nil
}

// Steered ends the steering of epic id's gaps once the session has created
// the agreed fix tasks: it unblocks the epic and lets the session go. Every
// open task of the epic must be specified, so pickup can start the fixes; the
// epic is validated again once they are all in review.
func (r *Repo) Steered(tasks td.TD, known []string, id string) error {
	rec, err := r.epicValidation(id, "gap")
	if err != nil {
		return err
	}
	all, err := tasks.All()
	if err != nil {
		return err
	}
	var fixes, unspecified []string
	for _, t := range all {
		if t.ParentID != id || t.Status != "open" {
			continue
		}
		fixes = append(fixes, t.ID)
		if m := pickup.Missing(t, known); len(m) > 0 {
			unspecified = append(unspecified, t.ID+" (missing "+strings.Join(m, " and ")+")")
		}
	}
	switch {
	case len(fixes) == 0:
		return fmt.Errorf("epic %s has no open fix tasks; create them with td create --parent %s, or run remit task verdict pass -m TEXT if every gap was dismissed", id, id)
	case len(unspecified) > 0:
		return fmt.Errorf("fix tasks are not specified: %s", strings.Join(unspecified, ", "))
	}
	if err := tasks.Unblock(id); err != nil {
		return err
	}
	if err := tasks.RemoveLabel(id, Validating); err != nil {
		return err
	}
	rec.Verdict = "steered"
	if err := r.Store.SaveValidation(*rec); err != nil {
		return err
	}
	r.Notify(rec.Name, "epic "+id+" steered: "+strings.Join(fixes, ", ")+" will close its gaps", "done")
	return nil
}

// ClearValidation removes a validation's workspace, tab and bookmark and
// records that it has. A workspace with changes is kept for the user, as
// removeLanded keeps one.
func (r *Repo) ClearValidation(rec state.Validation) error {
	if err := r.Remove(rec.Name); err != nil {
		r.Notify(rec.Name, "validation over, but kept its workspace: "+err.Error()+"; save or discard its changes, then run 'remit done "+rec.Name+"'", "request")
	}
	if err := r.deleteBookmark(rec.Name); err != nil {
		return err
	}
	rec.Cleared = true
	return r.Store.SaveValidation(rec)
}

func (r *Repo) dropValidate(name string) error {
	return errors.Join(r.Remove(name), r.deleteBookmark(name))
}

func (r *Repo) deleteBookmark(name string) error {
	if ok, err := r.JJ.Has(jj.Bookmark(name)); err != nil || !ok {
		return err
	}
	return r.JJ.BookmarkDelete(name)
}
