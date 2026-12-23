package watchd_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/watchd"
	"github.com/Buttars/kybern/internal/ws"
)

const epicTab = "ai · proj-b-validate-epic"

func child(id, status, bookmark string) td.Task {
	t := spec(id, "Part "+id, status, "P2", "bookmark:"+bookmark)
	t.ParentID = "td-e"
	t.Logs = []td.Log{{Message: "Submitted for review", Timestamp: "2026-12-05T10:00:00-07:00"}}
	return t
}

// epicEnv has epic td-e with td-1 on bookmark a and td-2 on b stacked on a,
// td-1 in review and td-2 still in progress, each with its agent idle in its
// tab.
func epicEnv(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e := testrepo.New(t)
	if err := e.Store.SaveRepo(e.Repo().Root); err != nil {
		t.Fatal(err)
	}
	e.Workspace("a", "master", "a1.txt", "a\n")
	e.Workspace("b", "a", "b1.txt", "b\n")
	e.Tab("a", "idle")
	e.Tab("b", "idle")
	epic := spec("td-e", "Epic", "open", "P2")
	epic.Type = "epic"
	e.Tasks = []td.Task{epic, child("td-1", "in_review", "a"), child("td-2", "in_progress", "b")}
	return e, &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
}

func setStatus(e *testrepo.Env, id, status string) {
	for i := range e.Tasks {
		if e.Tasks[i].ID == id {
			e.Tasks[i].Status = status
		}
	}
}

func epicTabs(e *testrepo.Env, tab string) []string {
	return e.Called("herdr", "--label "+tab)
}

func epicPrompts(e *testrepo.Env) []string {
	msgs, _ := e.Store.Pending()
	var out []string
	for _, m := range msgs {
		if strings.Contains(m.Name, "-validate-epic") {
			out = append(out, m.Text)
		}
	}
	return out
}

func tdIn(e *testrepo.Env) td.TD { return td.TD{R: e.Runner(), Dir: e.Root} }

// gapped runs epicEnv up to a gap report on td-e.
func gapped(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e, d := epicEnv(t)
	setStatus(e, "td-2", "in_review")
	d.CheckAgents()
	if err := e.Repo().Gap(tdIn(e), "td-e", "no docs; evidence: README unchanged; fix: document it"); err != nil {
		t.Fatal(err)
	}
	return e, d
}

func TestEpicValidatesOnTopOfStackOnceEveryTaskIsInReview(t *testing.T) {
	t.Parallel()
	e, d := epicEnv(t)
	d.CheckAgents()
	if got := epicTabs(e, epicTab); len(got) != 0 {
		t.Fatalf("validated with td-2 in progress: %v", got)
	}
	setStatus(e, "td-2", "in_review")
	d.CheckAgents()
	d.CheckAgents()
	tabs := epicTabs(e, epicTab)
	if len(tabs) != 1 || !strings.Contains(tabs[0], "--env TD_TASK=td-e") {
		t.Fatalf("tabs = %v", tabs)
	}
	if _, err := os.Stat(filepath.Join(e.WS("b-validate-epic"), "b1.txt")); err != nil {
		t.Fatalf("not on the top of the stack: %v", err)
	}
	if !slices.Contains(labels(e, "td-e"), ws.Validating) {
		t.Fatalf("labels = %v", labels(e, "td-e"))
	}
	p := epicPrompts(e)
	if len(p) != 1 || !strings.Contains(p[0], "remit task verdict gap") || !strings.Contains(p[0], "depending on td-2") ||
		strings.Contains(p[0], "Gaps were found before") {
		t.Fatalf("prompts = %v", p)
	}
}

func TestEpicNotValidatedWithoutAcceptanceCriteria(t *testing.T) {
	t.Parallel()
	e, d := epicEnv(t)
	e.Tasks[0].Acceptance = ""
	setStatus(e, "td-2", "in_review")
	d.CheckAgents()
	if got := epicTabs(e, epicTab); len(got) != 0 {
		t.Fatalf("tabs = %v", got)
	}
}

func TestEpicOnSeparateBranchesIsToldOnce(t *testing.T) {
	t.Parallel()
	e, d := epicEnv(t)
	e.Workspace("c", "master", "c1.txt", "c\n")
	e.Tasks = append(e.Tasks, child("td-3", "in_review", "c"))
	setStatus(e, "td-2", "in_review")
	d.CheckAgents()
	d.CheckAgents()
	if got := e.Called("herdr", "--label ai · proj-"); len(got) != 0 {
		t.Fatalf("validated across branches: %v", got)
	}
	if got := e.Called("herdr", "epic td-e is not validated: its dependencies are on separate branches"); len(got) != 1 {
		t.Fatalf("told %d times: %v", len(got), got)
	}
}

func TestEpicPassClearsAndIsNotRevalidated(t *testing.T) {
	t.Parallel()
	e, d := epicEnv(t)
	setStatus(e, "td-2", "in_review")
	d.CheckAgents()
	if err := e.Repo().Verdict(tdIn(e), "td-e", false, "broken"); err == nil {
		t.Fatal("an epic failed validation")
	}
	if err := e.Repo().Verdict(tdIn(e), "td-e", true, "all outcomes met"); err != nil {
		t.Fatal(err)
	}
	if c := e.Comments["td-e"]; len(c) != 1 || c[0].Text != "Validated: all outcomes met" || slices.Contains(labels(e, "td-e"), ws.Validating) {
		t.Fatalf("comments %v, labels %v", c, labels(e, "td-e"))
	}
	d.CheckAgents()
	if _, err := os.Stat(e.WS("b-validate-epic")); err == nil {
		t.Fatal("validate workspace kept")
	}
	d.CheckAgents()
	if got := epicTabs(e, epicTab); len(got) != 1 {
		t.Fatalf("validated twice: %v", got)
	}
}

