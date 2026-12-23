package watchd_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/watchd"
	"github.com/Buttars/kybern/internal/ws"
)

// rejectedEnv has td-1 rejected on bookmark fix, with one comment from before
// its review and one from after.
func rejectedEnv(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e, d := pickupEnv(t)
	task := spec("td-1", "Fix", "open", "P2", "bookmark:fix")
	task.Logs = []td.Log{
		{Message: "Started work", Timestamp: "2026-12-05T09:00:00-07:00"},
		{Message: "Submitted for review", Timestamp: "2026-12-05T10:00:00-07:00"},
		{Message: "Rejected: tests fail", Timestamp: "2026-12-05T11:00:00-07:00"},
	}
	e.Tasks = []td.Task{task}
	e.Comments = map[string][]td.Comment{"td-1": {
		{Text: "old note", CreatedAt: "2026-12-05T09:30:00-07:00"},
		{Text: "cover the empty case", CreatedAt: "2026-12-05T10:30:00-07:00"},
	}}
	return e, d
}

// deliver runs the delivery pass of watchd's loop and returns every prompt
// sent so far.
func deliver(t *testing.T, e *testrepo.Env) []string {
	t.Helper()
	if err := ws.Deliver(e.Store, e.Repo().Herdr); err != nil {
		t.Fatal(err)
	}
	return e.Called("herdr", "agent prompt")
}

func assertNote(t *testing.T, prompt string) {
	t.Helper()
	if !strings.Contains(prompt, "tests fail") || !strings.Contains(prompt, "cover the empty case") || strings.Contains(prompt, "old note") {
		t.Fatalf("prompt = %q", prompt)
	}
}

func TestRejectedWithLiveTabIsToldOnce(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Workspace("fix", "master", "f.txt", "f\n")
	e.Tab("fix", "working")
	d.CheckAgents()
	d.CheckAgents()
	if msgs, _ := e.Store.Pending(); len(msgs) != 1 {
		t.Fatalf("queued = %v", msgs)
	}
	e.Tab("fix", "idle")
	prompts := deliver(t, e)
	if len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
	assertNote(t, prompts[0])
	if got := e.Called("herdr", "tab create"); len(got) != 0 {
		t.Fatalf("tab create = %v", got)
	}
	if got := e.Called("jj", "workspace add"); len(got) != 0 {
		t.Fatalf("workspace add = %v", got)
	}
	if got := launched(e); len(got) != 0 {
		t.Fatalf("launched = %v", got)
	}
}

func TestRejectedAgainIsToldAgain(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Workspace("fix", "master", "f.txt", "f\n")
	e.Tab("fix", "idle")
	d.CheckAgents()
	deliver(t, e)
	e.Tab("fix", "idle")
	// Resubmitted with a reason, which td logs in place of "Submitted for review".
	e.Tasks[0].Logs = append(e.Tasks[0].Logs,
		td.Log{Message: "Fixed the tests", Timestamp: "2026-12-05T12:00:00-07:00"},
		td.Log{Message: "Rejected: still failing", Timestamp: "2026-12-05T13:00:00-07:00"})
	e.Comments["td-1"] = append(e.Comments["td-1"], td.Comment{Text: "and the nil case", CreatedAt: "2026-12-05T12:30:00-07:00"})
	d.CheckAgents()
	prompts := deliver(t, e)
	if len(prompts) != 2 || !strings.Contains(prompts[1], "still failing") || !strings.Contains(prompts[1], "and the nil case") || strings.Contains(prompts[1], "cover the empty case") {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestRejectedWithClosedTabIsBlockedNotRelaunched(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Workspace("fix", "master", "f.txt", "f\n")
	d.CheckAgents()
	d.CheckAgents()
	if got := e.Called("herdr", "tab create"); len(got) != 0 {
		t.Fatalf("reopened a closed tab: %v", got)
	}
	if e.Tasks[0].Status != "blocked" {
		t.Fatalf("status = %s, want blocked", e.Tasks[0].Status)
	}
	if got := e.Called("td", "block"); len(got) != 1 || !strings.Contains(got[0], "tab ai · proj-fix closed. run: remit run td-1") {
		t.Fatalf("block = %v", got)
	}
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "run: remit run td-1") {
		t.Fatalf("notifications = %v, want the restart command once", n)
	}
	note, err := e.Store.ReturnNote(e.Root, "td-1")
	if err != nil {
		t.Fatal(err)
	}
	assertNote(t, note)
}

func TestRejectedWithEmptyTabIsBlocked(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Workspace("fix", "master", "f.txt", "f\n")
	e.Tab("fix", "")
	d.CheckAgents()
	if got := e.Called("td", "block"); len(got) != 1 || !strings.Contains(got[0], "no agent in tab ai · proj-fix") {
		t.Fatalf("block = %v", got)
	}
	if got := e.Called("herdr", "tab create"); len(got) != 0 {
		t.Fatalf("tab create = %v", got)
	}
}

func TestRestartedRejectedTaskResumesWithItsReviewNote(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Workspace("fix", "master", "f.txt", "f\n")
	if err := e.Store.SaveSession(e.Root, "td-1", state.Session{Harness: "claude", ID: "abc"}); err != nil {
		t.Fatal(err)
	}
	d.CheckAgents()
	if _, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1", Harness: "claude"}); err != nil {
		t.Fatal(err)
	}
	if runs := e.Called("herdr", "pane run"); len(runs) != 1 || !strings.HasSuffix(runs[0], " claude --resume abc") {
		t.Fatalf("pane run = %v", runs)
	}
	e.Tab("fix", "idle")
	prompts := deliver(t, e)
	if len(prompts) != 1 || !strings.Contains(prompts[0], ws.RestartPrompt("td-1", "fix")) {
		t.Fatalf("prompts = %v", prompts)
	}
	assertNote(t, prompts[0])
}

