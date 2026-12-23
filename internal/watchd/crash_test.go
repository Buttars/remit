package watchd_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/herdr"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/watchd"
	"github.com/Buttars/kybern/internal/ws"
)

// crashed is the panic that stops a handler, standing in for watchd dying.
type crashed struct{}

// crasher counts a handler's side effects, and stops it right after the
// effect numbered at.
type crasher struct {
	n, at   int
	effects []string
}

func (c *crasher) effect(what string) {
	c.n++
	c.effects = append(c.effects, what)
	if c.n == c.at {
		panic(crashed{})
	}
}

func (c *crasher) wrap(e *testrepo.Env, d *watchd.Daemon) {
	inner := e.Runner()
	d.R = run.Func(func(cmd run.Cmd) (string, error) {
		out, err := inner.Run(cmd)
		if err == nil && effect(cmd) {
			c.effect(cmd.String())
		}
		return out, err
	})
	d.Store.Changed = func(p string) {
		rel, _ := filepath.Rel(e.Store.Root, p)
		c.effect("record " + rel)
	}
}

// effect reports whether cmd changes anything. Notifications don't count:
// they are allowed to repeat.
func effect(cmd run.Cmd) bool {
	a := append(slices.Clone(cmd.Args), "", "")
	switch cmd.Name {
	case "td":
		return slices.Contains([]string{"update", "comment", "block", "unblock", "reject", "approve", "close", "start"}, a[0])
	case "herdr":
		return slices.Contains([]string{"tab create", "tab close", "tab rename", "agent prompt", "workspace create"}, a[0]+" "+a[1])
	case "gh":
		return a[0] == "pr" && a[1] == "create"
	case "jj":
		switch a[0] {
		case "log", "op", "util", "status", "show", "diff", "root", "file", "evolog":
			return false
		case "bookmark", "workspace", "config":
			return a[1] != "list" && a[1] != "get"
		case "git":
			return a[1] != "remote"
		}
		return true
	case "direnv", "devenv":
		return true
	}
	return false
}

// stops runs step and reports whether it crashed.
func stops(e *testrepo.Env, d *watchd.Daemon, step func(*testrepo.Env, *watchd.Daemon)) (stopped bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crashed); !ok {
				panic(r)
			}
			stopped = true
		}
	}()
	step(e, d)
	return false
}

var rootHash = regexp.MustCompile(`-[0-9a-f]{8}\b`)

