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

const validateTab = "ai · proj-fix-validate"

// validateEnv has td-1, labelled validate, in review on bookmark fix, whose
// build agent is idle in its tab. The repo has not opted into pickup:
// validation does not need it.
func validateEnv(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e := testrepo.New(t)
	if err := e.Store.SaveRepo(e.Repo().Root); err != nil {
		t.Fatal(err)
	}
	e.Workspace("fix", "master", "f.txt", "f\n")
	e.Tab("fix", "idle")
	task := spec("td-1", "Fix", "in_review", "P2", "bookmark:fix", ws.ValidateLabel)
	task.Logs = []td.Log{{Message: "Submitted for review", Timestamp: "2026-12-05T10:00:00-07:00"}}
	e.Tasks = []td.Task{task}
	return e, &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
}

func labels(e *testrepo.Env, id string) []string {
	for _, t := range e.Tasks {
		if t.ID == id {
			return t.Labels
		}
	}
	return nil
}

func taskStatus(e *testrepo.Env, id string) string {
	for _, t := range e.Tasks {
		if t.ID == id {
			return t.Status
		}
	}
	return ""
}

func validateTabs(e *testrepo.Env) []string {
	return e.Called("herdr", "--label "+validateTab)
}

func verdict(t *testing.T, e *testrepo.Env, pass bool, text string) {
	t.Helper()
	if err := e.Repo().Verdict(td.TD{R: e.Runner(), Dir: e.Root}, "td-1", pass, text); err != nil {
		t.Fatal(err)
	}
}

func TestValidateStartsOnceOnReview(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	// Work past the bookmark lands with it, so it is validated too.
	e.Commit("fix", "g.txt", "g\n")
	d.CheckAgents()
	d.CheckAgents()
	if !slices.Contains(labels(e, "td-1"), ws.Validating) || taskStatus(e, "td-1") != "in_review" {
		t.Fatalf("task = %s %v", taskStatus(e, "td-1"), labels(e, "td-1"))
	}
	tabs := validateTabs(e)
	if len(tabs) != 1 || !strings.Contains(tabs[0], "--env TD_TASK=td-1") {
		t.Fatalf("tabs = %v", tabs)
	}
	if _, err := os.Stat(filepath.Join(e.WS("fix-validate"), "g.txt")); err != nil {
		t.Fatalf("validate workspace lacks the build's last commit: %v", err)
	}
	msgs, _ := e.Store.Pending()
	if len(msgs) != 1 || msgs[0].Name != "fix-validate" || !strings.Contains(msgs[0].Text, "remit task verdict pass") {
		t.Fatalf("queued = %v", msgs)
	}
}

func TestValidateSkipsUnlabelledTasks(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	e.Tasks[0].Labels = []string{"bookmark:fix"}
	d.CheckAgents()
	if got := validateTabs(e); len(got) != 0 {
		t.Fatalf("tabs = %v", got)
	}
}

func TestValidatePassClearsMarkerAndWorkspace(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	d.CheckAgents()
	verdict(t, e, true, "all criteria met")
	if slices.Contains(labels(e, "td-1"), ws.Validating) || taskStatus(e, "td-1") != "in_review" {
		t.Fatalf("task = %s %v", taskStatus(e, "td-1"), labels(e, "td-1"))
	}
	if c := e.Comments["td-1"]; len(c) != 1 || c[0].Text != "Validated: all criteria met" {
		t.Fatalf("comments = %v", c)
	}
	// The session is still finishing its turn.
	e.Agents[validateTab] = "working"
	d.CheckAgents()
	if _, err := os.Stat(e.WS("fix-validate")); err != nil {
		t.Fatal("workspace removed under a working session")
	}
	e.Agents[validateTab] = "idle"
	d.CheckAgents()
	if _, err := os.Stat(e.WS("fix-validate")); err == nil {
		t.Fatal("validate workspace kept")
	}
	if _, ok := e.Agents[validateTab]; ok {
		t.Fatal("validate tab kept")
	}
	if got := e.Log("bookmarks(exact:\"fix-validate\")"); len(got) != 0 {
		t.Fatalf("validate bookmark kept: %v", got)
	}
	d.CheckAgents()
	if got := validateTabs(e); len(got) != 1 {
		t.Fatalf("validated twice: %v", got)
	}
}

func TestValidateFailReturnsToBuildAndRevalidates(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	d.CheckAgents()
	verdict(t, e, false, "empty input crashes")
	if taskStatus(e, "td-1") != "open" || slices.Contains(labels(e, "td-1"), ws.Validating) {
		t.Fatalf("task = %s %v", taskStatus(e, "td-1"), labels(e, "td-1"))
	}
	d.CheckAgents()
	if _, err := os.Stat(e.WS("fix-validate")); err == nil {
		t.Fatal("validate workspace kept")
	}
	var told bool
	msgs, _ := e.Store.Pending()
	for _, m := range msgs {
		told = told || m.Name == "fix" && strings.Contains(m.Text, "empty input crashes")
	}
	if !told {
		t.Fatalf("build session not told: %v", msgs)
	}
	e.Tasks[0].Status = "in_review"
	d.CheckAgents()
	if got := validateTabs(e); len(got) != 2 || !slices.Contains(labels(e, "td-1"), ws.Validating) {
		t.Fatalf("not validated again: tabs %v, labels %v", got, labels(e, "td-1"))
	}
}

func TestValidateReplacesGoneSession(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	d.CheckAgents()
	delete(e.Agents, validateTab)
	d.CheckAgents()
	if got := validateTabs(e); len(got) != 2 {
		t.Fatalf("tabs = %v", got)
	}
	if !slices.Contains(labels(e, "td-1"), ws.Validating) {
		t.Fatalf("labels = %v", labels(e, "td-1"))
	}
}

func TestValidateStopsWhenTaskLeavesReview(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	d.CheckAgents()
	e.Tasks[0].Status = "closed"
	d.CheckAgents()
	if _, err := os.Stat(e.WS("fix-validate")); err == nil {
		t.Fatal("validate workspace kept")
	}
	if slices.Contains(labels(e, "td-1"), ws.Validating) {
		t.Fatalf("labels = %v", labels(e, "td-1"))
	}
}

func TestValidateWaitsForASlot(t *testing.T) {
	t.Parallel()
	e, d := validateEnv(t)
	e.Set("max-sessions", "1")
	e.Tasks = append(e.Tasks, spec("td-2", "Other", "in_progress", "P2", "bookmark:other"))
	e.Tab("other", "working")
	d.CheckAgents()
	if got := validateTabs(e); len(got) != 0 {
		t.Fatalf("tabs = %v", got)
	}
}

func TestValidatingTakesASlot(t *testing.T) {
	t.Parallel()
	task := spec("td-1", "Fix", "in_review", "P2", "bookmark:fix", ws.ValidateLabel, ws.Validating)
	if n := watchd.Running([]td.Task{task}); n != 1 {
		t.Fatalf("Running = %d", n)
	}
}

func TestVerdictRefusedWithoutValidation(t *testing.T) {
	t.Parallel()
	e, _ := validateEnv(t)
	if err := e.Repo().Verdict(td.TD{R: e.Runner(), Dir: e.Root}, "td-1", true, "ok"); err == nil {
		t.Fatal("verdict accepted without a validation")
	}
	if len(e.Comments["td-1"]) != 0 {
		t.Fatalf("comments = %v", e.Comments["td-1"])
	}
}
