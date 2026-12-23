package watchd_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/watchd"
	"github.com/Buttars/kybern/internal/ws"
)

// pickupEnv registers a pickup repo with no tasks.
func pickupEnv(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e := testrepo.New(t)
	e.JJ("config", "set", "--repo", "ai-ws.pickup", "true")
	if err := e.Store.SaveRepo(e.Repo().Root); err != nil {
		t.Fatal(err)
	}
	e.Deps = map[string][]string{}
	return e, &watchd.Daemon{R: e.Runner(), Store: e.Store}
}

func spec(id, title, status, priority string, labels ...string) td.Task {
	return td.Task{ID: id, Title: title, Status: status, Priority: priority, Labels: labels,
		Description: "do it", Acceptance: "done", CreatedAt: "2026-12-01T00:00:00Z"}
}

// launched lists the tasks watchd gave a bookmark, as "ID=bookmark".
func launched(e *testrepo.Env) []string {
	var out []string
	for _, c := range e.Called("td", "--add-label bookmark:") {
		f := strings.Fields(c)
		out = append(out, f[2]+"="+strings.TrimPrefix(f[len(f)-1], "bookmark:"))
	}
	return out
}

func TestPickupStartsUpToMaxAgentsByPriority(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Tasks = []td.Task{
		spec("td-3", "Low", "open", "P3"),
		spec("td-1", "High", "open", "P1"),
		spec("td-2", "Mid", "open", "P2"),
	}
	d.CheckAgents()
	if got := launched(e); !slices.Equal(got, []string{"td-1=high", "td-2=mid"}) {
		t.Fatalf("launched = %v", got)
	}
	if got := e.Called("herdr", "tab create"); len(got) != 2 || !strings.Contains(got[0], "--env TD_TASK=td-1") || !strings.Contains(got[0], "--no-focus") {
		t.Fatalf("tab create = %v", got)
	}
	// Launched agents count while their tasks are still open.
	d.CheckAgents()
	if got := launched(e); len(got) != 2 {
		t.Fatalf("launched past the limit: %v", got)
	}
}

func TestPickupOpensTabsInHerdrWorkspace(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.JJ("config", "set", "--repo", "ai-ws.herdr-workspace", "agents")
	e.HerdrWorkspaces = map[string]string{"agents": "w9"}
	e.Tasks = []td.Task{spec("td-1", "One", "open", "P2")}
	d.CheckAgents()
	if got := e.Called("herdr", "tab create"); len(got) != 1 || !strings.Contains(got[0], "--workspace w9 ") {
		t.Fatalf("tab create = %v", got)
	}
}

func TestPickupMaxAgentsConfig(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.JJ("config", "set", "--repo", "ai-ws.max-agents", "1")
	e.Tasks = []td.Task{spec("td-1", "One", "open", "P2"), spec("td-2", "Two", "open", "P2")}
	d.CheckAgents()
	if got := launched(e); len(got) != 1 {
		t.Fatalf("launched = %v", got)
	}
}

func TestPickupBlockedAndInReviewDontCount(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Tab("live", "working")
	e.Tasks = []td.Task{
		spec("td-1", "Live", "in_progress", "P2", "bookmark:live"),
		spec("td-2", "Stuck", "blocked", "P2", "bookmark:stuck"),
		spec("td-3", "Done", "in_review", "P2", "bookmark:done"),
		spec("td-4", "Next", "open", "P2"),
		spec("td-5", "After", "open", "P2"),
	}
	d.CheckAgents()
	if got := launched(e); !slices.Equal(got, []string{"td-4=next"}) {
		t.Fatalf("launched = %v", got)
	}
}

