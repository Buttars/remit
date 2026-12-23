package doctor_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/doctor"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/watchd"
)

type setup struct {
	e       *testrepo.Env
	cfg     config.Config
	cfgErr  error
	harness string
	// watchdDown leaves watchd's lock free, as when it isn't running.
	watchdDown bool
}

func spec(id, status string, labels ...string) td.Task {
	return td.Task{ID: id, Title: id, Status: status, Labels: labels, Description: "do it", Acceptance: "done"}
}

func run(t *testing.T, arrange func(s *setup)) []doctor.Finding {
	t.Helper()
	return report(t, arrange).Findings
}

func report(t *testing.T, arrange func(s *setup)) doctor.Report {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	e := testrepo.New(t)
	e.Deps = map[string][]string{}
	s := &setup{e: e, harness: "claude"}
	arrange(s)
	if !s.watchdDown {
		unlock, ok, err := e.Store.TryLock("watchd")
		if err != nil || !ok {
			t.Fatalf("holding watchd's lock: ok = %v, err = %v", ok, err)
		}
		defer unlock()
	}
	rep, err := doctor.Check(doctor.Env{R: e.Runner(), Repo: e.Repo(), Tasks: td.TD{R: e.Runner(), Dir: e.Root},
		Cfg: s.cfg, CfgErr: s.cfgErr, Harness: s.harness, Version: "1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func head(e *testrepo.Env, name string) string {
	return strings.TrimSpace(e.JJ("log", "--no-graph", "--ignore-working-copy", "-r", name, "-T", "commit_id"))
}

func TestChecks(t *testing.T) {
	agents := map[string]map[string]config.Session{"build": {"claude": {}}, "plan": {"claude": {}}}
	cases := []struct {
		name    string
		kind    string
		subject string
		arrange func(t *testing.T, s *setup)
		found   bool
	}{
		{"unspecified task", doctor.KindUnspecified, "td-1", func(t *testing.T, s *setup) {
			s.e.Tasks = []td.Task{{ID: "td-1", Status: "open", Description: "do it"}}
		}, true},
		{"specified task", doctor.KindUnspecified, "td-1", func(t *testing.T, s *setup) {
			s.e.Tasks = []td.Task{spec("td-1", "open")}
		}, false},

		{"unknown agent", doctor.KindAgent, "td-1", func(t *testing.T, s *setup) {
			s.cfg.Agents = agents
			s.e.Tasks = []td.Task{spec("td-1", "open", "agent:nope")}
		}, true},
		{"duplicate agent", doctor.KindAgent, "td-1", func(t *testing.T, s *setup) {
			s.cfg.Agents = agents
			s.e.Tasks = []td.Task{spec("td-1", "open", "agent:build", "agent:plan")}
		}, true},
		{"known agent", doctor.KindAgent, "td-1", func(t *testing.T, s *setup) {
			s.cfg.Agents = agents
			s.e.Tasks = []td.Task{spec("td-1", "open", "agent:plan")}
		}, false},

		{"bookmark gone", doctor.KindBookmarkGone, "td-1", func(t *testing.T, s *setup) {
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:gone")}
		}, true},
		{"bookmark present", doctor.KindBookmarkGone, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "working")
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b")}
		}, false},

		{"no live agent", doctor.KindNoAgent, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b")}
		}, true},
		{"live agent", doctor.KindNoAgent, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "working")
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b")}
		}, false},
		{"agent still launching", doctor.KindNoAgent, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			task := spec("td-1", "open", "bookmark:b")
			task.UpdatedAt = time.Now().Format(time.RFC3339Nano)
			s.e.Tasks = []td.Task{task}
		}, false},

		{"missing dependency", doctor.KindMissingDep, "td-1", func(t *testing.T, s *setup) {
			s.e.Tasks = []td.Task{spec("td-1", "open")}
			s.e.Deps["td-1"] = []string{"td-9"}
		}, true},
		{"present dependency", doctor.KindMissingDep, "td-1", func(t *testing.T, s *setup) {
			s.e.Tasks = []td.Task{spec("td-1", "open"), spec("td-2", "open")}
			s.e.Deps["td-1"] = []string{"td-2"}
		}, false},

		{"unknown repo", doctor.KindUnknownRepo, "td-1", func(t *testing.T, s *setup) {
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b", "repo:elsewhere")}
		}, true},
		{"own repo", doctor.KindUnknownRepo, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "working")
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b", "repo:proj")}
		}, false},

		{"dependencies on separate branches", doctor.KindSplitDeps, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("a", "master", "a.txt", "a\n")
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tasks = []td.Task{spec("td-1", "open"), spec("td-a", "in_review", "bookmark:a"), spec("td-b", "in_review", "bookmark:b")}
			s.e.Deps["td-1"] = []string{"td-a", "td-b"}
		}, true},
		{"dependencies on one line", doctor.KindSplitDeps, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("a", "master", "a.txt", "a\n")
			s.e.Workspace("b", "a", "b.txt", "b\n")
			s.e.Tasks = []td.Task{spec("td-1", "open"), spec("td-a", "in_review", "bookmark:a"), spec("td-b", "in_review", "bookmark:b")}
			s.e.Deps["td-1"] = []string{"td-a", "td-b"}
		}, false},

		{"dev shell differs from trunk", doctor.KindDevShell, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", ".envrc", "use flake\n")
		}, true},
		{"dev shell matches trunk", doctor.KindDevShell, "b", func(t *testing.T, s *setup) {
			s.e.Write("", ".envrc", "use flake\n")
			s.e.JJ("describe", "-m", "env")
			s.e.JJ("bookmark", "set", "master", "-r", "@")
			s.e.JJ("git", "push", "--remote", "origin", "-b", "master")
			s.e.JJ("new")
			s.e.Workspace("b", "master", "b.txt", "b\n")
		}, false},

		{"config does not parse", doctor.KindConfig, "", func(t *testing.T, s *setup) {
			s.cfgErr = errors.New("unexpected end of JSON input")
		}, true},
		{"config parses", doctor.KindConfig, "", func(t *testing.T, s *setup) {}, false},

		{"unknown $HERDR_AGENT", doctor.KindHarness, "$HERDR_AGENT", func(t *testing.T, s *setup) {
			s.harness = "pi"
		}, true},
		{"unknown configured harness", doctor.KindHarness, "agent build", func(t *testing.T, s *setup) {
			s.cfg.Agents = map[string]map[string]config.Session{"build": {"claude": {}, "pi": {}}}
		}, true},
		{"known harnesses", doctor.KindHarness, "agent build", func(t *testing.T, s *setup) {
			s.cfg.Agents = map[string]map[string]config.Session{"build": {"claude": {}, "opencode": {}}}
		}, false},

		{"agent lacks harness settings", doctor.KindHarnessSettings, "agent plan", func(t *testing.T, s *setup) {
			s.cfg.Agents = map[string]map[string]config.Session{"plan": {"opencode": {}}}
		}, true},
		{"agent has harness settings", doctor.KindHarnessSettings, "agent plan", func(t *testing.T, s *setup) {
			s.cfg.Agents = map[string]map[string]config.Session{"plan": {"claude": {}}}
		}, false},

		{"PR without a session", doctor.KindPRNoSession, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.PRs[1] = &testrepo.FakePR{Number: 1, Branch: "b", State: "OPEN", Head: head(s.e, "b")}
			s.e.Tasks = []td.Task{spec("td-1", "closed", "bookmark:b")}
		}, true},
		{"PR with a session", doctor.KindPRNoSession, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "idle")
			s.e.PRs[1] = &testrepo.FakePR{Number: 1, Branch: "b", State: "OPEN", Head: head(s.e, "b")}
			s.e.Tasks = []td.Task{spec("td-1", "closed", "bookmark:b")}
		}, false},
		{"PR while herdr is down", doctor.KindPRNoSession, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.PRs[1] = &testrepo.FakePR{Number: 1, Branch: "b", State: "OPEN", Head: head(s.e, "b")}
			s.e.Tasks = []td.Task{spec("td-1", "closed", "bookmark:b")}
			s.e.Fail["herdr"] = true
		}, false},

		{"closed, not landed", doctor.KindNotLanded, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "idle")
			s.e.Tasks = []td.Task{spec("td-1", "closed", "bookmark:b")}
		}, true},
		{"closed and landed", doctor.KindNotLanded, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "idle")
			s.e.Tasks = []td.Task{spec("td-1", "closed", "bookmark:b")}
			if err := s.e.Store.MarkLanded(s.e.Root, "b"); err != nil {
				t.Fatal(err)
			}
		}, false},

		{"stale: bookmark gone", doctor.KindStale, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "idle")
			s.e.JJ("bookmark", "delete", "b")
		}, true},
		{"stale: no task and no tab", doctor.KindStale, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
		}, true},
		{"workspace in use", doctor.KindStale, "b", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tab("b", "working")
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b")}
		}, false},

		{"no workspace", doctor.KindNoWorkspace, "td-1", func(t *testing.T, s *setup) {
			s.e.JJ("bookmark", "create", "b", "-r", "master")
			s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b")}
		}, true},
		{"no workspace, in review", doctor.KindNoWorkspace, "td-1", func(t *testing.T, s *setup) {
			s.e.JJ("bookmark", "create", "b", "-r", "master")
			s.e.Tasks = []td.Task{spec("td-1", "in_review", "bookmark:b")}
		}, true},
		{"workspace present", doctor.KindNoWorkspace, "td-1", func(t *testing.T, s *setup) {
			s.e.Workspace("b", "master", "b.txt", "b\n")
			s.e.Tasks = []td.Task{spec("td-1", "in_review", "bookmark:b")}
		}, false},

		{"forge account unresolved", doctor.KindForgeAccount, "forge account", func(t *testing.T, s *setup) {
			s.e.JJ("config", "unset", "--repo", "ai-ws.github-login")
		}, true},
		{"forge account without a token", doctor.KindForgeAccount, "forge account me", func(t *testing.T, s *setup) {
			s.e.Fail["gh auth"] = true
		}, true},
		{"forge account resolved", doctor.KindForgeAccount, "", func(t *testing.T, s *setup) {}, false},

		{"invalid max-agents", doctor.KindMaxAgents, "ai-ws.max-agents", func(t *testing.T, s *setup) {
			s.e.JJ("config", "set", "--repo", "ai-ws.max-agents", "lots")
		}, true},
		{"valid max-agents", doctor.KindMaxAgents, "ai-ws.max-agents", func(t *testing.T, s *setup) {
			s.e.JJ("config", "set", "--repo", "ai-ws.max-agents", "3")
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := run(t, func(s *setup) { c.arrange(t, s) })
			got := slices.ContainsFunc(fs, func(f doctor.Finding) bool {
				return f.Kind == c.kind && (c.subject == "" || f.Subject == c.subject)
			})
			if got != c.found {
				t.Fatalf("finding %s for %q: got %v, want %v; findings: %+v", c.kind, c.subject, got, c.found, fs)
			}
			for _, f := range fs {
				if f.Subject == "" || f.Message == "" || f.Fix == "" {
					t.Errorf("incomplete finding %+v", f)
				}
			}
		})
	}
}