// snapshot is everything a handler can change that matters, in an order
// that doesn't depend on how it got there: state, which must match, and the
// messages told to agents (sent or queued) and notified to the user, which
// may repeat after a crash but must not be lost.
func snapshot(t *testing.T, e *testrepo.Env) (s, msgs []string) {
	t.Helper()
	for _, c := range e.Calls {
		a := append(slices.Clone(c.Args), "", "", "", "", "")
		switch {
		case c.Name == "herdr" && a[0] == "agent" && a[1] == "prompt":
			// Deliver joins what is queued for one agent, a repeat included.
			for _, text := range strings.Split(a[3], "\n\n") {
				msgs = append(msgs, "told "+text)
			}
		case c.Name == "herdr" && a[0] == "notification":
			msgs = append(msgs, "notified "+a[2]+": "+a[4])
		}
	}
	for _, task := range e.Tasks {
		l := slices.Clone(task.Labels)
		slices.Sort(l)
		s = append(s, fmt.Sprintf("task %s %s %v", task.ID, task.Status, slices.Compact(l)))
	}
	for id, cs := range e.Comments {
		var texts []string
		for _, c := range cs {
			texts = append(texts, c.Text)
		}
		s = append(s, fmt.Sprintf("comments %s %q", id, texts))
	}
	for label := range e.Agents {
		s = append(s, "tab "+label)
	}
	for n, pr := range e.PRs {
		s = append(s, fmt.Sprintf("pr %d %s %s", n, pr.Branch, pr.State))
	}
	for _, b := range strings.Fields(e.JJ("bookmark", "list", "--all-remotes", "-T", `name ++ "\n"`)) {
		s = append(s, "bookmark "+b)
	}
	for _, w := range strings.Fields(e.JJ("workspace", "list", "-T", `name ++ "\n"`)) {
		s = append(s, "workspace "+w)
	}
	for _, b := range strings.Fields(e.Sh(e.Base, "git", "--git-dir", e.Remote, "for-each-ref", "--format=%(refname:short)", "refs/heads")) {
		s = append(s, "remote "+b)
	}
	entries, _ := os.ReadDir(e.Base)
	for _, entry := range entries {
		s = append(s, "dir "+entry.Name())
	}
	err := filepath.WalkDir(e.Store.Root, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		rel, _ := filepath.Rel(e.Store.Root, p)
		// Paths hash the repo root, which differs between runs.
		rel = rootHash.ReplaceAllString(rel, "")
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		switch strings.Split(rel, string(filepath.Separator))[0] {
		case "queue":
			var m state.Message
			if err := json.Unmarshal(data, &m); err != nil {
				return err
			}
			for _, text := range strings.Split(m.Text, "\n\n") {
				msgs = append(msgs, "told "+text)
			}
		case "validations":
			var v state.Validation
			if err := json.Unmarshal(data, &v); err != nil {
				return err
			}
			s = append(s, fmt.Sprintf("record %s name=%s verdict=%s cleared=%v", rel, v.Name, v.Verdict, v.Cleared))
		default:
			s = append(s, "record "+rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range s {
		s[i] = changeID.ReplaceAllString(s[i], "CHANGE")
	}
	for i := range msgs {
		msgs[i] = changeID.ReplaceAllString(msgs[i], "CHANGE")
	}
	slices.Sort(s)
	slices.Sort(msgs)
	return s, slices.Compact(msgs)
}

// changeID matches a jj change ID, which is random per repo.
var changeID = regexp.MustCompile(`\b[k-z]{12}\b`)

// crashTest stops step after each of its side effects in turn, reruns it,
// and checks it ends where an uninterrupted run does.
func crashTest(t *testing.T, setup func(*testing.T) (*testrepo.Env, *watchd.Daemon), step func(*testrepo.Env, *watchd.Daemon)) {
	e, d := setup(t)
	c := &crasher{}
	c.wrap(e, d)
	step(e, d)
	want, wantMsgs := snapshot(t, e)
	if c.n == 0 {
		t.Fatal("the handler had no side effects to stop after")
	}
	for at := 1; at <= c.n; at++ {
		t.Run(fmt.Sprintf("stopped after %d of %d", at, c.n), func(t *testing.T) {
			t.Parallel()
			e, d := setup(t)
			c := &crasher{at: at}
			c.wrap(e, d)
			if !stops(e, d, step) {
				t.Fatalf("ran to the end with %d side effects", c.n)
			}
			stopped := c.effects[at-1]
			c.at = 0
			step(e, d)
			got, msgs := snapshot(t, e)
			if !slices.Equal(got, want) {
				t.Errorf("stopped after %s, the rerun left:\n%s\nwant:\n%s", stopped, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			for _, m := range wantMsgs {
				if !slices.Contains(msgs, m) {
					t.Errorf("stopped after %s, the rerun lost: %.200s", stopped, m)
				}
			}
		})
	}
}

func checkAgents(_ *testrepo.Env, d *watchd.Daemon) { d.CheckAgents() }
func pollAll(_ *testrepo.Env, d *watchd.Daemon)     { d.PollAll() }

func TestCrashSafeDeliver(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e := testrepo.New(t)
		e.Tab("w1", "idle")
		if err := e.Store.Enqueue(state.Message{Repo: e.Root, Name: "w1", Text: "hello"}); err != nil {
			t.Fatal(err)
		}
		return e, &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
	}, func(e *testrepo.Env, d *watchd.Daemon) {
		// The agent is idle again by the time a rerun delivers.
		e.Tab("w1", "idle")
		if err := ws.Deliver(d.Store, herdr.Herdr{R: d.R}); err != nil {
			panic(err)
		}
	})
}

func TestCrashSafeLandQueued(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e := testrepo.New(t)
		e.Workspace("w1", "master", "w1.txt", "one\n")
		e.Tab("w1", "idle")
		if err := e.Store.QueueLand(e.Root, "w1"); err != nil {
			t.Fatal(err)
		}
		return e, &watchd.Daemon{R: e.Runner(), Store: e.Store, Config: e.Config}
	}, func(_ *testrepo.Env, d *watchd.Daemon) { d.LandQueued() })
}

func TestCrashSafePollMerged(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := opened(t)
		e.PRs[1].State = "MERGED"
		return e, d
	}, pollAll)
}