func TestPickupDependentStacksOnParentInReview(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Workspace("parent", "master", "p.txt", "p\n")
	e.Tab("parent", "working")
	e.Tasks = []td.Task{
		spec("td-1", "Parent", "in_progress", "P2", "bookmark:parent"),
		spec("td-2", "Child", "open", "P2"),
	}
	e.Deps["td-2"] = []string{"td-1"}
	d.CheckAgents()
	if got := launched(e); len(got) != 0 {
		t.Fatalf("launched before the parent is in review: %v", got)
	}
	e.Tasks[0].Status = "in_review"
	d.CheckAgents()
	if got := launched(e); !slices.Equal(got, []string{"td-2=child"}) {
		t.Fatalf("launched = %v", got)
	}
	if got := e.Log("child-"); len(got) != 1 || got[0] != "parent work" {
		t.Fatalf("child built on %v, want the parent's head", got)
	}
}

func TestPickupLandedParentStartsOnTrunk(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Tasks = []td.Task{
		spec("td-1", "Parent", "closed", "P2", "bookmark:landed"),
		spec("td-2", "Child", "open", "P2"),
	}
	e.Deps["td-2"] = []string{"td-1"}
	d.CheckAgents()
	if got := e.Log("child-"); len(got) != 1 || got[0] != "base" {
		t.Fatalf("child built on %v, want trunk", got)
	}
}

func TestPickupStacksOnTopmostParentInALine(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Workspace("a", "master", "a.txt", "a\n")
	e.Workspace("b", "a", "b.txt", "b\n")
	e.Tasks = []td.Task{
		spec("td-1", "A", "in_review", "P2", "bookmark:a"),
		spec("td-2", "B", "in_review", "P2", "bookmark:b"),
		spec("td-3", "Child", "open", "P2"),
	}
	e.Deps["td-3"] = []string{"td-2", "td-1"}
	d.CheckAgents()
	if got := e.Log("child-"); len(got) != 1 || got[0] != "b work" {
		t.Fatalf("child built on %v, want b's head", got)
	}
}

func TestPickupSkipsParentsOnSeparateBranches(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Workspace("a", "master", "a.txt", "a\n")
	e.Workspace("b", "master", "b.txt", "b\n")
	e.Tasks = []td.Task{
		spec("td-1", "A", "in_review", "P2", "bookmark:a"),
		spec("td-2", "B", "in_review", "P2", "bookmark:b"),
		spec("td-3", "Child", "open", "P1"),
		spec("td-4", "Other", "open", "P2"),
	}
	e.Deps["td-3"] = []string{"td-1", "td-2"}
	d.CheckAgents()
	if got := launched(e); !slices.Equal(got, []string{"td-4=other"}) {
		t.Fatalf("launched = %v", got)
	}
}

func TestPickupLabelsUnspecifiedTask(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	task := spec("td-1", "Vague", "open", "P2")
	task.Acceptance = ""
	e.Tasks = []td.Task{task}
	d.CheckAgents()
	if !slices.Contains(e.Tasks[0].Labels, "needs-info") || len(e.Called("td", "comment td-1")) != 1 {
		t.Fatalf("labels %v, comments %v", e.Tasks[0].Labels, e.Called("td", "comment"))
	}
	if got := launched(e); len(got) != 0 {
		t.Fatalf("launched = %v", got)
	}
	e.Tasks[0].Acceptance = "done"
	d.CheckAgents()
	if slices.Contains(e.Tasks[0].Labels, "needs-info") || len(launched(e)) != 1 {
		t.Fatalf("labels %v, launched %v", e.Tasks[0].Labels, launched(e))
	}
}

func TestPickupFailedLaunchNotRetried(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Fail["tab create"] = true
	e.Tasks = []td.Task{spec("td-1", "One", "open", "P2")}
	d.CheckAgents()
	d.CheckAgents()
	tabs := slices.DeleteFunc(e.Called("herdr", "tab create"), func(c string) bool {
		return !strings.HasPrefix(c, "herdr tab create")
	})
	if len(tabs) != 1 {
		t.Fatalf("tab create = %v", tabs)
	}
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "run: remit run td-1") {
		t.Fatalf("notifications = %v, want the restart command", n)
	}
}

