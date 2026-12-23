package watchd_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/land"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/watchd"
)

// opened lands w1 as a PR and returns the daemon following it.
func opened(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	repo := e.Repo()
	if err := (&land.Lander{Repo: repo, GH: gh.GH{R: e.Runner(), Dir: repo.Root}}).Land("w1"); err != nil {
		t.Fatal(err)
	}
	return e, &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
}

func poll(t *testing.T, e *testrepo.Env, d *watchd.Daemon) []string {
	t.Helper()
	before := len(e.Called("herdr", "agent prompt"))
	e.Tab("w1", "idle")
	rec, err := e.Store.LoadPR(e.Root, "w1")
	if err != nil || rec == nil {
		t.Fatalf("PR record: %v, %v", rec, err)
	}
	if err := d.PollPR(*rec); err != nil {
		t.Fatal(err)
	}
	return e.Called("herdr", "agent prompt")[before:]
}

func comment(who, at, body string) map[string]any {
	return map[string]any{"author": map[string]any{"login": who}, "createdAt": at, "body": body}
}

func TestRelaysReviewActivityOnce(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	pr := e.PRs[1]

	if got := poll(t, e, d); len(got) != 0 {
		t.Fatalf("quiet PR prompted: %v", got)
	}
	pr.Comments = append(pr.Comments,
		comment("me", "2026-12-04T10:00:00Z", "Please rename this."),
		comment("me", "2026-12-04T10:01:00Z", "Done, renamed. "+land.Marker))
	pr.Inline = append(pr.Inline, map[string]any{"user": map[string]any{"login": "alice"}, "created_at": "2026-12-04T10:02:00Z", "body": "nit"})
	got := poll(t, e, d)
	if len(got) != 1 || !strings.Contains(got[0], "2 new review comment(s) from alice, me") {
		t.Fatalf("prompts = %v, want one for the two reviewer comments", got)
	}
	if got := poll(t, e, d); len(got) != 0 {
		t.Fatalf("seen activity relayed again: %v", got)
	}
}

func TestRelaysFailingChecksOncePerHead(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	pr := e.PRs[1]
	pr.Checks = []map[string]any{{"name": "build", "conclusion": "FAILURE"}, {"name": "lint", "conclusion": "SUCCESS"}}

	if got := poll(t, e, d); len(got) != 1 || !strings.Contains(got[0], "failing on PR") || !strings.Contains(got[0], "build") {
		t.Fatalf("prompts = %v", got)
	}
	if got := poll(t, e, d); len(got) != 0 {
		t.Fatalf("same head reported twice: %v", got)
	}
	pr.Head = "new-head"
	if got := poll(t, e, d); len(got) != 1 {
		t.Fatalf("new failing head not reported: %v", got)
	}
}

func TestRelaysMergeConflictOncePerHead(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	pr := e.PRs[1]
	pr.Mergeable = "CONFLICTING"

	got := poll(t, e, d)
	if len(got) != 1 || !strings.Contains(got[0], "conflicts with trunk") || !strings.Contains(got[0], "jj rebase -b w1 -d 'trunk()'") || !strings.Contains(got[0], "jj git push -b w1") {
		t.Fatalf("first conflict: prompts = %v", got)
	}
	if got := poll(t, e, d); len(got) != 0 {
		t.Fatalf("same conflicting head reported twice: %v", got)
	}
	pr.Head = "new-head"
	if got := poll(t, e, d); len(got) != 1 {
		t.Fatalf("new conflicting head not reported: %v", got)
	}

	pr.Head = "third-head"
	pr.Mergeable = "UNKNOWN"
	if got := poll(t, e, d); len(got) != 0 {
		t.Fatalf("UNKNOWN prompted: %v", got)
	}
	if rec, _ := e.Store.LoadPR(e.Root, "w1"); rec.ConflictHead != "new-head" {
		t.Fatalf("UNKNOWN changed ConflictHead to %q", rec.ConflictHead)
	}

	pr.Head = "new-head"
	pr.Mergeable = "MERGEABLE"
	if got := poll(t, e, d); len(got) != 0 {
		t.Fatalf("MERGEABLE prompted: %v", got)
	}
	pr.Mergeable = "CONFLICTING"
	if got := poll(t, e, d); len(got) != 1 {
		t.Fatalf("conflict after MERGEABLE on the same head not reported: %v", got)
	}
}

