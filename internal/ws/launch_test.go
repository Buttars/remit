package ws_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/ws"
)

func TestSlug(t *testing.T) {
	for title, want := range map[string]string{
		"ai-ws: launch an agent for a task":        "ai-ws-launch-an-agent-for-a",
		"  Fix   the BUG!! ":                       "fix-the-bug",
		"Ünïcode → arrows":                         "n-code-arrows",
		"watchd: block tasks whose agent died":     "watchd-block-tasks-whose-agent",
		"exactly-thirty-characters-long":           "exactly-thirty-characters-long",
		"exactly thirty characters long and more":  "exactly-thirty-characters-long",
		"supercalifragilisticexpialidocious-words": "supercalifragilisticexpialidoc",
		"!!!": "",
	} {
		got := ws.Slug(title)
		if got != want {
			t.Errorf("Slug(%q) = %q, want %q", title, got, want)
		}
		if len(got) > ws.MaxName {
			t.Errorf("Slug(%q) = %q, longer than %d", title, got, ws.MaxName)
		}
	}
}

func TestUniqueSuffixesWithinCap(t *testing.T) {
	base := "exactly-thirty-characters-long"
	taken := map[string]bool{base: true, "exactly-thirty-characters-2": true}
	got, err := ws.Unique(base, func(n string) (bool, error) { return taken[n], nil })
	if err != nil {
		t.Fatal(err)
	}
	if got != "exactly-thirty-characters-3" {
		t.Fatalf("Unique = %q", got)
	}
}

func TestNewNameAvoidsTakenNames(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("local", "master", "l.txt", "l\n")
	e.Sh(e.Remote, "git", "branch", "remote", "master")
	e.JJ("git", "fetch")
	if err := os.MkdirAll(e.WS("dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := e.Repo()
	for title, want := range map[string]string{
		"Local":  "local-2",
		"Remote": "remote-2",
		"Dir":    "dir-2",
		"Free":   "free",
		"?":      "td-1",
	} {
		got, err := repo.NewName("td-1", title)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("NewName(%q) = %q, want %q", title, got, want)
		}
	}
}

func launch(t *testing.T, e *testrepo.Env, l ws.Launch) string {
	t.Helper()
	name, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, l)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func TestLaunchLabelsBeforeAgentAndScopesTab(t *testing.T) {
	e := testrepo.New(t)
	e.Tasks = []td.Task{spec("td-1", "Add a thing")}

	name := launch(t, e, ws.Launch{Task: "td-1"})

	if name != "add-a-thing" || !slices.Contains(e.Tasks[0].Labels, "bookmark:add-a-thing") {
		t.Fatalf("name %q, labels %v", name, e.Tasks[0].Labels)
	}
	var order []string
	for _, c := range e.Calls {
		switch s := c.String(); {
		case strings.HasPrefix(s, "td update"):
			order = append(order, "label")
		case strings.HasPrefix(s, "herdr tab create"):
			order = append(order, "tab")
			if !strings.Contains(s, "--env TD_TASK=td-1") || !strings.Contains(s, "--no-focus") {
				t.Errorf("tab create = %q", s)
			}
		case strings.HasPrefix(s, "herdr agent prompt"):
			order = append(order, "prompt")
			if !strings.Contains(s, "Work td-1. Your bookmark is add-a-thing") {
				t.Errorf("prompt = %q", s)
			}
		}
	}
	if strings.Join(order, ",") != "label,tab,prompt" {
		t.Fatalf("order = %v", order)
	}
	if got := e.Log("add-a-thing-"); len(got) != 1 || got[0] != "base" {
		t.Fatalf("parent of new bookmark = %v, want trunk", got)
	}
	if roots, err := e.Store.Repos(); err != nil || len(roots) != 1 {
		t.Fatalf("Repos = %v, %v; want the repo registered for watchd", roots, err)
	}
}

func TestLaunchStacksOnParent(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("parent", "master", "p.txt", "p\n")
	e.Tasks = []td.Task{spec("td-2", "Child")}

	launch(t, e, ws.Launch{Task: "td-2", On: "parent"})

	if got := e.Log("child-"); len(got) != 1 || got[0] != "parent work" {
		t.Fatalf("parent of child = %v, want parent's head", got)
	}
}

func TestLaunchUndoesWorkspaceWhenLabelFails(t *testing.T) {
	e := testrepo.New(t)
	e.Tasks = []td.Task{spec("td-1", "Thing")}
	e.Fail["td update"] = true

	if _, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1"}); err == nil {
		t.Fatal("Launch succeeded although labelling failed")
	}
	if exists(e.WS("thing")) {
		t.Fatal("workspace kept")
	}
	if taken, _ := e.Repo().JJ.BookmarkTaken("thing"); taken {
		t.Fatal("bookmark kept")
	}
	if len(e.Called("herdr", "tab create")) != 0 {
		t.Fatal("agent started without a label")
	}
}