func TestEpicGapBlocksAndWaitsForSteering(t *testing.T) {
	t.Parallel()
	e, d := gapped(t)
	if taskStatus(e, "td-e") != "blocked" {
		t.Fatalf("epic = %s", taskStatus(e, "td-e"))
	}
	if c := e.Comments["td-e"]; len(c) != 1 || !strings.HasPrefix(c[0].Text, watchd.GapReport+"no docs") {
		t.Fatalf("comments = %v", c)
	}
	if n := watchd.Running(e.Tasks); n != 0 {
		t.Fatalf("a gap waiting on the user takes a slot: Running = %d", n)
	}
	d.CheckAgents()
	if _, err := os.Stat(e.WS("b-validate-epic")); err != nil {
		t.Fatal("session waiting on the user was removed")
	}
	if got := epicTabs(e, epicTab); len(got) != 1 {
		t.Fatalf("tabs = %v", got)
	}
}

func TestEpicSteeredNeedsSpecifiedFixTasks(t *testing.T) {
	t.Parallel()
	e, _ := gapped(t)
	if err := e.Repo().Steered(tdIn(e), nil, "td-e"); err == nil || !strings.Contains(err.Error(), "no open fix tasks") {
		t.Fatalf("steered without fixes: %v", err)
	}
	fix := child("td-3", "open", "")
	fix.Labels, fix.Acceptance = nil, ""
	e.Tasks = append(e.Tasks, fix)
	if err := e.Repo().Steered(tdIn(e), nil, "td-e"); err == nil || !strings.Contains(err.Error(), "td-3 (missing acceptance criteria)") {
		t.Fatalf("steered with an unspecified fix: %v", err)
	}
	if taskStatus(e, "td-e") != "blocked" {
		t.Fatalf("epic = %s", taskStatus(e, "td-e"))
	}
}

func TestEpicRevalidatesOnceFixTasksAreInReview(t *testing.T) {
	t.Parallel()
	e, d := gapped(t)
	fix := child("td-3", "open", "")
	fix.Labels = nil
	e.Tasks = append(e.Tasks, fix)
	if err := e.Repo().Steered(tdIn(e), nil, "td-e"); err != nil {
		t.Fatal(err)
	}
	if taskStatus(e, "td-e") != "open" || slices.Contains(labels(e, "td-e"), ws.Validating) {
		t.Fatalf("epic = %s %v", taskStatus(e, "td-e"), labels(e, "td-e"))
	}
	d.CheckAgents()
	if _, err := os.Stat(e.WS("b-validate-epic")); err == nil {
		t.Fatal("steered session's workspace kept")
	}
	e.Workspace("c", "b", "c1.txt", "c\n")
	for i := range e.Tasks {
		if e.Tasks[i].ID == "td-3" {
			e.Tasks[i].Status, e.Tasks[i].Labels = "in_review", []string{"bookmark:c"}
		}
	}
	d.CheckAgents()
	if got := epicTabs(e, "ai · proj-c-validate-epic"); len(got) != 1 {
		t.Fatalf("not revalidated on the fix: %v", got)
	}
	p := epicPrompts(e)
	if len(p) != 2 || !strings.Contains(p[1], "Gaps were found before") || !strings.Contains(p[1], "td comments td-e") {
		t.Fatalf("prompts = %v", p)
	}
}

func TestEpicGapSessionGoneRevalidates(t *testing.T) {
	t.Parallel()
	e, d := gapped(t)
	delete(e.Agents, epicTab)
	d.CheckAgents()
	if taskStatus(e, "td-e") != "open" {
		t.Fatalf("epic = %s", taskStatus(e, "td-e"))
	}
	if got := epicTabs(e, epicTab); len(got) != 2 {
		t.Fatalf("tabs = %v", got)
	}
	if p := epicPrompts(e); len(p) != 2 || !strings.Contains(p[1], "Gaps were found before") {
		t.Fatalf("prompts = %v", p)
	}
}

func TestEpicValidationStopsWhenATaskLeavesReview(t *testing.T) {
	t.Parallel()
	e, d := epicEnv(t)
	setStatus(e, "td-2", "in_review")
	d.CheckAgents()
	setStatus(e, "td-2", "open")
	d.CheckAgents()
	if _, err := os.Stat(e.WS("b-validate-epic")); err == nil {
		t.Fatal("validate workspace kept")
	}
	if slices.Contains(labels(e, "td-e"), ws.Validating) {
		t.Fatalf("labels = %v", labels(e, "td-e"))
	}
}

func TestValidatingEpicTakesASlotUnlessBlocked(t *testing.T) {
	t.Parallel()
	epic := spec("td-e", "Epic", "open", "P2", ws.Validating)
	epic.Type = "epic"
	if n := watchd.Running([]td.Task{epic}); n != 1 {
		t.Fatalf("Running = %d", n)
	}
	epic.Status = "blocked"
	if n := watchd.Running([]td.Task{epic}); n != 0 {
		t.Fatalf("Running blocked = %d", n)
	}
}
