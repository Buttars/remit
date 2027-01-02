package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/status"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/ws"
)

// The test binary reruns itself as remit or ai-ws, since a command may exit
// the process (watchd, session-exec) and reads the process's streams.
func TestMain(m *testing.M) {
	if args := os.Getenv("REMIT_TEST_ARGS"); args != "" {
		var argv []string
		if err := json.Unmarshal([]byte(args), &argv); err != nil {
			panic(err)
		}
		os.Exit(Main(os.Getenv("REMIT_TEST_NAME"), argv))
	}
	os.Exit(m.Run())
}

type result struct {
	code           int
	stdout, stderr string
}

// invoke runs name with args in an empty directory, outside any session.
func invoke(t *testing.T, name string, args ...string) (result, string) {
	t.Helper()
	dir := t.TempDir()
	return invokeIn(t, dir, name, args...), dir
}

func invokeIn(t *testing.T, dir, name string, args ...string) result {
	t.Helper()
	argv, _ := json.Marshal(args)
	cmd := exec.Command(os.Args[0])
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "REMIT_TEST_ARGS="+string(argv), "REMIT_TEST_NAME="+name,
		"XDG_STATE_HOME="+dir+"/state", "XDG_CONFIG_HOME="+dir+"/config",
		"TD_MONITOR=", "REMIT_TASK=", "TD_TASK=", "REMIT_CONFIG_DIR=")
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	r := result{stdout: out.String(), stderr: errOut.String()}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		r.code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestExitCodes(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"remit", nil, 2, "remit: no command given"},
		{"remit", []string{"some-name"}, 2, `remit: unknown command "some-name"`},
		{"remit", []string{"task"}, 2, "remit: task needs a command"},
		{"remit", []string{"session", "screen"}, 2, `remit: unknown command "session screen"`},
		{"remit", []string{"diff", "a", "b"}, 2, "remit: wrong number of arguments\nusage: remit diff [WORK]"},
		{"remit", []string{"session", "go", "a", "b"}, 2, "remit: wrong number of arguments"},
		{"remit", []string{"approve", "b1", "--all"}, 2, "remit: --all takes every in-review bookmark, so it takes no WORK"},
		{"remit", []string{"approve", "-m", " "}, 2, "remit: -m is empty"},
		{"remit", []string{"internal", "hook", "opened", "td-1"}, 2, `remit: unknown hook "opened"`},
		{"remit", []string{"internal", "hook", "closed"}, 2, "remit: wrong number of arguments"},
		{"remit", []string{"run"}, 2, "remit: wrong number of arguments\nusage: remit run WORK"},
		{"remit", []string{"run", "td-1", "td-2"}, 2, "remit: wrong number of arguments"},
		{"remit", []string{"run", "td-1", "--bogus"}, 2, "remit: unknown flag --bogus"},
		{"remit", []string{"run", "td-1", "--on"}, 2, "remit: --on needs a value"},
		{"remit", []string{"pickup", "maybe"}, 2, `remit: pickup takes on or off, not "maybe"`},
		{"remit", []string{"session", "tell", "b1", "hello"}, 2, "remit: wrong number of arguments"},
		{"remit", []string{"session", "tell", "b1"}, 2, "remit: the text goes in -m TEXT"},
		{"remit", []string{"task", "verdict", "maybe", "-m", "x"}, 2, `remit: verdict is pass, fail, gap or steered, not "maybe"`},
		{"remit", []string{"task", "verdict", "steered", "-m", "x"}, 2, "remit: verdict steered takes no -m"},
		{"remit", []string{"task", "verdict", "pass", "-m", "ok"}, 1, "remit: remit task verdict acts on a session's task, and REMIT_TASK is not set"},
		{"remit", []string{"task", "reply", "-m", "ok", "--pr", "x"}, 2, `remit: --pr takes a PR number, not "x"`},
		{"remit", []string{"done", "b1"}, 1, "remit: "},
		{"remit", []string{"help"}, 0, ""},
		{"remit", []string{"help", "session", "tell"}, 0, ""},
		{"remit", []string{"help", "nothing"}, 2, `remit: no help for "nothing"`},
		{"remit", []string{"run", "--help"}, 0, ""},
		{"ai-ws", []string{"some-name"}, 2, `remit: unknown command "some-name"`},
		{"ai-ws", []string{"agent-exec"}, 2, `remit: unknown command "agent-exec"`},
		{"ai-ws", []string{"validate", "pass", "td-1"}, 2, "remit: usage: ai-ws validate"},
		{"ai-ws", []string{"whoami"}, 2, "remit: ai-ws whoami is removed: remit doctor shows the account"},
		{"remit", []string{"whoami"}, 2, `remit: unknown command "whoami"`},
		{"remit", []string{"status", "b1", "b2"}, 2, "remit: wrong number of arguments\nusage: remit status [WORK] [--json]"},
		{"ai-ws", []string{"--help"}, 0, "remit: ai-ws is deprecated; use: remit help\n"},
		{"ai-ws", []string{"task"}, 2, "remit: ai-ws is deprecated; use: remit run\nremit: wrong number of arguments"},
	}
	for _, c := range cases {
		t.Run(c.name+" "+strings.Join(c.args, " "), func(t *testing.T) {
			r, dir := invoke(t, c.name, c.args...)
			if r.code != c.code || !strings.HasPrefix(r.stderr, c.stderr) {
				t.Fatalf("exit %d, stderr %q; want %d, stderr starting %q", r.code, r.stderr, c.code, c.stderr)
			}
			if c.code == 2 {
				// A usage error does nothing, not even log the run.
				if _, err := os.Stat(dir + "/state"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("usage error left state behind: %v", err)
				}
			}
		})
	}
}