func TestLaunchNoWaitKeepsPromptForLateAgent(t *testing.T) {
	e := testrepo.New(t)
	e.LateAgents = true
	e.Tasks = []td.Task{spec("td-1", "Slow start")}

	name := launch(t, e, ws.Launch{Task: "td-1", NoWait: true})

	repo := e.Repo()
	if err := ws.Deliver(e.Store, repo.Herdr); err != nil {
		t.Fatal(err)
	}
	if got := e.Called("herdr", "notification"); len(got) != 0 {
		t.Fatalf("notifications = %v, want the prompt kept for the agent", got)
	}
	e.Tab(name, "idle")
	if err := ws.Deliver(e.Store, repo.Herdr); err != nil {
		t.Fatal(err)
	}
	if got := e.Called("herdr", "agent prompt"); len(got) != 1 || !strings.Contains(got[0], "Work td-1. Your bookmark is") {
		t.Fatalf("prompts = %v", got)
	}
}

func TestLaunchQueuesStalledOpeningPrompt(t *testing.T) {
	e := testrepo.New(t)
	e.Tasks = []td.Task{spec("td-1", "Stalls")}
	e.Fail["agent prompt"] = true

	launch(t, e, ws.Launch{Task: "td-1"})

	if msgs, _ := e.Store.Pending(); len(msgs) != 1 || !strings.Contains(msgs[0].Text, "Work td-1.") {
		t.Fatalf("queued = %v, want the opening prompt kept for watchd", msgs)
	}
}

func TestOpeningPromptNamesPlans(t *testing.T) {
	if got := ws.OpeningPrompt("td-1", "b", nil); strings.Contains(got, "plan") {
		t.Errorf("without plans = %q", got)
	}
	if got := ws.OpeningPrompt("td-1", "b", []string{"td-p"}); !strings.HasSuffix(got, " Its plan is the Plan: comment on td-p (`td comments td-p`).") {
		t.Errorf("one plan = %q", got)
	}
	if got := ws.OpeningPrompt("td-1", "b", []string{"td-p", "td-q"}); !strings.Contains(got, "Plan: comments on td-p, td-q") {
		t.Errorf("two plans = %q", got)
	}
}

func TestLaunchPromptNamesPlanDependencies(t *testing.T) {
	e := testrepo.New(t)
	plan := spec("td-p", "Plan")
	plan.Status, plan.Labels = "closed", []string{"agent:plan"}
	build := spec("td-b", "Build")
	build.Status = "closed"
	e.Tasks = []td.Task{spec("td-1", "Thing"), plan, build}
	e.Deps = map[string][]string{"td-1": {"td-b", "td-p"}}

	launch(t, e, ws.Launch{Task: "td-1"})

	got := e.Called("herdr", "agent prompt")
	if len(got) != 1 || !strings.Contains(got[0], "Plan: comment on td-p ") || strings.Contains(got[0], "td-b") {
		t.Fatalf("prompts = %v, want td-p named as the plan and td-b not", got)
	}
}

func spec(id, title string) td.Task {
	return td.Task{ID: id, Title: title, Status: "open", Description: "goal", Acceptance: "- done"}
}

