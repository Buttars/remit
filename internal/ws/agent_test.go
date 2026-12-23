package ws_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

var agents = map[string]map[string]config.Agent{
	"claude": {
		"plan":  {Args: []string{"--permission-mode", "plan"}},
		"build": {Args: []string{"--permission-mode", "default"}},
		"odd":   {Args: []string{"--agent", "it's odd"}},
	},
	"opencode": {"plan": {Agent: "plan"}, "build": {Agent: "build"}},
}

func settings(harness string, bare bool) config.Settings {
	s := config.Settings{Harness: harness, Agents: agents[harness]}
	if bare {
		s.Agents = nil
	}
	return s
}

func TestSessionCommand(t *testing.T) {
	defer stubSessionID("sid")()
	task := func(typ string, labels ...string) td.Task {
		return td.Task{ID: "td-1", Type: typ, Labels: labels}
	}
	for _, c := range []struct {
		bare    bool
		harness string
		t       td.Task
		want    string
	}{
		{false, "claude", task("task"), "claude --permission-mode default --session-id sid"},
		{false, "claude", task("epic"), "claude --permission-mode plan --session-id sid"},
		{false, "claude", task("task", "agent:plan"), "claude --permission-mode plan --session-id sid"},
		{false, "opencode", task("epic"), "remit internal session-exec --record td-1 plan -- opencode"},
		{false, "opencode", task("task"), "remit internal session-exec --record td-1 build -- opencode"},
		{false, "claude", task("task", "agent:odd"), `claude --agent 'it'\''s odd' --session-id sid`},
		// Without settings for the default agent the harness starts as it is.
		{true, "claude", task("task"), "claude --session-id sid"},
		// opencode always goes through session-exec, which records the session.
		{true, "opencode", task("task"), "remit internal session-exec --record td-1 '' -- opencode"},
	} {
		got, sess, err := ws.SessionCommand(settings(c.harness, c.bare), c.t)
		if err != nil || got != c.want {
			t.Errorf("SessionCommand(%s, %s %v) = %q, %v; want %q", c.harness, c.t.Type, c.t.Labels, got, err, c.want)
		}
		wantSess := state.Session{}
		if c.harness == "claude" {
			wantSess = state.Session{Harness: "claude", ID: "sid"}
		}
		if sess != wantSess {
			t.Errorf("SessionCommand(%s, %v) session = %+v, want %+v", c.harness, c.t.Labels, sess, wantSess)
		}
	}
	for _, c := range []struct {
		harness string
		t       td.Task
		want    string
	}{
		{"claude", task("task", "agent:review"), "agent:review"},
		{"opencode", task("task", "agent:odd"), "agent:odd"},
		{"claude", task("task", "agent:plan", "agent:build"), "a single agent: label"},
	} {
		if _, _, err := ws.SessionCommand(settings(c.harness, false), c.t); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("SessionCommand(%s, %v) err = %v, want one naming %q", c.harness, c.t.Labels, err, c.want)
		}
	}
}

func TestNewOpencodeSession(t *testing.T) {
	var got run.Cmd
	r := run.Func(func(c run.Cmd) (string, error) {
		got = c
		return `{"data":{"id":"ses_abc","agent":"plan"}}`, nil
	})
	id, err := ws.NewOpencodeSession(r, "opencode", "plan", "/work/x")
	if err != nil || id != "ses_abc" {
		t.Fatalf("NewOpencodeSession = %q, %v", id, err)
	}
	want := []string{"api", "post", "/api/session", "-d", `{"agent":"plan","location":{"directory":"/work/x"}}`}
	if got.Name != "opencode" || got.Dir != "/work/x" || !slices.Equal(got.Args, want) {
		t.Fatalf("ran %+v", got)
	}
	r = run.Func(func(run.Cmd) (string, error) { return `{"error":"nope"}`, nil })
	if _, err := ws.NewOpencodeSession(r, "opencode", "plan", "/work/x"); err == nil {
		t.Fatal("reply without an ID accepted")
	}
}

func stubSessionID(id string) func() {
	old := ws.NewSessionID
	ws.NewSessionID = func() string { return id }
	return func() { ws.NewSessionID = old }
}

func TestResumeCommand(t *testing.T) {
	repo := &ws.Repo{Root: "/src/kybern", Store: state.Store{Root: t.TempDir()}}
	build := td.Task{ID: "td-1", Type: "task"}
	plan := td.Task{ID: "td-2", Type: "epic"}
	resume := func(harness string, task td.Task) string {
		t.Helper()
		repo.Settings = settings(harness, false)
		got, err := repo.ResumeCommand(task)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := resume("claude", build); got != "" {
		t.Errorf("resumed %q with no session recorded", got)
	}
	if err := repo.RecordSession("td-1", state.Session{Harness: "claude", ID: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Store.SaveSession(repo.Root, "td-2", state.Session{Harness: "opencode", ID: "ses_x"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		harness string
		t       td.Task
		want    string
	}{
		{"claude", build, "claude --permission-mode default --resume abc"},
		// opencode reopens the session in the agent it was created in.
		{"opencode", plan, "opencode --session ses_x"},
		// A session from another harness, or a harness that can't resume, starts afresh.
		{"opencode", build, ""},
		{"claude", plan, ""},
	} {
		if got := resume(c.harness, c.t); got != c.want {
			t.Errorf("ResumeCommand(%s, %s) = %q, want %q", c.harness, c.t.ID, got, c.want)
		}
	}
}

func TestRecordSessionSkipsUnknownID(t *testing.T) {
	repo := &ws.Repo{Root: "/src/kybern", Store: state.Store{Root: t.TempDir()}}
	if err := repo.RecordSession("td-1", state.Session{}); err != nil {
		t.Fatal(err)
	}
	if s, err := repo.Store.LoadSession(repo.Root, "td-1"); s != nil || err != nil {
		t.Fatalf("recorded %+v, %v", s, err)
	}
}