func TestPickupNotRunWhenHerdrFails(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Fail["tab list"] = true
	e.Tasks = []td.Task{
		spec("td-1", "Live", "in_progress", "P2", "bookmark:live"),
		spec("td-2", "One", "open", "P2"),
	}
	d.CheckAgents()
	if got := launched(e); len(got) != 0 {
		t.Fatalf("launched = %v", got)
	}
}

func TestPickupOpenTaskWithoutAgentFreesSlotAfterGrace(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.JJ("config", "set", "--repo", "ai-ws.max-agents", "1")
	stranded := spec("td-1", "Stranded", "open", "P2", "bookmark:stranded")
	stranded.UpdatedAt = time.Now().Format(time.RFC3339Nano)
	e.Tasks = []td.Task{stranded, spec("td-2", "Next", "open", "P2")}
	d.CheckAgents()
	if len(blocks(e)) != 0 || len(launched(e)) != 0 {
		t.Fatalf("within the grace: blocks %v, launched %v", blocks(e), launched(e))
	}
	e.Tasks[0].UpdatedAt = time.Now().Add(-ws.AgentGrace - time.Minute).Format(time.RFC3339Nano)
	d.CheckAgents()
	if got := blocks(e); len(got) != 1 || !strings.Contains(got[0], "td-1") {
		t.Fatalf("blocks = %v", got)
	}
	if got := launched(e); !slices.Equal(got, []string{"td-2=next"}) {
		t.Fatalf("launched = %v", got)
	}
}

func TestPickupLateAgentGetsItsPrompt(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.LateAgents = true
	e.Tasks = []td.Task{spec("td-1", "One", "open", "P2")}
	d.CheckAgents()
	d.CheckAgents()
	if got := blocks(e); len(got) != 0 {
		t.Fatalf("blocks = %v", got)
	}
	e.Tab("one", "idle")
	if err := ws.Deliver(e.Store, e.Repo().Herdr); err != nil {
		t.Fatal(err)
	}
	if got := e.Called("herdr", "agent prompt"); len(got) != 1 || !strings.Contains(got[0], "Work td-1. Your bookmark is") {
		t.Fatalf("prompts = %v", got)
	}
}

func TestPickupLaunchFailureBeforeLabelSkipsToNext(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Fail["td show td-1"] = true
	e.Tasks = []td.Task{spec("td-1", "Broken", "open", "P1"), spec("td-2", "Fine", "open", "P2")}
	d.CheckAgents()
	if got := launched(e); !slices.Equal(got, []string{"td-2=fine"}) {
		t.Fatalf("launched = %v", got)
	}
}

func TestPickupSkipsDependentOfUnusableParentInReview(t *testing.T) {
	t.Parallel()
	for name, labels := range map[string][]string{
		"no bookmark":    nil,
		"other repo":     {"bookmark:p", "repo:other"},
		"missing branch": {"bookmark:gone"},
	} {
		t.Run(name, func(t *testing.T) {
			e, d := pickupEnv(t)
			e.Tasks = []td.Task{
				spec("td-1", "Parent", "in_review", "P2", labels...),
				spec("td-2", "Child", "open", "P2"),
			}
			e.Deps["td-2"] = []string{"td-1"}
			d.CheckAgents()
			if got := launched(e); len(got) != 0 {
				t.Fatalf("launched = %v", got)
			}
		})
	}
}

func TestPickupIgnoresParentBookmarkOnTrunk(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.JJ("bookmark", "create", "landed", "-r", "master")
	e.Tasks = []td.Task{
		spec("td-1", "Parent", "closed", "P2", "bookmark:landed"),
		spec("td-2", "Child", "open", "P2"),
	}
	e.Deps["td-2"] = []string{"td-1"}
	d.CheckAgents()
	if got := e.Called("td", "--add-label bookmark:child"); len(got) != 1 {
		t.Fatalf("child not launched: %v", launched(e))
	}
	if got := e.Called("herdr", "notification show remit: child --body started on td-2 --sound"); len(got) != 1 {
		t.Fatalf("notifications = %v, want child started without stacking", e.Called("herdr", "notification"))
	}
}