func TestLaunchRefusesTasksNotReadyToStart(t *testing.T) {
	withAgent := spec("td-1", "Thing")
	withAgent.Labels = []string{"bookmark:other"}
	inReview := spec("td-1", "Thing")
	inReview.Status = "in_review"
	blocked := spec("td-1", "Thing")
	blocked.Status = "blocked"
	closed := spec("td-1", "Thing")
	closed.Status = "closed"
	noAcceptance := spec("td-1", "Thing")
	noAcceptance.Acceptance = " "
	for name, c := range map[string]struct {
		task td.Task
		want string
	}{
		"has an agent":       {withAgent, "already has agent other"},
		"in review":          {inReview, "td-1 is in review; to redo it in a workspace, reject it (td reject td-1)"},
		"unmanaged, blocked": {blocked, "td-1 is blocked outside remit; answer it and unblock it (td unblock td-1)"},
		"closed":             {closed, "td-1 is closed; only open tasks, or ones in progress outside remit"},
		"not specified":      {noAcceptance, "missing its acceptance criteria"},
	} {
		t.Run(name, func(t *testing.T) {
			e := testrepo.New(t)
			e.Tasks = []td.Task{c.task}
			e.Tab("other", "working")
			labels := slices.Clone(c.task.Labels)

			_, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to mention %q", err, c.want)
			}
			if exists(e.WS("thing")) || len(e.Called("td", "update")) != 0 || len(e.Called("herdr", "tab create")) != 0 {
				t.Fatal("refused launch left a workspace, label or tab behind")
			}
			if !slices.Equal(e.Tasks[0].Labels, labels) {
				t.Fatalf("labels changed to %v", e.Tasks[0].Labels)
			}
		})
	}
}

func unmanaged(id, title string) td.Task {
	t := spec(id, title)
	t.Status, t.ImplementerSession = "in_progress", "ses_old"
	return t
}

func TestLaunchAdoptsUnmanagedTask(t *testing.T) {
	e := testrepo.New(t)
	e.Tasks = []td.Task{unmanaged("td-1", "Thing")}

	name := launch(t, e, ws.Launch{Task: "td-1"})

	if name != "thing" || !slices.Contains(e.Tasks[0].Labels, "bookmark:thing") || e.Tasks[0].Status != "open" {
		t.Fatalf("name %q, task %+v; want it labelled and unstarted for its new session", name, e.Tasks[0])
	}
	if c := e.Comments["td-1"]; len(c) != 1 || !strings.Contains(c[0].Text, "Adopted by remit into workspace thing") ||
		!strings.Contains(c[0].Text, "under session ses_old") {
		t.Fatalf("comments = %v", c)
	}
	var order []string
	for _, c := range e.Calls {
		switch s := c.String(); {
		case strings.HasPrefix(s, "td update"):
			order = append(order, "label")
		case strings.HasPrefix(s, "td unstart"):
			order = append(order, "unstart")
		case strings.HasPrefix(s, "herdr tab create"):
			order = append(order, "tab")
		}
	}
	if strings.Join(order, ",") != "label,unstart,tab" {
		t.Fatalf("order = %v; the label must keep pickup off the task before it is unstarted", order)
	}
}

func TestLaunchRefusesUnmanagedTaskWithUncommittedWork(t *testing.T) {
	e := testrepo.New(t)
	e.Tasks = []td.Task{unmanaged("td-1", "Thing")}
	e.Write("", "draft.txt", "half done\n")

	_, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1"})
	if err == nil || !strings.Contains(err.Error(), "has uncommitted changes that may be its work") ||
		!strings.Contains(err.Error(), "remit run td-1") {
		t.Fatalf("err = %v", err)
	}
	if exists(e.WS("thing")) || len(e.Called("td", "update")) != 0 || len(e.Called("td", "unstart")) != 0 || e.Tasks[0].Status != "in_progress" {
		t.Fatal("refused adoption changed the task or left a workspace")
	}
}

func TestResumedAdoptionLeavesTheNewSessionsStart(t *testing.T) {
	e := testrepo.New(t)
	task := unmanaged("td-1", "Thing")
	task.ImplementerSession = "ses_new"
	e.Tasks = []td.Task{task}
	repo := e.Repo()
	if err := repo.Store.SaveLaunch(state.Launch{Repo: repo.Root, Task: "td-1", Name: "thing", Base: "trunk()",
		Agent: "claude", Adopt: true, AdoptFrom: "ses_old"}); err != nil {
		t.Fatal(err)
	}

	launch(t, e, ws.Launch{Task: "td-1"})

	if len(e.Called("td", "unstart")) != 0 || e.Tasks[0].Status != "in_progress" {
		t.Fatal("resumed launch unstarted the task its new session had started")
	}
}