func TestHealthyRepoHasNoFindings(t *testing.T) {
	fs := run(t, func(s *setup) {
		s.cfg.Agents = map[string]map[string]config.Session{"build": {"claude": {}}}
		s.e.Workspace("b", "master", "b.txt", "b\n")
		s.e.Tab("b", "working")
		s.e.Tasks = []td.Task{spec("td-1", "in_progress", "bookmark:b"), spec("td-2", "open"), spec("td-3", "closed")}
		s.e.Deps["td-2"] = []string{"td-1"}
	})
	if len(fs) != 0 {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestWatchdNotRunning(t *testing.T) {
	fs := run(t, func(s *setup) {
		s.cfg.Agents = map[string]map[string]config.Session{"build": {"claude": {}}}
		s.watchdDown = true
	})
	if len(fs) != 1 || fs[0].Kind != doctor.KindWatchd || fs[0].Fix != watchd.Start {
		t.Fatalf("findings = %+v, want watchd reported with how to start it", fs)
	}
}

func TestWorkOutsideRemitHasNoFindings(t *testing.T) {
	fs := run(t, func(s *setup) {
		s.cfg.Agents = map[string]map[string]config.Session{"build": {"claude": {}}}
		s.e.Tasks = []td.Task{spec("td-1", "in_progress"), spec("td-2", "blocked"), spec("td-3", "in_review")}
	})
	if len(fs) != 0 {
		t.Fatalf("findings = %+v; unmanaged tasks are deliberate, not problems", fs)
	}
}

func TestCorruptRecord(t *testing.T) {
	var bad string
	fs := run(t, func(s *setup) {
		if err := s.e.Store.SavePR(state.PR{Repo: s.e.Root, Name: "good"}); err != nil {
			t.Fatal(err)
		}
		bad = filepath.Join(s.e.Store.Root, "prs", filepath.Base(s.e.Root), "bad.json")
		if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	want := []doctor.Finding{{Kind: doctor.KindCorruptRecord, Subject: bad,
		Message: "does not parse, so ai-ws skips it and whatever it records is not acted on",
		Fix:     "repair it, or delete it to drop what it records: rm " + bad}}
	if !slices.Equal(fs, want) {
		t.Fatalf("findings = %+v, want %+v", fs, want)
	}
}

func TestContext(t *testing.T) {
	rep := report(t, func(s *setup) { s.harness = "opencode" })
	want := doctor.Context{Repo: "proj", Account: "me", Version: "1.2.3", Adapters: doctor.Adapters{
		Tasks: "td", Multiplexer: "herdr", Forge: "github", Harness: "opencode", Environment: []string{"direnv", "devenv"}}}
	if !reflect.DeepEqual(rep.Context, want) {
		t.Fatalf("context = %+v, want %+v", rep.Context, want)
	}
	rep = report(t, func(s *setup) { s.e.JJ("config", "unset", "--repo", "ai-ws.github-login") })
	if rep.Context.Account != "?" {
		t.Fatalf("account = %q, want ? when it can't be resolved", rep.Context.Account)
	}
}

func TestOutput(t *testing.T) {
	ctx := doctor.Context{Repo: "proj", Account: "me", Version: "1.2.3", Adapters: doctor.Adapters{
		Tasks: "td", Multiplexer: "herdr", Forge: "github", Harness: "claude", Environment: []string{"direnv", "devenv"}}}
	header := "repo: proj\nadapters: tasks td, multiplexer herdr, forge github, harness claude, environment direnv and devenv\naccount: me\nversion: 1.2.3\n\n"
	rep := doctor.Report{Context: ctx, Findings: []doctor.Finding{{Kind: doctor.KindMissingDep, Subject: "td-1", Message: "depends on td-9", Fix: "td dep rm td-1 td-9"}}}
	var b bytes.Buffer
	if err := doctor.Print(&b, rep); err != nil {
		t.Fatal(err)
	}
	if want := header + "td-1: depends on td-9\n  fix: td dep rm td-1 td-9\n"; b.String() != want {
		t.Fatalf("Print = %q, want %q", b.String(), want)
	}
	b.Reset()
	if err := doctor.Print(&b, doctor.Report{Context: ctx}); err != nil {
		t.Fatal(err)
	}
	if want := header + "no findings\n"; b.String() != want {
		t.Fatalf("Print = %q, want %q", b.String(), want)
	}
	out, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"context":{"repo":"proj","adapters":{"tasks":"td","multiplexer":"herdr","forge":"github","harness":"claude","environment":["direnv","devenv"]},"account":"me","version":"1.2.3"},` +
		`"findings":[{"kind":"missing-dep","subject":"td-1","message":"depends on td-9","fix":"td dep rm td-1 td-9"}]}`
	if string(out) != want {
		t.Fatalf("JSON = %s\nwant %s", out, want)
	}
}

func TestNoFindingsIsAnEmptyJSONArray(t *testing.T) {
	rep := report(t, func(s *setup) {})
	out, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"findings":[]`) {
		t.Fatalf("JSON = %s, want an empty findings array", out)
	}
}

func TestEpicChecks(t *testing.T) {
	epic := func(acceptance string) td.Task {
		return td.Task{ID: "td-e", Type: "epic", Status: "in_progress", Description: "goal", Acceptance: acceptance}
	}
	for _, c := range []struct {
		name  string
		task  td.Task
		found bool
	}{{"epic without acceptance criteria", epic(""), true}, {"epic with acceptance criteria", epic("outcomes"), false}} {
		t.Run(c.name, func(t *testing.T) {
			fs := run(t, func(s *setup) { s.e.Tasks = []td.Task{c.task} })
			got := slices.ContainsFunc(fs, func(f doctor.Finding) bool { return f.Kind == doctor.KindUnspecified && f.Subject == "td-e" })
			if got != c.found {
				t.Fatalf("got %v, want %v; findings: %+v", got, c.found, fs)
			}
		})
	}
}
