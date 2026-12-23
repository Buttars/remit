// Package pickup decides which td tasks an agent may start on its own
// (ADR-0001, ADR-0002), and labels the ones that are not specified.
package pickup

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/td"
)

const (
	Hold      = "hold"
	NeedsInfo = "needs-info"
)

// Agent is the agent a task's session runs in: its agent: label, else plan
// for an epic and build for anything else. labels lists every agent: label,
// so a caller can refuse a task that names more than one.
func Agent(t td.Task) (name string, labels []string) {
	for _, l := range t.Labels {
		if v, ok := strings.CutPrefix(l, "agent:"); ok {
			labels = append(labels, v)
		}
	}
	switch {
	case len(labels) > 0:
		return labels[0], labels
	case t.Type == "epic":
		return Plan, nil
	}
	return "build", nil
}

// Plan is the agent of a plan task: its plan is a Plan: comment on it that
// the user approves, and build tasks depending on it wait for that approval.
const Plan = "plan"

func IsPlan(t td.Task) bool {
	name, _ := Agent(t)
	return name == Plan
}

// Missing names what a task needs before it is specified: a description,
// acceptance criteria unless it is a plan task (ADR-0002), and, when it names
// an agent, a single one of known. An unnamed default agent need not be
// known: without settings for it the harness starts in its own default.
func Missing(t td.Task, known []string) []string {
	var m []string
	if strings.TrimSpace(t.Description) == "" {
		m = append(m, "description")
	}
	if strings.TrimSpace(t.Acceptance) == "" && !IsPlan(t) {
		m = append(m, "acceptance criteria")
	}
	if a := AgentMissing(t, known); a != "" {
		m = append(m, a)
	}
	return m
}

// EpicMissing names what an epic needs before it is validated: what Missing
// names, and acceptance criteria even though an epic plans without them, as
// they are the outcomes it is validated against.
func EpicMissing(t td.Task, known []string) []string {
	m := Missing(t, known)
	if strings.TrimSpace(t.Acceptance) == "" && !slices.Contains(m, "acceptance criteria") {
		m = append(m, "acceptance criteria")
	}
	return m
}

// AgentMissing is Missing's agent check alone: "" unless t names more than
// one agent, or one that is not in known.
func AgentMissing(t td.Task, known []string) string {
	name, labels := Agent(t)
	switch {
	case len(labels) > 1:
		return "a single agent: label in place of agent:" + strings.Join(labels, ", agent:")
	case len(labels) == 1 && !slices.Contains(known, name):
		configured := "none are configured"
		if len(known) > 0 {
			configured = "configured: " + strings.Join(known, ", ")
		}
		return "a configured agent in place of agent:" + name + " (" + configured + ")"
	}
	return ""
}

func Specified(t td.Task, known []string) bool { return len(Missing(t, known)) == 0 }

// Eligible returns the tasks an agent may pick up, by priority then age.
// tasks must include closed ones so dependencies can be resolved; deps maps a
// task ID to the IDs it depends on; known are the configured agents.
func Eligible(tasks []td.Task, deps map[string][]string, known []string, now time.Time) []td.Task {
	byID := ByID(tasks)
	var out []td.Task
	for _, t := range tasks {
		if t.Status != "open" || t.Type == "epic" || !Specified(t, known) ||
			slices.Contains(t.Labels, NeedsInfo) || t.Label("bookmark") != "" {
			continue
		}
		if len(Blockers(t, deps[t.ID], byID, now)) == 0 {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b td.Task) int {
		return cmp.Or(
			cmp.Compare(rank(a.Priority), rank(b.Priority)),
			created(a).Compare(created(b)),
			cmp.Compare(a.ID, b.ID),
		)
	})
	return out
}

func ByID(tasks []td.Task) map[string]td.Task {
	m := make(map[string]td.Task, len(tasks))
	for _, t := range tasks {
		m[t.ID] = t
	}
	return m
}