func TestLaunchRefusesTasksThatCannotProgress(t *testing.T) {
	held := spec("td-1", "Thing")
	held.Labels = []string{"hold"}
	deferred := spec("td-1", "Thing")
	deferred.DeferUntil = "2999-01-01"
	epic := spec("td-1", "Thing")
	epic.Type = "epic"
	child := func(id, status string, labels ...string) td.Task {
		c := spec(id, "Child "+id)
		c.ParentID, c.Status, c.Labels = "td-1", status, labels
		return c
	}
	for name, c := range map[string]struct {
		tasks []td.Task
		deps  map[string][]string
		want  []string
	}{
		"on hold":  {[]td.Task{held}, nil, []string{"td-1 can't start: on hold", "--force"}},
		"deferred": {[]td.Task{deferred}, nil, []string{"deferred until 2999-01-01"}},
		"unresolved deps": {
			[]td.Task{spec("td-1", "Thing"), child("td-2", "in_progress"), child("td-3", "closed")},
			map[string][]string{"td-1": {"td-2", "td-3", "td-9"}},
			[]string{"depends on td-2 (in_progress), td-9 (missing)"},
		},
		"epic with blocked children": {
			[]td.Task{
				epic,
				child("td-2", "blocked", "bookmark:b"),
				child("td-3", "open", "hold"),
				child("td-4", "open"),
				child("td-5", "closed"),
			},
			map[string][]string{"td-4": {"td-3"}},
			[]string{
				"none of epic td-1's open children can start",
				"\n  td-2: blocked; has agent b",
				"\n  td-3: on hold",
				"\n  td-4: depends on td-3 (open)",
			},
		},
		"epic without open children": {
			[]td.Task{epic, child("td-2", "closed")}, nil,
			[]string{"epic td-1 has no open children"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := testrepo.New(t)
			e.Tasks, e.Deps = c.tasks, c.deps

			_, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1"})
			for _, w := range c.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Fatalf("err = %v, want it to mention %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "td-5") {
				t.Fatalf("err = %v, lists a closed child", err)
			}
			if exists(e.WS("thing")) || len(e.Called("td", "update")) != 0 || len(e.Called("herdr", "tab create")) != 0 {
				t.Fatal("refused launch left a workspace, label or tab behind")
			}

			if name, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1", Force: true}); err != nil || name != "thing" {
				t.Fatalf("forced launch = %q, %v", name, err)
			}
		})
	}
}

func TestLaunchStartsEpicWithAStartableChild(t *testing.T) {
	e := testrepo.New(t)
	epic := spec("td-1", "Epic")
	epic.Type = "epic"
	ready, held := spec("td-2", "Ready"), spec("td-3", "Held")
	ready.ParentID, held.ParentID = "td-1", "td-1"
	held.Labels = []string{"hold"}
	e.Tasks = []td.Task{epic, held, ready}
	e.Deps = map[string][]string{"td-2": {"td-4"}}
	e.Tasks = append(e.Tasks, td.Task{ID: "td-4", Status: "in_review"})

	if name := launch(t, e, ws.Launch{Task: "td-1"}); name != "epic" {
		t.Fatalf("name = %q", name)
	}
}

func TestLaunchFocus(t *testing.T) {
	for _, focus := range []bool{true, false} {
		e := testrepo.New(t)
		e.Tasks = []td.Task{spec("td-1", "Thing")}
		launch(t, e, ws.Launch{Task: "td-1", Focus: focus})
		tabs := e.Called("herdr", "tab create")
		if len(tabs) != 1 || strings.Contains(tabs[0], "--no-focus") == focus {
			t.Fatalf("focus %v: tab create = %v", focus, tabs)
		}
	}
}