func TestRejectedInOtherRepoIsToldThere(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Sh(e.Base, "jj", "git", "init", "other")
	other := filepath.Join(e.Base, "other")
	if err := e.Store.SaveRepo(other); err != nil {
		t.Fatal(err)
	}
	e.Tasks[0].Labels = append(e.Tasks[0].Labels, "repo:other")
	e.Agents["ai · other-fix"] = "working"
	d.CheckAgents()
	msgs, _ := e.Store.Pending()
	if len(msgs) != 1 || msgs[0].Repo != other || msgs[0].Name != "fix" {
		t.Fatalf("queued = %v", msgs)
	}
}

func TestRejectedInUnregisteredRepoNamesHowToRegisterIt(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Tasks[0].Labels = append(e.Tasks[0].Labels, "repo:nope")
	d.CheckAgents()
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "run: remit pickup on, in repo nope") {
		t.Fatalf("notifications = %v, want how to register the repo", n)
	}
}

func TestRejectedInOtherRepoWithAgentGoneNamesTheDecision(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.Sh(e.Base, "jj", "git", "init", "other")
	if err := e.Store.SaveRepo(filepath.Join(e.Base, "other")); err != nil {
		t.Fatal(err)
	}
	e.Tasks[0].Labels = append(e.Tasks[0].Labels, "repo:other")
	d.CheckAgents()
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "decide: return the review to it by hand") {
		t.Fatalf("notifications = %v, want the decision named", n)
	}
}

func TestLaunchedTaskNotYetStartedIsLeftAlone(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Workspace("fix", "master", "f.txt", "f\n")
	e.Tab("fix", "idle")
	e.Tasks = []td.Task{spec("td-1", "Fix", "open", "P2", "bookmark:fix")}
	d.CheckAgents()
	if msgs, _ := e.Store.Pending(); len(msgs) != 0 {
		t.Fatalf("queued = %v", msgs)
	}
	if got := e.Called("td", "comments"); len(got) != 0 {
		t.Fatalf("comments = %v", got)
	}
}

func TestRejectionNeedsTdsRejectLog(t *testing.T) {
	t.Parallel()
	task := spec("td-1", "Fix", "open", "P2", "bookmark:fix")
	for msg, want := range map[string]bool{
		"Rejected":                true,
		"Rejected: tests fail":    true,
		"Rejected approach X":     false,
		"Submitted for review":    false,
		"rejected: lowercase too": false,
	} {
		task.Logs = []td.Log{{Message: msg, Timestamp: "2026-12-05T11:00:00-07:00"}}
		if _, got := watchd.Rejection(task); got != want {
			t.Errorf("Rejection(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestRejectedWithoutPickupIsToldButNotRelaunched(t *testing.T) {
	t.Parallel()
	e, d := rejectedEnv(t)
	e.JJ("config", "unset", "--repo", "ai-ws.pickup")
	e.Workspace("fix", "master", "f.txt", "f\n")
	e.Tab("fix", "idle")
	d.CheckAgents()
	if prompts := deliver(t, e); len(prompts) != 1 {
		t.Fatalf("prompts = %v, want the rejection relayed to the live agent", prompts)
	}

	e2, d2 := rejectedEnv(t)
	e2.JJ("config", "unset", "--repo", "ai-ws.pickup")
	d2.CheckAgents()
	if got := e2.Called("herdr", "tab create"); len(got) != 0 {
		t.Fatalf("relaunched without pickup: %v", got)
	}
	if n := e2.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "remit run td-1") {
		t.Fatalf("notifications = %v, want the restart command", n)
	}
}