func TestMergedRemovesWorkspace(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	e.PRs[1].State = "MERGED"
	poll(t, e, d)
	if _, err := os.Stat(e.WS("w1")); err == nil {
		t.Fatal("workspace kept after merge")
	}
	if rec, _ := e.Store.LoadPR(e.Root, "w1"); rec != nil {
		t.Fatal("merged PR still followed")
	}
	if len(e.Called("herdr", "tab close")) != 1 {
		t.Fatal("tab not closed after merge")
	}
}

func TestClosedKeepsWorkspace(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	e.PRs[1].State = "CLOSED"
	poll(t, e, d)
	if _, err := os.Stat(e.WS("w1")); err != nil {
		t.Fatal("workspace removed for an unmerged PR")
	}
	if rec, _ := e.Store.LoadPR(e.Root, "w1"); rec != nil {
		t.Fatal("closed PR still followed")
	}
}

func TestNothingDoneWhileConfigDoesNotParse(t *testing.T) {
	t.Parallel()
	e, d := pickupEnv(t)
	e.Tasks = []td.Task{spec("td-1", "Build it", "open", "P2")}
	e.ConfigTOML("land =\n")
	d.Tick = time.Millisecond
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := d.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if got := e.Called("herdr", "tab create"); len(got) != 0 {
		t.Fatalf("started a session under a config that doesn't parse: %v", got)
	}
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "doesn't parse") || !strings.Contains(n[0], "remit doctor") {
		t.Fatalf("notifications = %v, want one naming remit doctor", n)
	}
	e.ConfigTOML("")
	run()
	if got := e.Called("herdr", "tab create"); len(got) != 1 {
		t.Fatalf("tab create = %v, want pickup once the config parses", got)
	}
}

func TestSingleInstance(t *testing.T) {
	t.Parallel()
	e := testrepo.New(t)
	unlock, ok, err := e.Store.TryLock("watchd")
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	defer unlock()
	err = (&watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}).Run(context.Background())
	if !errors.Is(err, watchd.ErrRunning) {
		t.Fatalf("second daemon: %v, want ErrRunning", err)
	}
}

// versioned returns a daemon on a store at layout version v.
func versioned(t *testing.T, v int) *watchd.Daemon {
	t.Helper()
	e := testrepo.New(t)
	if err := os.MkdirAll(e.Store.Root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.Store.Root, "version"), []byte(strconv.Itoa(v)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
}

// Each case runs watchd once on its own store: a child forked by a parallel
// test can hold the watchd lock's descriptor until it execs, so a second Run
// right after the first may find the lock still held.
func TestRunsOnItsOwnStateVersion(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := versioned(t, state.Current()).Run(ctx); err != nil {
		t.Fatalf("same version: %v, want a clean stop", err)
	}
}

func TestStopsWhenStateVersionChanges(t *testing.T) {
	t.Parallel()
	err := versioned(t, state.Current()+1).Run(context.Background())
	var changed watchd.StateChangedError
	if !errors.As(err, &changed) || changed.From != state.Current() || changed.To != state.Current()+1 {
		t.Fatalf("changed version: %v, want StateChangedError", err)
	}
}

// pickupRepo registers a pickup repo with one in-progress task on bookmark w1.
func pickupRepo(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e := testrepo.New(t)
	e.Set("pickup", "true")
	if err := e.Store.SaveRepo(e.Repo().Root); err != nil {
		t.Fatal(err)
	}
	e.Tasks = []td.Task{{ID: "td-1", Status: "in_progress", Labels: []string{"bookmark:w1"}}}
	return e, &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
}

func blocks(e *testrepo.Env) []string { return e.Called("td", "block") }

func TestBlocksTaskWhoseTabIsGone(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	d.CheckAgents()
	got := blocks(e)
	if len(got) != 1 || !strings.Contains(got[0], "td-1") || !strings.Contains(got[0], "agent gone: tab ai · proj-w1 closed. run: remit run td-1") {
		t.Fatalf("blocks = %v", got)
	}
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "run: remit run td-1") {
		t.Fatalf("notifications = %v, want the restart command", n)
	}
	d.CheckAgents()
	if len(blocks(e)) != 1 {
		t.Fatalf("blocked again: %v", blocks(e))
	}
}