func TestLaunchHerdrWorkspace(t *testing.T) {
	t.Run("unset uses the caller's workspace", func(t *testing.T) {
		e := testrepo.New(t)
		e.HerdrWorkspaces = map[string]string{"agents": "w9"}
		e.Tasks = []td.Task{spec("td-1", "Thing")}
		launch(t, e, ws.Launch{Task: "td-1", HerdrWorkspace: "w1"})
		if tabs := e.Called("herdr", "tab create"); len(tabs) != 1 || !strings.Contains(tabs[0], "--workspace w1 ") {
			t.Fatalf("tab create = %v", tabs)
		}
	})
	t.Run("set overrides the caller's workspace", func(t *testing.T) {
		e := testrepo.New(t)
		e.Set("adapter.herdr.workspace", "agents")
		e.HerdrWorkspaces = map[string]string{"agents": "w9", "other": "w1"}
		e.Tasks = []td.Task{spec("td-1", "Thing")}
		launch(t, e, ws.Launch{Task: "td-1", HerdrWorkspace: "w1"})
		if tabs := e.Called("herdr", "tab create"); len(tabs) != 1 || !strings.Contains(tabs[0], "--workspace w9 ") {
			t.Fatalf("tab create = %v", tabs)
		}
		if got := e.Called("herdr", "workspace create"); len(got) != 0 {
			t.Fatalf("workspace create = %v", got)
		}
	})
	t.Run("missing workspace is created and its tab used", func(t *testing.T) {
		e := testrepo.New(t)
		e.Set("adapter.herdr.workspace", "agents")
		e.Tasks = []td.Task{spec("td-1", "Thing")}
		name := launch(t, e, ws.Launch{Task: "td-1"})
		created := e.Called("herdr", "workspace create")
		if len(created) != 1 || !strings.Contains(created[0], "--label agents") || !strings.Contains(created[0], "--env TD_TASK=td-1") || !strings.Contains(created[0], "--no-focus") {
			t.Fatalf("workspace create = %v", created)
		}
		if tabs := e.Called("herdr", "tab create"); len(tabs) != 0 {
			t.Fatalf("tab create = %v, want the workspace's own tab", tabs)
		}
		label := e.Repo().TabLabel(name)
		if got := e.Called("herdr", "tab rename"); len(got) != 1 || !strings.HasSuffix(got[0], label) {
			t.Fatalf("tab rename = %v", got)
		}
		if got := e.Called("herdr", "pane run p:w:agents:root claude"); len(got) != 1 {
			t.Fatalf("pane run = %v", e.Called("herdr", "pane run"))
		}
		if got := e.Called("herdr", "agent prompt p:"+label); len(got) != 1 {
			t.Fatalf("agent prompt = %v", e.Called("herdr", "agent prompt"))
		}
	})
	t.Run("relaunch uses it too", func(t *testing.T) {
		e := testrepo.New(t)
		e.Set("adapter.herdr.workspace", "agents")
		e.HerdrWorkspaces = map[string]string{"agents": "w9"}
		e.Workspace("thing", "master", "t.txt", "t\n")
		if err := e.Repo().Relaunch("td-1", "thing", "claude", "go", state.Session{}); err != nil {
			t.Fatal(err)
		}
		if tabs := e.Called("herdr", "tab create"); len(tabs) != 1 || !strings.Contains(tabs[0], "--workspace w9 ") {
			t.Fatalf("tab create = %v", tabs)
		}
	})
}

