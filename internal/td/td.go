// Package td wraps the td task CLI calls Remit needs.
package td

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/run"
)

// TD runs td in Dir, which selects the task database.
type TD struct {
	R   run.Runner
	Dir string
}

type Task struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Type        string   `json:"type,omitempty"`
	ParentID    string   `json:"parent_id,omitempty"`
	Status      string   `json:"status"`
	Labels      []string `json:"labels"`
	Description string   `json:"description,omitempty"`
	Acceptance  string   `json:"acceptance,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	CreatedAt   string   `json:"created_at,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
	// DeferUntil is a local YYYY-MM-DD date.
	DeferUntil string `json:"defer_until,omitempty"`
	// ImplementerSession is the td session that last started the task.
	ImplementerSession string `json:"implementer_session,omitempty"`
	// Logs are filled by Show only.
	Logs []Log `json:"logs,omitempty"`
}

type Log struct {
	Message   string `json:"message"`
	Timestamp string `json:"timestamp"`
}

type Comment struct {
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// LastLog returns the newest of the task's logs.
func (t Task) LastLog() (Log, bool) {
	var last Log
	var lastAt time.Time
	found := false
	for _, l := range t.Logs {
		at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
		if err != nil {
			continue
		}
		if !found || !at.Before(lastAt) {
			last, lastAt, found = l, at, true
		}
	}
	return last, found
}

// Label returns the value of the task's first `key:value` label.
func (t Task) Label(key string) string {
	for _, l := range t.Labels {
		if v, ok := strings.CutPrefix(l, key+":"); ok {
			return v
		}
	}
	return ""
}

func (t TD) json(v any, args ...string) error {
	out, err := t.R.Run(run.Cmd{Dir: t.Dir, Name: "td", Args: append(args, "--json")})
	var failure struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	// td reports errors as JSON on stdout.
	if json.Unmarshal([]byte(out), &failure) == nil && failure.Error.Message != "" {
		return errors.New(failure.Error.Message)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("td %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (t TD) Show(id string) (Task, error) {
	var task Task
	err := t.json(&task, "show", id)
	return task, err
}

// WithLabel lists every task, closed included, carrying label.
func (t TD) WithLabel(label string) ([]Task, error) {
	var tasks []Task
	err := t.json(&tasks, "list", "--all", "--limit", "0", "--labels", label)
	return tasks, err
}

// Open lists every task that is not closed or deferred.
func (t TD) Open() ([]Task, error) {
	var tasks []Task
	err := t.json(&tasks, "list", "--limit", "0")
	return tasks, err
}

func (t TD) InProgress() ([]Task, error) {
	var tasks []Task
	err := t.json(&tasks, "list", "--status", "in_progress", "--limit", "0")
	return tasks, err
}

func (t TD) Block(id, reason string) error {
	var out any
	return t.json(&out, "block", id, "--reason", reason)
}

func (t TD) InReview() ([]Task, error) {
	var tasks []Task
	err := t.json(&tasks, "in-review")
	return tasks, err
}

// All lists every task, closed and deferred included.
func (t TD) All() ([]Task, error) {
	var tasks []Task
	err := t.json(&tasks, "list", "--all", "--limit", "0")
	return tasks, err
}

// Deps returns the IDs of the tasks id depends on.
func (t TD) Deps(id string) ([]string, error) {
	var out struct {
		Dependencies []string `json:"dependencies"`
	}
	err := t.json(&out, "dep", id)
	return out.Dependencies, err
}

func (t TD) Comments(id string) ([]Comment, error) {
	var out []Comment
	err := t.json(&out, "comments", id)
	return out, err
}

func (t TD) AddLabel(id, label string) error {
	return t.do("update", id, "--add-label", label)
}

func (t TD) RemoveLabel(id, label string) error {
	return t.do("update", id, "--remove-label", label)
}

func (t TD) Comment(id, text string) error {
	return t.do("comment", id, text)
}

// Reject returns an in-review task to open, logging reason as td's
// "Rejected: reason".
func (t TD) Reject(id, reason string) error {
	return t.do("reject", id, "--reason", reason)
}

func (t TD) do(args ...string) error {
	_, err := t.R.Run(run.Cmd{Dir: t.Dir, Name: "td", Args: args})
	return err
}

// Unblock returns a blocked task to open.
func (t TD) Unblock(id string) error {
	return t.do("unblock", id)
}

// Unstart returns an in-progress task to open, whichever session started it.
func (t TD) Unstart(id string) error {
	return t.do("unstart", id)
}