// Blockers says why t can't start yet: it is held, deferred past now's date,
// or depends on a task that is not in review or closed. A plan task counts
// only once closed (ADR-0001): its dependents build what the approved plan
// says. deps are t's dependencies; byID holds the tasks, and a dependency it
// lacks counts as missing.
func Blockers(t td.Task, deps []string, byID map[string]td.Task, now time.Time) []string {
	var out []string
	if slices.Contains(t.Labels, Hold) {
		out = append(out, "on hold")
	}
	if t.DeferUntil > now.Format(time.DateOnly) {
		out = append(out, "deferred until "+t.DeferUntil)
	}
	var unmet []string
	missing := MissingDeps(deps, byID)
	for _, d := range deps {
		dep := byID[d]
		switch s := dep.Status; {
		case slices.Contains(missing, d):
			unmet = append(unmet, d+" (missing)")
		case s == "closed", s == "in_review" && !IsPlan(dep):
		case s == "in_review":
			unmet = append(unmet, d+" (plan in_review, needs approval)")
		default:
			unmet = append(unmet, d+" ("+s+")")
		}
	}
	if len(unmet) > 0 {
		out = append(out, "depends on "+strings.Join(unmet, ", "))
	}
	return out
}

// MissingDeps are the deps byID has no task for.
func MissingDeps(deps []string, byID map[string]td.Task) []string {
	var out []string
	for _, d := range deps {
		if byID[d].Status == "" {
			out = append(out, d)
		}
	}
	return out
}

// rank puts a missing or unknown priority after P4.
func rank(p string) int {
	if len(p) == 2 && p[0] == 'P' && p[1] >= '0' && p[1] <= '4' {
		return int(p[1] - '0')
	}
	return 5
}

func created(t td.Task) time.Time {
	c, _ := time.Parse(time.RFC3339Nano, t.CreatedAt)
	return c
}

// Action adds or removes the needs-info label on one task. Comment is set only
// when adding.
type Action struct {
	ID      string
	Add     bool
	Comment string
}

// NeedsInfoActions labels open, unspecified tasks that an agent could
// otherwise pick up, and every unspecified epic that is not closed, since an
// epic's acceptance criteria are the outcomes it is validated against. It
// unlabels them once specified. The label records that the comment was
// posted, so a task is never commented on twice.
func NeedsInfoActions(tasks []td.Task, known []string) []Action {
	var out []Action
	for _, t := range tasks {
		labelled := slices.Contains(t.Labels, NeedsInfo)
		missing := Missing(t, known)
		if t.Type == "epic" {
			missing = EpicMissing(t, known)
		}
		if labelled && len(missing) == 0 {
			out = append(out, Action{ID: t.ID})
			continue
		}
		if labelled || len(missing) == 0 || slices.Contains(t.Labels, Hold) {
			continue
		}
		switch {
		case t.Type == "epic" && t.Status != "closed":
			out = append(out, Action{ID: t.ID, Add: true, Comment: fmt.Sprintf(
				"Needs info: the epic will not be validated until it is specified. decide: add %s",
				strings.Join(missing, " and "))})
		case t.Type != "epic" && t.Status == "open" && t.Label("bookmark") == "":
			out = append(out, Action{ID: t.ID, Add: true, Comment: fmt.Sprintf(
				"Needs info: no agent will pick this task up until it is specified. decide: add %s",
				strings.Join(missing, " and "))})
		}
	}
	return out
}

// newest is the text of the most recent comment, "" when there is none.
func newest(comments []td.Comment) string {
	var text string
	var at time.Time
	for _, c := range comments {
		if ts, err := time.Parse(time.RFC3339Nano, c.CreatedAt); err == nil && !ts.Before(at) {
			text, at = c.Text, ts
		}
	}
	return text
}

// Apply carries out actions, stopping at the first failure.
func Apply(t td.TD, actions []Action) error {
	for _, a := range actions {
		if !a.Add {
			if err := t.RemoveLabel(a.ID, NeedsInfo); err != nil {
				return err
			}
			continue
		}
		// Comment before labelling, so the label never stands without the
		// comment saying what is missing. A comment posted by a run that
		// stopped before its label is the newest one, and is not posted again.
		comments, err := t.Comments(a.ID)
		if err != nil {
			return err
		}
		if newest(comments) != a.Comment {
			if err := t.Comment(a.ID, a.Comment); err != nil {
				return err
			}
		}
		if err := t.AddLabel(a.ID, NeedsInfo); err != nil {
			return err
		}
	}
	return nil
}