func TestHelpListsCommandsByStage(t *testing.T) {
	r, _ := invoke(t, "remit", "help")
	last := -1
	for _, want := range []string{"RUN WORK", "remit run WORK", "REVIEW", "remit diff [WORK]", "remit approve", "LAND AND RECOVER", "remit land WORK",
		"OPERATE", "remit status", "REACH A SESSION", "remit session go [WORK]", "remit session tell", "IN A SESSION", "remit task verdict",
		"remit help config", "remit help labels"} {
		i := strings.Index(r.stdout, want)
		if i < last {
			t.Fatalf("%q missing or out of order in:\n%s", want, r.stdout)
		}
		last = i
	}
	if strings.Contains(r.stdout, "internal") {
		t.Fatalf("main help lists the internal group:\n%s", r.stdout)
	}
	for _, topic := range []string{"config", "labels"} {
		if r, _ := invoke(t, "remit", "help", topic); r.code != 0 || r.stdout == "" {
			t.Fatalf("help %s: exit %d, stdout %q", topic, r.code, r.stdout)
		}
	}
}

func TestVersion(t *testing.T) {
	r, dir := invoke(t, "remit", "--version")
	if r.code != 0 || r.stdout != "remit dev\n" || r.stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0, \"remit dev\\n\"", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(dir + "/state"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--version left state behind: %v", err)
	}
}

