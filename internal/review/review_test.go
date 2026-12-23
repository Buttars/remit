package review

import (
	"io"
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

func TestTargetDir(t *testing.T) {
	projects := t.TempDir()
	if err := os.Mkdir(filepath.Join(projects, "brand"), 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		repo    string
		want    string
		wantErr bool
	}{
		{"", "/cwd", false},
		{"brand", filepath.Join(projects, "brand"), false},
		{"..", "", true},
		{"../etc", "", true},
		{"a/b", "", true},
		{"missing", "", true},
	}
	for _, tt := range tests {
		got, err := Target{Bookmark: "b", Repo: tt.repo}.Dir(projects, "/cwd")
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("repo:%q → %q, %v", tt.repo, got, err)
		}
	}
}

func TestNoBookmarkSaysWhyAndWhatToRun(t *testing.T) {
	for status, want := range map[string]string{
		"open":        "td-1 hasn't started, so it has no workspace; start it with remit run td-1",
		"in_progress": "td-1 is being worked outside remit, so it has no workspace or agent tab; remit run td-1 moves it into one",
		"blocked":     "td-1 is being worked outside remit",
		"in_review":   "td-1 was finished outside remit, so it has no bookmark to show",
		"closed":      "td-1 was finished outside remit",
	} {
		if err := noBookmark(td.Task{ID: "td-1", Status: status}); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", status, err, want)
		}
	}
}

