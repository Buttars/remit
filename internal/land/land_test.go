package land_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/land"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
)

func lander(e *testrepo.Env) *land.Lander {
	repo := e.Repo()
	return &land.Lander{Repo: repo, GH: gh.GH{R: e.Runner(), Dir: repo.Root}}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestPRKeepsAgentAndIsIdempotent(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	l := lander(e)

	if err := l.Land("w1"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 1 {
		t.Fatalf("PRs = %d, want 1", len(e.PRs))
	}
	if !exists(e.WS("w1")) {
		t.Fatal("workspace removed while its PR is open")
	}
	if got := e.Called("herdr", "tab close"); len(got) != 0 {
		t.Fatalf("tab closed: %v", got)
	}
	prompts := e.Called("herdr", "agent prompt")
	if len(prompts) != 1 || !strings.Contains(prompts[0], "pull/1") {
		t.Fatalf("prompts = %v, want one with the PR link", prompts)
	}
	rec, err := e.Store.LoadPR(e.Root, "w1")
	if err != nil || rec == nil || rec.Number != 1 {
		t.Fatalf("PR record = %+v, %v", rec, err)
	}

	// Each closed task fires the hook; later ones must not repeat anything.
	e.Tab("w1", "idle")
	notifications := len(e.Called("herdr", "notification"))
	for range 2 {
		if err := l.Land("w1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.PRs) != 1 || len(e.Called("gh", "pr create")) != 1 {
		t.Fatal("repeated landing opened another PR")
	}
	if got := len(e.Called("herdr", "agent prompt")); got != 1 {
		t.Fatalf("prompts after repeats = %d, want 1", got)
	}
	if got := len(e.Called("herdr", "notification")); got != notifications {
		t.Fatalf("repeated landing notified again")
	}
}

func TestPRTitledWithOldestCommit(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Commit("w1", "more.txt", "two\n")
	e.Commit("w1", "last.txt", "three\n")
	e.Sh(e.WS("w1"), "jj", "bookmark", "set", "w1", "-r", "@-")
	e.Tab("w1", "idle")

	if err := lander(e).Land("w1"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 1 || e.PRs[1].Title != "w1 work" {
		t.Fatalf("PRs = %+v, want one titled %q", e.PRs, "w1 work")
	}
	if created := e.Called("gh", "pr create"); len(created) != 1 || !strings.Contains(created[0], "--fill") {
		t.Fatalf("pr create calls = %v, want one with --fill for the commit-list body", created)
	}
}

func TestPushRemovesWorkspaceOnce(t *testing.T) {
	e := testrepo.New(t)
	e.Set("land", "push")
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	l := lander(e)

	if err := l.Land("w1"); err != nil {
		t.Fatal(err)
	}
	if got := e.Log("master"); !slices.Equal(got, []string{"w1 work"}) {
		t.Fatalf("master = %v", got)
	}
	if e.RemoteHead("master") == "" || exists(e.WS("w1")) {
		t.Fatal("push did not reach the remote or the workspace was kept")
	}
	if got := e.Called("herdr", "tab close"); len(got) != 1 {
		t.Fatalf("tab closes = %v", got)
	}
	notifications := len(e.Called("herdr", "notification"))
	if err := l.Land("w1"); err != nil {
		t.Fatalf("second landing: %v", err)
	}
	if got := len(e.Called("herdr", "notification")); got != notifications {
		t.Fatal("second landing of a pushed bookmark notified")
	}
}

func TestPushFromInsideWorkspace(t *testing.T) {
	e := testrepo.New(t)
	e.Set("land", "push")
	e.Workspace("w1", "master", "w1.txt", "one\n")
	t.Chdir(e.WS("w1"))

	if err := lander(e).Land("w1"); err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	if cwd != e.Root || exists(e.WS("w1")) {
		t.Fatalf("cwd = %s, workspace exists = %v", cwd, exists(e.WS("w1")))
	}
}

func TestUncommittedChangesKeepWorkspace(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "working")
	// Written but never seen by jj: only a snapshot reveals it.
	e.Write("w1", "unsaved.txt", "draft\n")

	err := lander(e).Land("w1")
	if !errors.Is(err, land.ErrNotLanded) {
		t.Fatalf("err = %v, want ErrNotLanded", err)
	}
	if !exists(e.WS("w1") + "/unsaved.txt") {
		t.Fatal("unsaved file lost")
	}
	if len(e.PRs) != 0 {
		t.Fatal("PR opened despite uncommitted changes")
	}
	// The agent is busy, so the message waits in the queue.
	msgs, _ := e.Store.Pending()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "uncommitted") {
		t.Fatalf("queued = %+v", msgs)
	}
	sessionFixes(t, e, msgs[0].Text, "w1")
}

// sessionFixes checks a refusal the session must fix: the session is told to
// hand off rather than land, and the user is told the command that lands it.
func sessionFixes(t *testing.T, e *testrepo.Env, told, name string) {
	t.Helper()
	if !strings.Contains(told, "td handoff") || strings.Contains(told, "run `remit land") {
		t.Fatalf("session told %q, want it to hand off, not land", told)
	}
	asked := e.Called("herdr", "notification")
	if len(asked) == 0 || !strings.Contains(asked[len(asked)-1], "remit land "+name) {
		t.Fatalf("notifications = %v, want the last to name 'remit land %s'", asked, name)
	}
}

func TestUnapprovedTaskRefused(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	e.Tasks = []td.Task{
		{ID: "td-1", Status: "closed", Labels: []string{"bookmark:w1"}},
		{ID: "td-2", Status: "in_review", Labels: []string{"bookmark:w1"}},
		// Another repo's bookmark of the same name.
		{ID: "td-3", Status: "open", Labels: []string{"bookmark:w1", "repo:elsewhere"}},
	}
	l := lander(e)

	if err := l.Land("w1"); !errors.Is(err, land.ErrNotLanded) {
		t.Fatalf("err = %v, want ErrNotLanded", err)
	}
	if len(e.PRs) != 0 || len(e.Called("jj", "git push")) != 0 {
		t.Fatal("pushed or opened a PR for an unapproved bookmark")
	}
	asked := e.Called("herdr", "notification")
	if len(asked) != 1 || !strings.Contains(asked[0], "td-2") || strings.Contains(asked[0], "td-1") || strings.Contains(asked[0], "td-3") {
		t.Fatalf("notifications = %v, want one naming td-2 only", asked)
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 0 {
		t.Fatalf("session told %+v; an unapproved landing is the user's", msgs)
	}

	e.Tasks[1].Status = "closed"
	if err := l.Land("w1"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 1 {
		t.Fatalf("PRs = %d after approval, want 1", len(e.PRs))
	}
}

func TestConflictRevertsOnlyTheRebase(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("c1", "master", "a.txt", "mine\n")
	e.Workspace("other", "master", "o.txt", "o\n")
	e.Tab("c1", "working")
	e.JJ("new", "master", "-m", "trunk side")
	e.Write("", "a.txt", "theirs\n")
	e.JJ("bookmark", "set", "master", "-r", "@")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	before := e.JJ("log", "--no-graph", "--ignore-working-copy", "-r", `bookmarks(exact:"c1")`, "-T", "commit_id")

	// An agent commits in another workspace between the rebase and its undo.
	e.Hook = func(c run.Cmd) {
		if slices.Contains(c.Args, "rebase") {
			e.Hook = nil
			e.Sh(e.WS("other"), "jj", "describe", "-m", "concurrent work")
		}
	}
	err := lander(e).Land("c1")
	if !errors.Is(err, land.ErrNotLanded) {
		t.Fatalf("err = %v, want ErrNotLanded", err)
	}
	after := e.JJ("log", "--no-graph", "--ignore-working-copy", "-r", `bookmarks(exact:"c1")`, "-T", "commit_id")
	if after != before {
		t.Fatal("conflicting rebase not undone")
	}
	if got := e.Log(`"other"@`); !slices.Equal(got, []string{"concurrent work"}) {
		t.Fatalf("concurrent commit lost: %v", got)
	}
	if len(e.PRs) != 0 {
		t.Fatal("PR opened for a conflicting bookmark")
	}
	msgs, _ := e.Store.Pending()
	if len(msgs) != 1 {
		t.Fatalf("queued = %+v", msgs)
	}
	sessionFixes(t, e, msgs[0].Text, "c1")
}

func TestStackedLandsAfterSquashedParent(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("s1", "master", "s1a.txt", "a\n")
	e.Commit("s1", "s1b.txt", "b\n")
	e.JJ("bookmark", "set", "s1", "-r", `"s1"@-`)
	e.Workspace("s2", "s1", "s2.txt", "two\n")
	e.Tab("s1", "idle")
	e.Tab("s2", "idle")
	l := lander(e)

	if err := l.Land("s2"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 0 {
		t.Fatal("stacked bookmark opened a PR before its parent landed")
	}
	if err := l.Land("s1"); err != nil {
		t.Fatal(err)
	}

	// GitHub squash-merges s1: one new trunk commit with s1's changes.
	e.JJ("new", "master", "-m", "s1 squashed")
	e.Write("", "s1a.txt", "a\n")
	e.Write("", "s1b.txt", "b\n")
	e.JJ("bookmark", "set", "master", "-r", "@")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.JJ("new")
	e.PRs[1].State = "MERGED"

	if err := l.Merged("s1"); err != nil {
		t.Fatal(err)
	}
	if exists(e.WS("s1")) {
		t.Fatal("merged parent's workspace kept")
	}
	if got := e.Log(`::bookmarks(exact:"s2") ~ ::master`); !slices.Equal(got, []string{"s2 work"}) {
		t.Fatalf("s2 lands with %v, want only its own commit", got)
	}
	if len(e.PRs) != 2 {
		t.Fatalf("PRs = %d, want s2's opened after the merge", len(e.PRs))
	}
}

// staleStack stacks s2 on s1, puts s1 up for review, then has s1's agent
// amend s1 from its own workspace, which leaves s2's working copy stale, and
// squash-merges s1. before runs ahead of the amend.
func staleStack(t *testing.T, s2Status string, before func(e *testrepo.Env)) (*testrepo.Env, *land.Lander) {
	t.Helper()
	e := testrepo.New(t)
	e.Workspace("s1", "master", "s1.txt", "a\n")
	e.Workspace("s2", "s1", "s2.txt", "two\n")
	e.Tab("s1", "idle")
	e.Tab("s2", "idle")
	l := lander(e)
	if err := l.Land("s2"); err != nil {
		t.Fatal(err)
	}
	if err := l.Land("s1"); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(e)
	}
	e.Write("s1", "s1.txt", "a, reviewed\n")
	e.Sh(e.WS("s1"), "jj", "squash")
	if _, err := (run.Exec{}).Run(run.Cmd{Dir: e.WS("s2"), Name: "jj", Args: []string{"st"}}); err == nil {
		t.Fatal("s2 is not stale; the test reproduces nothing")
	}

	e.JJ("new", "master", "-m", "s1 squashed")
	e.Write("", "s1.txt", "a, reviewed\n")
	e.JJ("bookmark", "set", "master", "-r", "@")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.JJ("new")
	e.PRs[1].State = "MERGED"
	e.Tab("s2", s2Status)
	if err := l.Merged("s1"); err != nil {
		t.Fatal(err)
	}
	return e, l
}

func TestStaleStackedLandsWhenAgentIdle(t *testing.T) {
	e, _ := staleStack(t, "idle", nil)
	if len(e.PRs) != 2 {
		t.Fatalf("PRs = %d, want s2's opened after the merge", len(e.PRs))
	}
	if got := e.Log(`::bookmarks(exact:"s2") ~ ::master`); !slices.Equal(got, []string{"s2 work"}) {
		t.Fatalf("s2 lands with %v, want only its own commit", got)
	}
}

func TestStaleStackedWaitsForWorkingAgent(t *testing.T) {
	e, _ := staleStack(t, "working", nil)
	if len(e.PRs) != 1 {
		t.Fatal("stale workspace landed while its agent was working")
	}
	if got := e.Called("jj", "update-stale"); len(got) != 0 {
		t.Fatalf("updated a working agent's workspace: %v", got)
	}
	if got := e.Called("herdr", "update-stale"); len(got) != 1 {
		t.Fatalf("notifications = %v, want one telling the user to run update-stale", got)
	}
}

func TestStaleStackedKeepsUnsnapshottedFiles(t *testing.T) {
	e, _ := staleStack(t, "idle", func(e *testrepo.Env) {
		// Written but never seen by jj before the workspace went stale.
		e.Write("s2", "draft.txt", "draft\n")
	})
	if data, err := os.ReadFile(e.WS("s2") + "/draft.txt"); err != nil || string(data) != "draft\n" {
		t.Fatalf("draft.txt = %q, %v; want it back on disk", data, err)
	}
	if got := e.Log("divergent()"); len(got) != 0 {
		t.Fatalf("divergent commits left: %v", got)
	}
	if len(e.PRs) != 1 {
		t.Fatal("landed a workspace with uncommitted changes")
	}
	if got := e.Called("herdr", "uncommitted"); len(got) == 0 {
		t.Fatal("nobody told about the uncommitted changes")
	}
}

func TestCommitsPastTheBookmarkLandWithIt(t *testing.T) {
	e := testrepo.New(t)
	e.Set("land", "push")
	e.Workspace("w1", "master", "w1.txt", "one\n")
	// The agent's second commit: jj new without moving the bookmark.
	e.Commit("w1", "more.txt", "two\n")
	e.Tab("w1", "idle")

	if err := lander(e).Land("w1"); err != nil {
		t.Fatal(err)
	}
	if got := e.Log("master"); !slices.Equal(got, []string{"w1 more.txt"}) {
		t.Fatalf("master = %v, want the agent's last commit", got)
	}
}

func TestCommitsOffTheBookmarkRefused(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	// The agent starts over from trunk, leaving the bookmark behind.
	e.Sh(e.WS("w1"), "jj", "new", "master")
	e.Commit("w1", "other.txt", "x\n")
	e.Tab("w1", "working")

	if err := lander(e).Land("w1"); !errors.Is(err, land.ErrNotLanded) {
		t.Fatalf("err = %v, want ErrNotLanded", err)
	}
	if len(e.PRs) != 0 {
		t.Fatal("PR opened without the off-line commits")
	}
	msgs, _ := e.Store.Pending()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "don't descend from w1") {
		t.Fatalf("queued = %+v", msgs)
	}
	sessionFixes(t, e, msgs[0].Text, "w1")
}

func TestApprovingAfterTheMergeLandsNothing(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	l := lander(e)
	if err := l.Land("w1"); err != nil {
		t.Fatal(err)
	}
	e.PRs[1].State = "MERGED"
	if err := l.Merged("w1"); err != nil {
		t.Fatal(err)
	}
	e.JJ("bookmark", "delete", "w1") // gone, as GitHub's rebase merge leaves it
	asked := len(e.Called("herdr", "notification"))

	if err := l.Land("w1"); err != nil {
		t.Fatalf("landing a merged bookmark: %v", err)
	}
	if got := e.Called("herdr", "notification"); len(got) != asked {
		t.Fatalf("notified again: %v", got[asked:])
	}
}

// mergedParentStack stacks s2 on a1, opens a1's PR, then puts a1's head on
// master as a fast-forward merge does. a1@origin stays on trunk() beside
// master@origin and sorts first, as the parent did in the incident.
func mergedParentStack(t *testing.T) (*testrepo.Env, *land.Lander) {
	t.Helper()
	e := testrepo.New(t)
	e.Workspace("a1", "master", "a1.txt", "one\n")
	e.Workspace("s2", "a1", "s2.txt", "two\n")
	e.Tab("a1", "idle")
	e.Tab("s2", "idle")
	l := lander(e)
	if err := l.Land("s2"); err != nil {
		t.Fatal(err)
	}
	if err := l.Land("a1"); err != nil {
		t.Fatal(err)
	}
	e.JJ("bookmark", "set", "master", "-r", "a1")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.PRs[1].State = "MERGED"
	return e, l
}

func TestStackedOpensPRAgainstTrunkAfterParentMerged(t *testing.T) {
	e, l := mergedParentStack(t)
	if err := l.Merged("a1"); err != nil {
		t.Fatal(err)
	}
	created := e.Called("gh", "pr create")
	if len(created) != 2 || !strings.Contains(created[1], "--head s2 --base master") {
		t.Fatalf("pr create calls = %v, want s2's against master", created)
	}
}

func TestStackedPushesToTrunkAfterParentMerged(t *testing.T) {
	e, l := mergedParentStack(t)
	e.Set("land", "push")
	// As watchd's next poll opens the repo, with the setting read again.
	l.Repo = e.Repo()
	a1 := e.RemoteHead("a1")
	if err := l.Merged("a1"); err != nil {
		t.Fatal(err)
	}
	if got := e.Log("master"); !slices.Equal(got, []string{"s2 work"}) {
		t.Fatalf("master = %v, want s2's work", got)
	}
	if got := e.RemoteHead("a1"); got != a1 {
		t.Fatalf("a1 on the remote moved from %s to %s", a1, got)
	}
}

// pushedThenTrunkMoves has w1's branch on the remote, as an agent or an
// earlier PR leaves it, then moves trunk, so landing rewrites w1's commit.
func pushedThenTrunkMoves(t *testing.T) *testrepo.Env {
	t.Helper()
	e := testrepo.New(t)
	e.Set("land", "push")
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.JJ("bookmark", "track", "w1", "--remote", "origin")
	e.JJ("git", "push", "--remote", "origin", "-b", "w1")
	e.JJ("new", "master", "-m", "trunk moves")
	e.Write("", "t.txt", "t\n")
	e.JJ("bookmark", "set", "master", "-r", "@")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.JJ("new")
	return e
}

func TestPushDeletesTheLandedBranchFromTheRemote(t *testing.T) {
	e := pushedThenTrunkMoves(t)
	if err := lander(e).Land("w1"); err != nil {
		t.Fatal(err)
	}
	if got := e.RemoteHead("w1"); got != "" {
		t.Fatalf("w1 still on the remote at %s", got)
	}
	e.JJ("git", "fetch")
	if got := e.Log("divergent()"); len(got) != 0 {
		t.Fatalf("divergent after fetch: %v", got)
	}
}

func TestFailedRemoteDeleteIsReported(t *testing.T) {
	e := pushedThenTrunkMoves(t)
	e.Fail["git push --remote origin -b exact:w1"] = true
	if err := lander(e).Land("w1"); err != nil {
		t.Fatal(err)
	}
	if e.RemoteHead("master") == "" || e.RemoteHead("w1") == "" {
		t.Fatal("test setup: want master pushed and w1 left on the remote")
	}
	if got := e.Called("herdr", "deleting it from origin failed"); len(got) != 1 {
		t.Fatalf("notifications = %v, want one about the failed remote delete", e.Called("herdr", "notification"))
	}
}

func TestMergedDeletesTheBranchFromTheRemote(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	l := lander(e)
	if err := l.Land("w1"); err != nil {
		t.Fatal(err)
	}
	if e.RemoteHead("w1") == "" {
		t.Fatal("test setup: PR branch not pushed")
	}
	e.JJ("new", "master", "-m", "w1 squashed")
	e.Write("", "w1.txt", "one\n")
	e.JJ("bookmark", "set", "master", "-r", "@")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.JJ("new")
	e.PRs[1].State = "MERGED"

	if err := l.Merged("w1"); err != nil {
		t.Fatal(err)
	}
	if got := e.RemoteHead("w1"); got != "" {
		t.Fatalf("merged branch still on the remote at %s", got)
	}
}

// emptyWorkspace adds workspace name on parent whose bookmark holds only an
// empty, undescribed commit, as a task that changed only td leaves it.
func emptyWorkspace(e *testrepo.Env, name, parent string) {
	e.JJ("workspace", "add", "--name", name, "-r", parent, e.WS(name))
	e.Sh(e.WS(name), "jj", "bookmark", "create", name, "-r", "@")
	e.Sh(e.WS(name), "jj", "new")
}

func TestEmptyBookmarkLandsAsNoOp(t *testing.T) {
	e := testrepo.New(t)
	emptyWorkspace(e, "e1", "master")
	e.Tab("e1", "idle")
	l := lander(e)

	if err := l.Land("e1"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 0 || len(e.Called("jj", "git push")) != 0 {
		t.Fatal("pushed or opened a PR for a bookmark with nothing to land")
	}
	if got := e.Log(`bookmarks(exact:"e1")`); len(got) != 0 || exists(e.WS("e1")) {
		t.Fatalf("bookmark e1 = %v, workspace exists = %v; want both gone", got, exists(e.WS("e1")))
	}
	if got := e.Called("herdr", "tab close"); len(got) != 1 {
		t.Fatalf("tab closes = %v", got)
	}
	if got := e.Called("herdr", "nothing to land"); len(got) != 1 {
		t.Fatalf("notifications = %v, want one saying nothing to land", e.Called("herdr", "notification"))
	}
	if !e.Store.Landed(e.Root, "e1") {
		t.Fatal("e1 not marked landed")
	}
	if err := l.Land("e1"); err != nil {
		t.Fatalf("landing it again: %v", err)
	}
}

func TestStackedLandsAfterEmptyParent(t *testing.T) {
	e := testrepo.New(t)
	emptyWorkspace(e, "e1", "master")
	e.Workspace("s2", "e1", "s2.txt", "two\n")
	e.Tab("e1", "idle")
	e.Tab("s2", "idle")
	l := lander(e)

	if err := l.Land("s2"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 0 {
		t.Fatal("stacked bookmark opened a PR before its parent landed")
	}
	if err := l.Land("e1"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 1 {
		t.Fatalf("PRs = %d, want s2's", len(e.PRs))
	}
	if got := e.Log(`::bookmarks(exact:"s2") ~ ::master`); !slices.Equal(got, []string{"s2 work"}) {
		t.Fatalf("s2 lands with %v, want only its own commit", got)
	}
	if w, _ := e.Store.LoadWaiting(e.Root, "s2"); w != nil {
		t.Fatalf("s2 still waiting: %+v", w)
	}
}

func TestBookmarkWithOneChangeStillOpensPR(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Sh(e.WS("w1"), "jj", "describe", "-m", "w1 empty")
	e.Sh(e.WS("w1"), "jj", "new")
	l := lander(e)

	if err := l.Land("w1"); err != nil {
		t.Fatal(err)
	}
	if len(e.PRs) != 1 || e.RemoteHead("w1") == "" {
		t.Fatalf("PRs = %d, pushed = %v; want w1 pushed with a PR", len(e.PRs), e.RemoteHead("w1") != "")
	}
}