func TestBlocksTaskWhoseAgentIsGone(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	e.Tab("w1", "")
	d.CheckAgents()
	if got := blocks(e); len(got) != 1 || !strings.Contains(got[0], "agent gone: no agent in tab ai · proj-w1. run: remit run td-1") {
		t.Fatalf("blocks = %v", got)
	}
}

func TestLiveAgentNotBlocked(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	e.Tab("w1", "working")
	e.Tasks = append(e.Tasks,
		td.Task{ID: "td-2", Status: "in_progress"},
		td.Task{ID: "td-3", Status: "in_review", Labels: []string{"bookmark:w2"}})
	d.CheckAgents()
	if got := blocks(e); len(got) != 0 {
		t.Fatalf("blocks = %v", got)
	}
}

func TestRepoLabelNamesTheTab(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	e.Tasks[0].Labels = append(e.Tasks[0].Labels, "repo:other")
	e.Agents["ai · other-w1"] = "idle"
	d.CheckAgents()
	if got := blocks(e); len(got) != 0 {
		t.Fatalf("blocks = %v", got)
	}
}

func TestHerdrErrorBlocksNothing(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	e.Fail["tab list"] = true
	d.CheckAgents()
	if got := blocks(e); len(got) != 0 {
		t.Fatalf("blocks = %v", got)
	}
}

// stacked builds bookmark child on parent, both editing a.txt, with a live
// agent on child's in-progress task td-2.
func stacked(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
	t.Helper()
	e, d := pickupRepo(t)
	e.Workspace("parent", "master", "a.txt", "parent\n")
	e.Workspace("child", "parent", "a.txt", "child\n")
	e.Tab("child", "idle")
	e.Tasks = []td.Task{{ID: "td-2", Status: "in_progress", Labels: []string{"bookmark:child"}}}
	return e, d
}

// rewrite amends bookmark name's commit in its workspace, which makes jj
// rebase everything stacked on it.
func rewrite(e *testrepo.Env, name, file, content string) {
	e.Sh(e.WS(name), "jj", "edit", name)
	e.Write(name, file, content)
	e.Sh(e.WS(name), "jj", "util", "snapshot")
}

func TestBlocksDependentWhoseRebaseConflicts(t *testing.T) {
	t.Parallel()
	e, d := stacked(t)
	rewrite(e, "parent", "a.txt", "parent again\n")
	d.CheckAgents()
	got := blocks(e)
	if len(got) != 1 || !strings.Contains(got[0], "td-2") || !strings.Contains(got[0], "rebase conflict in ") || !strings.Contains(got[0], ": a.txt") {
		t.Fatalf("blocks = %v", got)
	}
	if told := e.Called("herdr", "agent prompt"); len(told) != 1 || !strings.Contains(told[0], "a.txt") || !strings.Contains(told[0], "td unblock td-2") {
		t.Fatalf("told = %v", told)
	}
	d.CheckAgents()
	if len(blocks(e)) != 1 {
		t.Fatalf("blocked again: %v", blocks(e))
	}
}

func TestCleanRebaseLeavesDependent(t *testing.T) {
	t.Parallel()
	e, d := stacked(t)
	rewrite(e, "parent", "p.txt", "more\n")
	d.CheckAgents()
	if got := blocks(e); len(got) != 0 {
		t.Fatalf("blocks = %v", got)
	}
}

func TestParentConflictNotBlamedOnDependent(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	e.Workspace("base", "master", "a.txt", "base\n")
	e.Workspace("parent", "base", "a.txt", "parent\n")
	e.Workspace("child", "parent", "c.txt", "child\n")
	e.Tab("child", "working")
	e.Tasks = []td.Task{{ID: "td-2", Status: "in_progress", Labels: []string{"bookmark:child"}}}
	rewrite(e, "base", "a.txt", "base again\n")
	if got := e.Log("conflicts() & child"); len(got) != 1 {
		t.Fatalf("child not conflicted by inheritance: %v", got)
	}
	d.CheckAgents()
	if got := blocks(e); len(got) != 0 {
		t.Fatalf("blocks = %v", got)
	}
}