func TestCrashSafePollClosed(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := opened(t)
		e.PRs[1].State = "CLOSED"
		return e, d
	}, pollAll)
}

func TestCrashSafePollReviewActivity(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := opened(t)
		e.PRs[1].Comments = append(e.PRs[1].Comments, comment("alice", "2026-12-04T10:00:00Z", "Please rename this."))
		e.PRs[1].Checks = []map[string]any{{"name": "build", "conclusion": "FAILURE"}}
		return e, d
	}, pollAll)
}

func TestCrashSafePruneAll(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := opened(t)
		if err := e.Store.SaveRepo(e.Root); err != nil {
			t.Fatal(err)
		}
		e.PRs[1].State = "MERGED"
		return e, d
	}, func(_ *testrepo.Env, d *watchd.Daemon) { d.PruneAll() })
}

func TestCrashSafeAgentGone(t *testing.T) {
	t.Parallel()
	crashTest(t, pickupRepo, checkAgents)
}

func TestCrashSafeRebaseConflict(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := stacked(t)
		rewrite(e, "parent", "a.txt", "parent again\n")
		return e, d
	}, checkAgents)
}

func TestCrashSafeReturnToLiveAgent(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := rejectedEnv(t)
		e.Workspace("fix", "master", "f.txt", "f\n")
		e.Tab("fix", "working")
		return e, d
	}, checkAgents)
}

func TestCrashSafeReturnToGoneAgent(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := rejectedEnv(t)
		e.Workspace("fix", "master", "f.txt", "f\n")
		return e, d
	}, checkAgents)
}

func TestCrashSafePickup(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := pickupEnv(t)
		e.Tasks = []td.Task{spec("td-1", "One", "open", "P1"), spec("td-2", "Two", "open", "P2")}
		return e, d
	}, checkAgents)
}

func TestCrashSafeNeedsInfo(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := pickupEnv(t)
		task := spec("td-1", "Vague", "open", "P2")
		task.Acceptance = ""
		e.Tasks = []td.Task{task}
		return e, d
	}, checkAgents)
}

func TestCrashSafeValidateStart(t *testing.T) {
	t.Parallel()
	crashTest(t, validateEnv, checkAgents)
}

func TestCrashSafeValidateClear(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := validateEnv(t)
		d.CheckAgents()
		verdict(t, e, true, "all good")
		return e, d
	}, checkAgents)
}

func TestCrashSafeValidateSessionGone(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := validateEnv(t)
		d.CheckAgents()
		delete(e.Agents, validateTab)
		return e, d
	}, checkAgents)
}

func TestCrashSafeEpicValidateStart(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := epicEnv(t)
		setStatus(e, "td-2", "in_review")
		return e, d
	}, checkAgents)
}

func TestCrashSafeEpicGapSessionGone(t *testing.T) {
	t.Parallel()
	crashTest(t, func(t *testing.T) (*testrepo.Env, *watchd.Daemon) {
		e, d := gapped(t)
		delete(e.Agents, epicTab)
		return e, d
	}, checkAgents)
}