func TestShowDiffEmptyBookmark(t *testing.T) {
	e := testrepo.New(t)
	e.JJ("new", "master")
	e.JJ("bookmark", "create", "empty", "-r", "@")
	bin := t.TempDir()
	marker := filepath.Join(bin, "ran")
	if err := os.WriteFile(filepath.Join(bin, "diffnav"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	rv := Reviewer{R: e.Runner(), Store: e.Store, TD: td.TD{R: e.Runner(), Dir: e.Root}}

	err := rv.ShowDiff(e.Root, Target{Bookmark: "empty"})
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("err = %v, want one naming the bookmark", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("diffnav started on an empty diff")
	}
}

func TestShowDiffNonEmptyBookmark(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	bin := t.TempDir()
	got := filepath.Join(bin, "stdin")
	if err := os.WriteFile(filepath.Join(bin, "diffnav"), []byte("#!/bin/sh\ncat > "+got+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	rv := Reviewer{R: e.Runner(), Store: e.Store, TD: td.TD{R: e.Runner(), Dir: e.Root}}

	if err := rv.ShowDiff(e.Root, Target{Bookmark: "w1"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(got)
	if err != nil || !strings.Contains(string(data), "w1.txt") {
		t.Fatalf("diffnav stdin = %q, %v; want the bookmark's diff", data, err)
	}
}

func TestClosedQueuesWhenLastTaskCloses(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	e.Tasks = []td.Task{
		{ID: "td-a", Status: "closed", Labels: []string{"bookmark:w1"}},
		{ID: "td-b", Status: "in_review", Labels: []string{"bookmark:w1"}},
		{ID: "td-c", Status: "in_review", Labels: []string{"bookmark:w1", "repo:elsewhere"}},
		{ID: "td-x", Status: "closed"},
	}
	rv := Reviewer{R: e.Runner(), Store: e.Store, Projects: t.TempDir(), TD: td.TD{R: e.Runner(), Dir: e.Root}}
	holdWatchd(t, e)

	for _, id := range []string{"td-x", "td-a"} {
		if _, err := rv.Closed(e.Root, id); err != nil {
			t.Fatal(err)
		}
	}
	if reqs, _ := e.Store.QueuedLands(); len(reqs) != 0 {
		t.Fatalf("queued %+v while td-b was still open", reqs)
	}
	// td-c belongs to the same bookmark name in another repo, so it does not count.
	e.Tasks[1].Status = "closed"
	stopped, err := rv.Closed(e.Root, "td-b")
	if err != nil || stopped {
		t.Fatalf("stopped = %v, err = %v; want it left to the running watchd", stopped, err)
	}
	if len(e.PRs) != 0 {
		t.Fatal("landed in the hook")
	}
	if reqs, _ := e.Store.QueuedLands(); len(reqs) != 1 || reqs[0].Name != "w1" {
		t.Fatalf("queued = %+v, want w1", reqs)
	}
}

func TestClosedWithoutWatchdQueuesAndSaysHowToStartIt(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tasks = []td.Task{{ID: "td-a", Status: "closed", Labels: []string{"bookmark:w1"}}}
	rv := Reviewer{R: e.Runner(), Store: e.Store, Projects: t.TempDir(), TD: td.TD{R: e.Runner(), Dir: e.Root}}

	var stopped bool
	stderr := captureStderr(t, func() {
		var err error
		if stopped, err = rv.Closed(e.Root, "td-a"); err != nil {
			t.Fatal(err)
		}
	})
	if !stopped {
		t.Fatal("stopped = false with watchd not running")
	}
	if len(e.PRs) != 0 {
		t.Fatal("landed in the hook without watchd")
	}
	if reqs, _ := e.Store.QueuedLands(); len(reqs) != 1 || reqs[0].Name != "w1" {
		t.Fatalf("queued = %+v, want w1 for watchd to land once it starts", reqs)
	}
	if !strings.Contains(stderr, "watchd is not running") || !strings.Contains(stderr, "run: "+watchd.Start) {
		t.Fatalf("stderr = %q, want it to say watchd is not running and how to start it", stderr)
	}
}

func holdWatchd(t *testing.T, e *testrepo.Env) {
	t.Helper()
	unlock, ok, err := e.Store.TryLock("watchd")
	if err != nil || !ok {
		t.Fatal("taking watchd's lock:", err)
	}
	t.Cleanup(unlock)
}

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	f()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// planWorkspace adds workspace name on master with bookmark name on its empty
// working copy, as remit run leaves it.
func planWorkspace(e *testrepo.Env, name string) {
	e.JJ("workspace", "add", "--name", name, "-r", "master", e.WS(name))
	e.Sh(e.WS(name), "jj", "bookmark", "create", name, "-r", "@")
}

func TestClosedDropsApprovedPlan(t *testing.T) {
	e := testrepo.New(t)
	planWorkspace(e, "p")
	e.Tab("p", "idle")
	e.Tasks = []td.Task{{ID: "td-p", Status: "closed", Labels: []string{"bookmark:p", "agent:plan"}}}
	rv := Reviewer{R: e.Runner(), Store: e.Store, Projects: t.TempDir(), TD: td.TD{R: e.Runner(), Dir: e.Root}}
	// Dropping needs no network, so it happens in the hook even with watchd up.
	unlock, ok, err := e.Store.TryLock("watchd")
	if err != nil || !ok {
		t.Fatal("taking watchd's lock:", err)
	}
	defer unlock()

	if _, err := rv.Closed(e.Root, "td-p"); err != nil {
		t.Fatal(err)
	}
	if taken, _ := e.Repo().JJ.BookmarkTaken("p"); taken {
		t.Fatal("bookmark kept")
	}
	if _, err := os.Stat(e.WS("p")); err == nil {
		t.Fatal("workspace kept")
	}
	if len(e.PRs) != 0 {
		t.Fatal("a plan was landed")
	}
	if reqs, _ := e.Store.QueuedLands(); len(reqs) != 0 {
		t.Fatalf("queued = %+v, want nothing for watchd", reqs)
	}
}

func TestClosedKeepsPlanWithCommits(t *testing.T) {
	e := testrepo.New(t)
	planWorkspace(e, "p")
	// Past the bookmark, where an agent's `jj describe; jj new` leaves them.
	e.Write("p", "stray.txt", "x\n")
	e.Sh(e.WS("p"), "jj", "describe", "-m", "stray")
	e.Sh(e.WS("p"), "jj", "new")
	e.Tasks = []td.Task{{ID: "td-p", Status: "closed", Labels: []string{"bookmark:p", "agent:plan"}}}
	rv := Reviewer{R: e.Runner(), Store: e.Store, Projects: t.TempDir(), TD: td.TD{R: e.Runner(), Dir: e.Root}}

	if _, err := rv.Closed(e.Root, "td-p"); err != nil {
		t.Fatal(err)
	}
	if taken, _ := e.Repo().JJ.BookmarkTaken("p"); !taken {
		t.Fatal("bookmark dropped with commits on it")
	}
	if _, err := os.Stat(e.WS("p")); err != nil {
		t.Fatal("workspace removed with commits in it")
	}
	if len(e.PRs) != 0 {
		t.Fatal("a plan was landed")
	}
	if got := e.Called("herdr", "notification"); len(got) != 1 || !strings.Contains(got[0], "1 commit(s)") {
		t.Fatalf("notifications = %v, want one asking about the commit", got)
	}
}

func TestApprovable(t *testing.T) {
	tasks := []td.Task{
		{ID: "td-a", Title: "A", Labels: []string{"bookmark:w1"}},
		{ID: "td-b", Title: "B", Labels: []string{"bookmark:w2"}},
		{ID: "td-c", Title: "C", Labels: []string{"bookmark:w1", "repo:other"}},
		{ID: "td-d", Title: "D"},
	}
	cases := []struct {
		target Target
		repo   string
		want   []string
	}{
		{Target{Bookmark: "w1"}, "proj", []string{"td-a"}},
		{Target{Bookmark: "w1"}, "other", []string{"td-a", "td-c"}},
		{Target{Bookmark: "w1", Repo: "other"}, "proj", []string{"td-c"}},
		{Target{Bookmark: "w3"}, "proj", nil},
	}
	for _, c := range cases {
		if got := approvable(tasks, c.target, c.repo); !slices.Equal(got, c.want) {
			t.Errorf("approvable(%+v) in %s = %q, want %q", c.target, c.repo, got, c.want)
		}
	}
}

func TestResolve(t *testing.T) {
	e := testrepo.New(t)
	e.Tasks = []td.Task{
		{ID: "td-1", Status: "in_review", Labels: []string{"bookmark:w1"}},
		{ID: "td-2", Status: "open"},
		{ID: "td-3", Status: "in_review", Labels: []string{"bookmark:far", "repo:other"}},
		{ID: "td-4", Status: "closed", Labels: []string{"bookmark:far", "repo:other"}},
		{ID: "td-5", Status: "closed", Labels: []string{"bookmark:split", "repo:other"}},
		{ID: "td-6", Status: "closed", Labels: []string{"bookmark:split"}},
	}
	rv := Reviewer{R: e.Runner(), Store: e.Store, TD: td.TD{R: e.Runner(), Dir: e.Root}}
	cases := []struct {
		work string
		want Target
		err  string
	}{
		{"td-1", Target{Bookmark: "w1"}, ""},
		{"w1", Target{Bookmark: "w1"}, ""},
		{"far", Target{Bookmark: "far", Repo: "other"}, ""},
		{"split", Target{Bookmark: "split"}, ""},
		{"unknown", Target{Bookmark: "unknown"}, ""},
		{"td-2", Target{}, "td-2 hasn't started"},
	}
	for _, c := range cases {
		got, err := rv.Resolve(c.work)
		if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.HasPrefix(err.Error(), c.err) {
			t.Errorf("Resolve(%s) = %+v, %v; want %+v, %q", c.work, got, err, c.want, c.err)
		}
	}
}

// fakeFZF puts an fzf on PATH that picks the input lines starting with each
// of picks, and records its arguments.
func fakeFZF(t *testing.T, picks ...string) (args string) {
	bin := t.TempDir()
	args = filepath.Join(bin, "args")
	script := "#!/bin/sh\necho \"$@\" > " + args + "\nin=$(cat)\n"
	for _, p := range picks {
		script += "printf '%s\\n' \"$in\" | grep '^" + p + "\t'\n"
	}
	if err := os.WriteFile(filepath.Join(bin, "fzf"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return args
}

func TestApprove(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tasks = []td.Task{
		{ID: "td-a", Status: "in_review", Labels: []string{"bookmark:w1"}},
		{ID: "td-b", Status: "in_review", Labels: []string{"bookmark:w1", ws.ValidateLabel, ws.Validating}},
		{ID: "td-c", Status: "in_review", Labels: []string{"bookmark:w2"}},
		{ID: "td-d", Status: "in_review", Labels: []string{"bookmark:w3"}},
		{ID: "td-e", Status: "open", Labels: []string{"bookmark:w3"}},
	}
	tasks := slices.Clone(e.Tasks)
	rv := Reviewer{R: e.Runner(), Store: e.Store, TD: td.TD{R: e.Runner(), Dir: e.Root}}
	approved := func() []string {
		calls := e.Called("td", "approve")
		e.Calls = nil
		return calls
	}
	cases := []struct {
		name    string
		cwd     string
		targets []Target
		all     bool
		message string
		picks   []string
		want    []string
		stderr  string
	}{
		{name: "in a workspace, its bookmark", cwd: e.WS("w1"), want: []string{"td approve td-a td-b"},
			stderr: "remit: warning: td-b is still validating; approving it anyway"},
		{name: "--all in a workspace is still its bookmark", cwd: e.WS("w1"), all: true, want: []string{"td approve td-a td-b"}},
		{name: "named bookmarks, with a reason", cwd: e.WS("w1"), targets: []Target{{Bookmark: "w2"}, {Bookmark: "w3"}},
			message: "looks right", want: []string{"td approve td-c td-d --reason looks right"}},
		{name: "outside a workspace, every bookmark", cwd: e.Root, all: true, want: []string{"td approve td-a td-b td-c td-d"}},
		{name: "outside a workspace, the picked ones", cwd: e.Root, picks: []string{"w2", "w3"}, want: []string{"td approve td-c td-d"}},
		{name: "outside a workspace, none picked", cwd: e.Root, picks: nil, want: nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.Tasks = slices.Clone(tasks)
			args := fakeFZF(t, c.picks...)
			var err error
			stderr := captureStderr(t, func() { err = rv.Approve(c.cwd, c.targets, c.all, c.message) })
			if err != nil {
				t.Fatal(err)
			}
			if got := approved(); !slices.Equal(got, c.want) {
				t.Fatalf("approved %q, want %q", got, c.want)
			}
			if !strings.Contains(stderr, c.stderr) {
				t.Fatalf("stderr %q, want %q", stderr, c.stderr)
			}
			_, err = os.Stat(args)
			if picked := err == nil; picked != (c.cwd == e.Root && !c.all) {
				t.Fatalf("fzf ran: %v", picked)
			}
		})
	}
	if err := rv.Approve(e.Root, []Target{{Bookmark: "w9"}}, false, ""); err == nil || !strings.Contains(err.Error(), "no in-review task has label bookmark:w9") {
		t.Fatalf("approving a bookmark with nothing in review: %v", err)
	}
	if got := approved(); got != nil {
		t.Fatalf("approved %q after a refusal", got)
	}
}

func TestValidatingWarnings(t *testing.T) {
	tasks := []td.Task{
		{ID: "td-1", Status: "in_review", Labels: []string{"bookmark:a", ws.ValidateLabel, ws.Validating}},
		{ID: "td-2", Status: "in_review", Labels: []string{"bookmark:a", ws.ValidateLabel}},
		{ID: "td-3", Status: "in_review", Labels: []string{"bookmark:b", ws.Validating}},
	}
	got := validatingWarnings(tasks, []string{"td-1", "td-2"})
	if len(got) != 1 || !strings.Contains(got[0], "td-1 is still validating") {
		t.Fatalf("warnings = %q", got)
	}
}