func TestLaunchRestartsTaskWhoseAgentIsGone(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("thing", "master", "t.txt", "t\n")
	task := spec("td-1", "Thing")
	task.Status = "blocked"
	task.Labels = []string{"bookmark:thing"}
	e.Tasks = []td.Task{task}
	e.Tab("thing", "") // watchd blocked it: the tab is open, its agent gone

	name := launch(t, e, ws.Launch{Task: "td-1"})
	if name != "thing" {
		t.Fatalf("name = %q, want the existing bookmark", name)
	}
	if e.Tasks[0].Status != "open" {
		t.Fatalf("status = %s, want unblocked", e.Tasks[0].Status)
	}
	if len(e.Called("herdr", "tab close")) != 1 || len(e.Called("herdr", "tab create")) != 1 {
		t.Fatal("old tab not replaced by a new agent tab")
	}
	if got := e.Called("jj", "workspace add"); len(got) != 0 {
		t.Fatalf("workspace re-added: %v", got)
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 1 || msgs[0].Name != "thing" {
		t.Fatalf("queued = %+v, want the opening prompt", msgs)
	}
}

func TestLaunchRecordsTheNewSession(t *testing.T) {
	defer stubSessionID("sid")()
	e := testrepo.New(t)
	e.Tasks = []td.Task{spec("td-1", "Thing")}
	launch(t, e, ws.Launch{Task: "td-1"})
	if s, err := e.Store.LoadSession(e.Root, "td-1"); err != nil || s == nil || s.Harness != "claude" || s.ID != "sid" {
		t.Fatalf("session = %+v, %v", s, err)
	}
	if !before(e, "herdr tab create", "herdr pane run") {
		t.Fatal("no agent started")
	}
}

// goneAgent is a blocked task whose agent watchd found gone.
func goneAgent(t *testing.T) *testrepo.Env {
	e := testrepo.New(t)
	e.Workspace("thing", "master", "t.txt", "t\n")
	task := spec("td-1", "Thing")
	task.Status = "blocked"
	task.Labels = []string{"bookmark:thing"}
	e.Tasks = []td.Task{task}
	return e
}

func TestRestartResumesTheRecordedSession(t *testing.T) {
	e := goneAgent(t)
	if err := e.Store.SaveSession(e.Root, "td-1", state.Session{Harness: "claude", ID: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.SaveReturnNote(e.Root, "td-1", "td-1 was rejected: fix it."); err != nil {
		t.Fatal(err)
	}
	e.ConfigTOML(testrepo.Agents)
	launch(t, e, ws.Launch{Task: "td-1"})
	if runs := e.Called("herdr", "pane run"); len(runs) != 1 || !strings.HasSuffix(runs[0], " claude --permission-mode default --resume abc") {
		t.Fatalf("pane run = %v", runs)
	}
	msgs, _ := e.Store.Pending()
	if len(msgs) != 1 || msgs[0].Text != ws.RestartPrompt("td-1", "thing")+" td-1 was rejected: fix it." {
		t.Fatalf("queued = %+v, want the restart prompt and the review note", msgs)
	}
	if note, _ := e.Store.ReturnNote(e.Root, "td-1"); note != "" {
		t.Fatalf("review note kept after delivery: %q", note)
	}
}

func TestRestartWithoutASessionStartsAfresh(t *testing.T) {
	defer stubSessionID("new")()
	e := goneAgent(t)
	// Recorded under another harness, so this one can't resume it.
	if err := e.Store.SaveSession(e.Root, "td-1", state.Session{Harness: "opencode", ID: "ses_x"}); err != nil {
		t.Fatal(err)
	}
	launch(t, e, ws.Launch{Task: "td-1"})
	if runs := e.Called("herdr", "pane run"); len(runs) != 1 || !strings.HasSuffix(runs[0], " claude --session-id new") {
		t.Fatalf("pane run = %v", runs)
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 1 || !strings.HasPrefix(msgs[0].Text, "Work td-1.") {
		t.Fatalf("queued = %+v, want the opening prompt", msgs)
	}
	if s, _ := e.Store.LoadSession(e.Root, "td-1"); s == nil || s.Harness != "claude" || s.ID != "new" {
		t.Fatalf("session = %+v, want the new one recorded", s)
	}
}

// onTrunk pushes a master commit holding files, so new workspaces check them out.
func onTrunk(e *testrepo.Env, files ...string) {
	for _, f := range files {
		e.Write("", f, "x\n")
	}
	e.JJ("describe", "-m", "env")
	e.JJ("bookmark", "set", "master", "-r", "@")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.JJ("new", "master")
}

// before reports whether a call starting with first precedes one starting
// with second.
func before(e *testrepo.Env, first, second string) bool {
	seen := false
	for _, c := range e.Calls {
		s := c.String()
		if strings.HasPrefix(s, first) {
			seen = true
		}
		if strings.HasPrefix(s, second) {
			return seen
		}
	}
	return false
}

func TestLaunchAllowsEnvBeforeAgent(t *testing.T) {
	for name, c := range map[string]struct {
		files          []string
		direnv, devenv int
	}{
		"no env files": {nil, 0, 0},
		".envrc":       {[]string{".envrc"}, 1, 0},
		"devenv":       {[]string{".envrc", "devenv.nix"}, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := testrepo.New(t)
			if c.files != nil {
				onTrunk(e, c.files...)
			}
			e.Tasks = []td.Task{spec("td-1", "Thing")}

			launch(t, e, ws.Launch{Task: "td-1"})

			direnv, devenv := e.Called("direnv", "allow"), e.Called("devenv", "allow")
			if len(direnv) != c.direnv || len(devenv) != c.devenv {
				t.Fatalf("direnv %v, devenv %v", direnv, devenv)
			}
			if c.direnv > 0 && (direnv[0] != "direnv allow "+e.WS("thing") || !before(e, "direnv allow", "herdr tab create")) {
				t.Fatalf("direnv %v not run on the workspace before the agent", direnv)
			}
			for _, call := range e.Calls {
				if call.Name == "devenv" && (call.Dir != e.WS("thing") || !before(e, "devenv allow", "herdr tab create")) {
					t.Fatalf("devenv ran in %q or after the agent", call.Dir)
				}
			}
		})
	}
}

func TestLaunchHoldsDevShellThatDiffersFromTrunk(t *testing.T) {
	for _, file := range []string{".envrc", "devenv.nix", "devenv.yaml", "devenv.lock"} {
		t.Run(file, func(t *testing.T) {
			e := testrepo.New(t)
			onTrunk(e, ".envrc", "devenv.nix")
			e.Workspace("base", "master", file, "changed\n")
			e.Tasks = []td.Task{spec("td-1", "Thing")}

			launch(t, e, ws.Launch{Task: "td-1", On: "base", NoWait: true})

			if got := append(e.Called("direnv", "allow"), e.Called("devenv", "allow")...); len(got) != 0 {
				t.Fatalf("allowed %v", got)
			}
			msgs, _ := e.Store.Pending()
			if len(msgs) != 1 || !strings.HasSuffix(msgs[0].Text, " "+ws.EnvNote([]string{file})) {
				t.Fatalf("opening prompt = %+v", msgs)
			}
		})
	}
}

func TestLaunchAllowsDevShellMatchingTrunk(t *testing.T) {
	e := testrepo.New(t)
	onTrunk(e, ".envrc", "devenv.nix")
	e.Workspace("base", "master", "other.txt", "x\n")
	e.Tasks = []td.Task{spec("td-1", "Thing")}

	launch(t, e, ws.Launch{Task: "td-1", On: "base", NoWait: true})

	if len(e.Called("direnv", "allow")) != 1 || len(e.Called("devenv", "allow")) != 1 {
		t.Fatalf("direnv %v, devenv %v", e.Called("direnv", "allow"), e.Called("devenv", "allow"))
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 1 || strings.Contains(msgs[0].Text, "dev shell") {
		t.Fatalf("opening prompt = %+v", msgs)
	}
}

func TestLaunchAllowsOnlyTheSelectedEnvironment(t *testing.T) {
	e := testrepo.New(t)
	onTrunk(e, ".envrc", "devenv.nix")
	e.Set("adapters.environment", "devenv")
	e.Tasks = []td.Task{spec("td-1", "Thing")}

	launch(t, e, ws.Launch{Task: "td-1"})

	if len(e.Called("direnv", "allow")) != 0 || len(e.Called("devenv", "allow")) != 1 {
		t.Fatalf("direnv %v, devenv %v; want devenv only", e.Called("direnv", "allow"), e.Called("devenv", "allow"))
	}
}

func TestLaunchSkipsMissingEnvTools(t *testing.T) {
	e := testrepo.New(t)
	onTrunk(e, ".envrc", "devenv.nix")
	e.Missing["direnv"] = true
	e.Missing["devenv"] = true
	e.Tasks = []td.Task{spec("td-1", "Thing")}

	launch(t, e, ws.Launch{Task: "td-1"})

	if len(e.Called("herdr", "tab create")) != 1 {
		t.Fatal("agent not started")
	}
}

func TestLaunchToleratesDevenvAllowFailingUnderDirenv(t *testing.T) {
	for name, c := range map[string]struct {
		files   []string
		started bool
	}{
		"with .envrc": {[]string{".envrc", "devenv.nix"}, true},
		"devenv only": {[]string{"devenv.nix"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := testrepo.New(t)
			onTrunk(e, c.files...)
			e.Fail["devenv allow"] = true
			e.Tasks = []td.Task{spec("td-1", "Thing")}

			_, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-1"})

			if started := len(e.Called("herdr", "tab create")) == 1; started != c.started || (err == nil) != c.started {
				t.Fatalf("started %v, err %v", started, err)
			}
		})
	}
}

func TestLaunchStartsAgentInDevenvShell(t *testing.T) {
	for name, c := range map[string]struct {
		files   []string
		changed string
		missing bool
		wrapped bool
		guarded bool
	}{
		"devenv only":    {files: []string{"devenv.nix"}, wrapped: true, guarded: true},
		"with .envrc":    {files: []string{".envrc", "devenv.nix"}, guarded: true},
		"no env files":   {},
		"devenv held":    {files: []string{"devenv.nix"}, changed: "devenv.nix"},
		"devenv missing": {files: []string{"devenv.nix"}, missing: true},
		"only .envrc":    {files: []string{".envrc"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := testrepo.New(t)
			if c.files != nil {
				onTrunk(e, c.files...)
			}
			e.Missing["devenv"] = c.missing
			l := ws.Launch{Task: "td-1"}
			if c.changed != "" {
				e.Workspace("base", "master", c.changed, "changed\n")
				l.On, l.NoWait = "base", true
			}
			e.Tasks = []td.Task{spec("td-1", "Thing")}

			launch(t, e, l)

			runs, tabs := e.Called("herdr", "pane run"), e.Called("herdr", "tab create")
			if len(runs) != 1 || len(tabs) != 1 {
				t.Fatalf("pane run %v, tab create %v", runs, tabs)
			}
			guard := "--env _DEVENV_HOOK_ACTIVATED=" + e.WS("thing")
			if got := strings.Contains(runs[0], " devenv shell -- claude"); got != c.wrapped {
				t.Fatalf("pane run = %v", runs)
			}
			if got := strings.Contains(tabs[0], guard); got != c.guarded {
				t.Fatalf("tab create = %v", tabs)
			}
		})
	}
}

func TestCreateAllowsEnv(t *testing.T) {
	e := testrepo.New(t)
	onTrunk(e, ".envrc")

	if err := e.Repo().Create("thing", "", "claude"); err != nil {
		t.Fatal(err)
	}
	if got := e.Called("direnv", "allow"); len(got) != 1 || !before(e, "direnv allow", "herdr tab create") {
		t.Fatalf("direnv = %v", got)
	}
}

func TestLaunchStartsTheTasksAgent(t *testing.T) {
	defer stubSessionID("sid")()
	e := testrepo.New(t)
	planned := spec("td-1", "Planned")
	planned.Labels = []string{"agent:plan"}
	unknown := spec("td-2", "Unknown")
	unknown.Labels = []string{"agent:review"}
	e.Tasks = []td.Task{planned, unknown, spec("td-3", "Built")}
	e.ConfigTOML(testrepo.Agents)

	launch(t, e, ws.Launch{Task: "td-1"})
	launch(t, e, ws.Launch{Task: "td-3"})
	runs := e.Called("herdr", "pane run")
	if len(runs) != 2 || !strings.HasSuffix(runs[0], " claude --permission-mode plan --session-id sid") || !strings.HasSuffix(runs[1], " claude --permission-mode default --session-id sid") {
		t.Fatalf("pane run = %v", runs)
	}

	_, err := e.Repo().Launch(td.TD{R: e.Runner(), Dir: e.Root}, ws.Launch{Task: "td-2", Force: true})
	if err == nil || !strings.Contains(err.Error(), "agent:review") {
		t.Fatalf("Launch(unknown agent) err = %v", err)
	}
	if slices.ContainsFunc(e.Tasks[1].Labels, func(l string) bool { return strings.HasPrefix(l, "bookmark:") }) {
		t.Fatalf("refused task was labelled: %v", e.Tasks[1].Labels)
	}
}