func TestParse(t *testing.T) {
	spec := flags{"--on": true, "--no-focus": false, "-m": true}
	cases := []struct {
		args  []string
		pos   []string
		flags map[string][]string
		err   string
	}{
		{args: []string{"--no-focus", "td-1"}, pos: []string{"td-1"}, flags: map[string][]string{"--no-focus": {""}}},
		{args: []string{"td-1", "--on", "b", "--no-focus"}, pos: []string{"td-1"}, flags: map[string][]string{"--on": {"b"}, "--no-focus": {""}}},
		{args: []string{"--on=b", "td-1"}, pos: []string{"td-1"}, flags: map[string][]string{"--on": {"b"}}},
		{args: []string{"-m", "--no-focus is text"}, flags: map[string][]string{"-m": {"--no-focus is text"}}},
		{args: []string{"-m", "-"}, flags: map[string][]string{"-m": {"-"}}},
		{args: []string{"a", "--", "--on", "b"}, pos: []string{"a", "--on", "b"}, flags: map[string][]string{}},
		{args: []string{"--help"}, flags: map[string][]string{"--help": {""}}},
		{args: []string{"--force"}, err: "unknown flag --force"},
		{args: []string{"--no-focus=yes"}, err: "--no-focus takes no value"},
		{args: []string{"td-1", "-m"}, err: "-m needs a value"},
	}
	for _, c := range cases {
		p, err := parse(c.args, spec)
		if c.err != "" {
			var u usageError
			if !errors.As(err, &u) || err.Error() != c.err {
				t.Errorf("parse(%q) = %v, want usage error %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(p.pos, c.pos) || !reflect.DeepEqual(p.flags, c.flags) {
			t.Errorf("parse(%q) = %q %q %v, want %q %q", c.args, p.pos, p.flags, err, c.pos, c.flags)
		}
	}
}

func TestMessage(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = stdin }()
	_, _ = w.WriteString("from\nstdin\n")
	w.Close()
	p, _ := parse([]string{"-m", "-"}, flags{"-m": true})
	if got, err := p.message(); err != nil || got != "from\nstdin" {
		t.Fatalf("message() = %q, %v", got, err)
	}
	p, _ = parse([]string{"-m", " "}, flags{"-m": true})
	if _, err := p.message(); err == nil {
		t.Fatal("an empty -m was accepted")
	}
}

func TestTranslate(t *testing.T) {
	cases := []struct {
		old  []string
		new  []string
		task string
	}{
		{[]string{"task", "--no-focus", "td-1"}, []string{"run", "--no-focus", "td-1"}, ""},
		{[]string{"land", "b1"}, []string{"land", "b1"}, ""},
		{[]string{"done", "b1"}, []string{"done", "b1"}, ""},
		{[]string{"pickup", "on"}, []string{"pickup", "on"}, ""},
		{[]string{"prune"}, []string{"prune"}, ""},
		{[]string{"status"}, []string{"status"}, ""},
		{[]string{"doctor", "--json"}, []string{"doctor", "--json"}, ""},
		{[]string{"log", "-f"}, []string{"log", "-f"}, ""},
		{[]string{"watchd"}, []string{"watchd"}, ""},
		{[]string{"tell", "b1", "hi there"}, []string{"session", "tell", "b1", "-m", "hi there"}, ""},
		{[]string{"reply", "7", "done"}, []string{"task", "reply", "-m", "done", "--pr", "7"}, ""},
		{[]string{"validate", "pass", "td-1", "ok"}, []string{"task", "verdict", "pass", "-m", "ok"}, "td-1"},
		{[]string{"validate", "fail", "td-1", "no"}, []string{"task", "verdict", "fail", "-m", "no"}, "td-1"},
		{[]string{"validate", "gap", "td-e", "gaps"}, []string{"task", "verdict", "gap", "-m", "gaps"}, "td-e"},
		{[]string{"validate", "steered", "td-e"}, []string{"task", "verdict", "steered"}, "td-e"},
		{[]string{"session-exec", "--record", "td-1", "build", "--", "opencode"}, []string{"internal", "session-exec", "--record", "td-1", "build", "--", "opencode"}, ""},
	}
	for _, c := range cases {
		got, task, err := translate(c.old)
		if err != nil || !reflect.DeepEqual(got, c.new) || task != c.task {
			t.Errorf("translate(%q) = %q %q %v, want %q %q", c.old, got, task, err, c.new, c.task)
		}
		if _, _, err := lookup(got); err != nil {
			t.Errorf("lookup(%q): %v", got, err)
		}
	}
	for _, old := range [][]string{nil, {"bogus"}, {"tell", "b1"}, {"reply", "7"}, {"validate", "steered"}, {"whoami"}} {
		if _, _, err := translate(old); !errors.As(err, new(usageError)) {
			t.Errorf("translate(%q) = %v, want a usage error", old, err)
		}
	}
}

// fakeTD answers td show and td list --labels from tasks, keyed by ID.
func fakeTD(tasks map[string]string) run.Runner {
	return run.Func(func(c run.Cmd) (string, error) {
		switch {
		case c.Name == "td" && c.Args[0] == "show":
			if t, ok := tasks[c.Args[1]]; ok {
				return t, nil
			}
			return `{"error":{"message":"issue not found"}}`, errors.New("exit 1")
		case c.Name == "td" && c.Args[0] == "list":
			label := c.Args[len(c.Args)-2]
			var out []json.RawMessage
			for _, t := range tasks {
				if strings.Contains(t, `"`+label+`"`) {
					out = append(out, json.RawMessage(t))
				}
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		}
		return "", errors.New("unexpected " + c.String())
	})
}

func TestWork(t *testing.T) {
	c := &cli{repo: &ws.Repo{Root: "/repo"}, r: fakeTD(map[string]string{
		"td-1": `{"id":"td-1","status":"in_progress","labels":["bookmark:b1"]}`,
		"td-2": `{"id":"td-2","status":"open","labels":[]}`,
		"td-3": `{"id":"td-3","status":"in_review","labels":["bookmark:b3"]}`,
		"td-4": `{"id":"td-4","status":"open","labels":["bookmark:b3"]}`,
		"td-5": `{"id":"td-5","status":"open","labels":["bookmark:b5"]}`,
		"td-6": `{"id":"td-6","status":"blocked","labels":["bookmark:b5"]}`,
		// A task ID that is also a bookmark name reads as the task.
		"b9": `{"id":"b9","status":"open","labels":["bookmark:other"]}`,
	})}
	bookmarks := []struct{ work, want, err string }{
		{"td-1", "b1", ""},
		{"b1", "b1", ""},
		{"b9", "other", ""},
		{"td-2", "", "td-2 has no bookmark"},
	}
	for _, b := range bookmarks {
		got, err := c.bookmark(b.work)
		if got != b.want || (err == nil) != (b.err == "") || err != nil && !strings.HasPrefix(err.Error(), b.err) {
			t.Errorf("bookmark(%s) = %q, %v; want %q, %q", b.work, got, err, b.want, b.err)
		}
	}
	tasks := []struct{ work, want, err string }{
		{"td-2", "td-2", ""},
		{"b1", "td-1", ""},
		{"b3", "td-4", ""},
		{"b5", "", "bookmark b5 has 2 open tasks"},
		{"nothing", "", "nothing is not a task, nor a bookmark with an open task"},
	}
	for _, tc := range tasks {
		got, err := c.taskOf(tc.work)
		if got != tc.want || (err == nil) != (tc.err == "") || err != nil && !strings.HasPrefix(err.Error(), tc.err) {
			t.Errorf("taskOf(%s) = %q, %v; want %q, %q", tc.work, got, err, tc.want, tc.err)
		}
	}
}

// call runs one command line in-process against c, as Main would after
// loading the config.
func call(c *cli, args ...string) error {
	cmd, rest, err := lookup(args)
	if err != nil {
		return err
	}
	p, err := parse(rest, cmd.flags)
	if err == nil && cmd.check != nil {
		err = cmd.check(p)
	}
	if err != nil {
		return err
	}
	c.cmd = cmd
	return cmd.run(c, p)
}

// stub puts an executable name on PATH running script.
func stub(t *testing.T, name, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func reviewEnv(t *testing.T) (*testrepo.Env, *cli) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	e.Tasks = []td.Task{
		{ID: "td-1", Status: "in_review", Labels: []string{"bookmark:w1"}},
		{ID: "td-2", Status: "open"},
	}
	return e, &cli{cwd: e.Root, r: e.Runner(), repo: e.Repo()}
}

func TestDiff(t *testing.T) {
	_, c := reviewEnv(t)
	got := filepath.Join(t.TempDir(), "stdin")
	stub(t, "diffnav", "cat > "+got)
	stub(t, "fzf", "head -n 1")
	for _, args := range [][]string{{"diff", "td-1"}, {"diff", "w1"}, {"diff"}} {
		os.Remove(got)
		if err := call(c, args...); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if data, err := os.ReadFile(got); err != nil || !strings.Contains(string(data), "w1.txt") {
			t.Fatalf("%q: diffnav read %q, %v; want w1's diff", args, data, err)
		}
	}
	if err := call(c, "diff", "td-2"); err == nil || !strings.Contains(err.Error(), "td-2 hasn't started") {
		t.Fatalf("diff of a task without a bookmark: %v", err)
	}
}

func TestSessionGo(t *testing.T) {
	e, c := reviewEnv(t)
	e.Tasks[0].Status = "in_progress"
	stub(t, "fzf", "head -n 1")
	for _, args := range [][]string{{"session", "go", "td-1"}, {"session", "go", "w1"}, {"session", "go"}} {
		e.Calls = nil
		if err := call(c, args...); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if got := e.Called("herdr", "focus"); len(got) != 1 || !strings.Contains(got[0], "p:ai · proj-w1") {
			t.Fatalf("%q: herdr calls %q, want w1's agent focused", args, got)
		}
	}
	if err := call(c, "session", "go", "td-2"); err == nil || !strings.Contains(err.Error(), "remit run td-2") {
		t.Fatalf("go to a task without a bookmark: %v", err)
	}
}

func TestApprove(t *testing.T) {
	e, c := reviewEnv(t)
	c.cwd = e.WS("w1")
	if err := call(c, "approve", "-m", "reviewed"); err != nil {
		t.Fatal(err)
	}
	if got := e.Called("td", "approve"); len(got) != 1 || got[0] != "td approve td-1 --reason reviewed" {
		t.Fatalf("td calls %q", got)
	}
	e.Tasks[0].Status = "in_review"
	e.Calls = nil
	c.cwd = e.Root
	if err := call(c, "approve", "td-1"); err != nil {
		t.Fatal(err)
	}
	if got := e.Called("td", "approve"); len(got) != 1 || got[0] != "td approve td-1" {
		t.Fatalf("td calls %q", got)
	}
}

func TestHookClosed(t *testing.T) {
	e, c := reviewEnv(t)
	t.Setenv("TD_MONITOR", "")
	e.Tasks[0].Status = "closed"
	if err := call(c, "internal", "hook", "closed", "td-1"); err != nil {
		t.Fatal(err)
	}
	reqs, err := e.Store.QueuedLands()
	if err != nil || len(reqs) != 1 || reqs[0].Name != "w1" {
		t.Fatalf("queued %+v, %v; want w1", reqs, err)
	}
}

func TestStatusRow(t *testing.T) {
	r := fakeTD(map[string]string{
		"td-1": `{"id":"td-1","status":"in_progress","labels":["bookmark:b1"]}`,
		"td-2": `{"id":"td-2","status":"in_progress","labels":[]}`,
		"td-3": `{"id":"td-3","status":"open","labels":[]}`,
	})
	c := &cli{}
	tasks := td.TD{R: r, Dir: "/repo"}
	rows := []status.Row{
		{Bookmark: "b1", Agent: "working"},
		{Bookmark: "b2", Agent: status.NoTab},
		{Bookmark: "-", Agent: status.Unmanaged, Tasks: []td.Task{{ID: "td-2"}, {ID: "td-4"}}},
	}
	cases := []struct{ work, bookmark, tasks, err string }{
		{"td-1", "b1", "", ""},
		{"b2", "b2", "", ""},
		{"td-2", "-", "td-2", ""},
		{"td-3", "", "", "td-3 has no bookmark"},
		{"nothing", "", "", "nothing is not a task, nor a bookmark"},
	}
	for _, tc := range cases {
		got, err := c.statusRow(tasks, rows, tc.work)
		if (err == nil) != (tc.err == "") || err != nil && !strings.HasPrefix(err.Error(), tc.err) {
			t.Errorf("statusRow(%s) error = %v, want %q", tc.work, err, tc.err)
			continue
		}
		if err != nil {
			continue
		}
		var ids []string
		for _, t := range got[0].Tasks {
			ids = append(ids, t.ID)
		}
		if len(got) != 1 || got[0].Bookmark != tc.bookmark || strings.Join(ids, ",") != tc.tasks {
			t.Errorf("statusRow(%s) = %+v, want bookmark %s with tasks %q", tc.work, got, tc.bookmark, tc.tasks)
		}
	}
}

func TestCommandsThatQueueWorkWarnWithoutWatchd(t *testing.T) {
	var got []string
	for _, c := range commands {
		if c.queues {
			got = append(got, c.name)
		}
	}
	if want := []string{"run", "land", "session tell"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("queueing commands = %v, want %v", got, want)
	}
}