func TestRepoWithoutPickupStillBlocksDeadAgents(t *testing.T) {
	t.Parallel()
	e, d := pickupRepo(t)
	e.Unset("pickup")
	d.CheckAgents()
	if got := blocks(e); len(got) != 1 {
		t.Fatalf("blocks = %v, want the task whose tab is gone blocked", got)
	}
	if got := e.Called("herdr", "tab create"); len(got) != 0 {
		t.Fatalf("started an agent without pickup: %v", got)
	}
}

func TestFollowsPRAfterWorkspaceGone(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	if err := e.Repo().Remove("w1"); err != nil {
		t.Fatal(err)
	}
	delete(e.Agents, "ai · proj-w1")
	rec, _ := e.Store.LoadPR(e.Root, "w1")
	if err := d.PollPR(*rec); err != nil {
		t.Fatal(err)
	}
	if rec, _ := e.Store.LoadPR(e.Root, "w1"); rec == nil {
		t.Fatal("stopped following the PR when its workspace went")
	}
	e.PRs[1].State = "MERGED"
	if err := d.PollPR(*rec); err != nil {
		t.Fatal(err)
	}
	if rec, _ := e.Store.LoadPR(e.Root, "w1"); rec != nil {
		t.Fatal("merge not handled")
	}
}

func TestLandsQueuedBookmarks(t *testing.T) {
	t.Parallel()
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	if err := e.Store.QueueLand(e.Root, "w1"); err != nil {
		t.Fatal(err)
	}
	d := &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
	d.LandQueued()
	if len(e.PRs) != 1 {
		t.Fatalf("PRs = %d, want the queued bookmark landed", len(e.PRs))
	}
	if reqs, _ := e.Store.QueuedLands(); len(reqs) != 0 {
		t.Fatalf("still queued: %+v", reqs)
	}
}

func TestPruneAllCleansUpMergedPR(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	if err := e.Store.SaveRepo(e.Root); err != nil {
		t.Fatal(err)
	}
	e.PRs[1].State = "MERGED"
	d.PruneAll()
	if _, err := os.Stat(e.WS("w1")); err == nil {
		t.Fatal("merged workspace kept")
	}
}

func TestPruneAllKeepsBookmarklessWorkspace(t *testing.T) {
	t.Parallel()
	e := testrepo.New(t)
	e.JJ("workspace", "add", "--name", "fresh", e.WS("fresh"))
	if err := e.Store.SaveRepo(e.Root); err != nil {
		t.Fatal(err)
	}
	(&watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}).PruneAll()
	if _, err := os.Stat(e.WS("fresh")); err != nil {
		t.Fatal("watchd pruned a workspace that has no bookmark yet")
	}
}

func TestMergeRemovesWorkspaceAtOnce(t *testing.T) {
	t.Parallel()
	e, d := opened(t)
	e.Tasks = []td.Task{{ID: "td-1", Status: "closed", Labels: []string{"bookmark:w1"}}}
	e.PRs[1].State = "MERGED"
	poll(t, e, d)
	if _, err := os.Stat(e.WS("w1")); err == nil {
		t.Fatal("workspace kept after the merge")
	}
}

func TestNotRunningNamesHowToStartWatchd(t *testing.T) {
	t.Parallel()
	store := state.Store{Root: t.TempDir()}
	if got := watchd.NotRunning(store); !strings.Contains(got, "run: "+watchd.Start) {
		t.Fatalf("NotRunning = %q, want how to start watchd", got)
	}
	unlock, ok, err := store.TryLock("watchd")
	if err != nil || !ok {
		t.Fatalf("TryLock: ok = %v, err = %v", ok, err)
	}
	defer unlock()
	if got := watchd.NotRunning(store); got != "" {
		t.Fatalf("NotRunning = %q while watchd runs", got)
	}
}
