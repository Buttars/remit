// Package testrepo builds throwaway jj repos for tests: real jj and git against
// a local bare remote, with fake gh and herdr that record what they were asked.
package testrepo

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

type FakePR struct {
	Number    int
	Branch    string
	State     string
	Head      string
	Title     string
	Mergeable string // MERGEABLE when empty
	Reviews   []map[string]any
	Comments  []map[string]any
	Checks    []map[string]any
	Inline    []map[string]any
}

type Env struct {
	t      testing.TB
	Base   string // holds proj, proj-NAME workspaces, remote.git
	Root   string
	Remote string
	Store  state.Store
	Config config.Dir

	mu    sync.Mutex
	Calls []run.Cmd
	// Agents maps a tab label to the agent status there; the tab exists while
	// the key does, and an empty status is a tab with no agent.
	Agents map[string]string
	// Restored counts the extra agentless tabs with a label, as herdr leaves
	// after restoring tabs beside ones opened since.
	Restored map[string]int
	// HerdrWorkspaces maps a herdr workspace label to its id; workspace
	// create adds to it.
	HerdrWorkspaces map[string]string
	PRs             map[int]*FakePR
	// Tasks is the fake td database.
	Tasks []td.Task
	// Deps maps a task ID to the IDs it depends on.
	Deps map[string][]string
	// Comments maps a task ID to its td comments.
	Comments map[string][]td.Comment
	// Hook, when set, runs after every real jj command.
	Hook func(c run.Cmd)
	// LateAgents leaves a new tab without an agent, as herdr reports it until
	// the agent has started.
	LateAgents bool
	// Fail makes any command whose String() contains a key fail.
	Fail map[string]bool
	// Missing makes a fake program (direnv, devenv) fail as not installed.
	Missing map[string]bool
}

// shared is set once ShareEnv has set the environment for the whole process.
var shared bool

// env writes a home and a jj config under dir and returns the variables
// that point jj and git at them.
func env(dir string) (map[string]string, error) {
	home := filepath.Join(dir, "home")
	cfg := filepath.Join(dir, "jj.toml")
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(cfg, []byte("[user]\nname = \"Test\"\nemail = \"test@example.com\"\n[ui]\npaginate = \"never\"\n"), 0o644); err != nil {
		return nil, err
	}
	// REMIT_CONFIG_DIR keeps anything that misses an Env's Config off the
	// user's own config.
	return map[string]string{"HOME": home, "JJ_CONFIG": cfg, "GIT_CONFIG_GLOBAL": "/dev/null", "REMIT_CONFIG_DIR": filepath.Join(dir, "remit-config")}, nil
}

// ShareEnv sets, once for the whole test binary, the environment New
// otherwise sets per test. t.Setenv rules out t.Parallel, so a package whose
// repo tests run in parallel calls this from TestMain. It returns the
// directory to remove after m.Run.
func ShareEnv() (string, error) {
	dir, err := os.MkdirTemp("", "testrepo-")
	if err != nil {
		return "", err
	}
	vars, err := env(dir)
	if err != nil {
		return dir, err
	}
	for k, v := range vars {
		if err := os.Setenv(k, v); err != nil {
			return dir, err
		}
	}
	shared = true
	return dir, nil
}

func New(t testing.TB) *Env {
	t.Helper()
	tmp := t.TempDir()
	if !shared {
		vars, err := env(tmp)
		must(t, err)
		for k, v := range vars {
			t.Setenv(k, v)
		}
	}
	e := &Env{
		t:        t,
		Base:     filepath.Join(tmp, "src"),
		Store:    state.Store{Root: filepath.Join(tmp, "state")},
		Config:   config.Dir(filepath.Join(tmp, "config")),
		Agents:   map[string]string{},
		Restored: map[string]int{},
		PRs:      map[int]*FakePR{},
		Fail:     map[string]bool{},
		Missing:  map[string]bool{},
	}
	e.Root = filepath.Join(e.Base, "proj")
	e.Remote = filepath.Join(e.Base, "remote.git")
	must(t, os.MkdirAll(e.Base, 0o755))
	e.Sh(e.Base, "git", "init", "-q", "--bare", "remote.git")
	e.Sh(e.Base, "jj", "git", "init", "proj")
	e.JJ("git", "remote", "add", "origin", "../remote.git")
	e.Write("", "a.txt", "base\n")
	e.JJ("describe", "-m", "base")
	e.JJ("bookmark", "create", "master", "-r", "@")
	e.JJ("bookmark", "track", "master", "--remote", "origin")
	e.JJ("git", "push", "--remote", "origin", "-b", "master")
	e.Set("adapter.github.login", "me")
	e.JJ("new", "master")
	return e
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Sh runs a real command and fails the test on error.
func (e *Env) Sh(dir, name string, args ...string) string {
	e.t.Helper()
	out, err := run.Exec{}.Run(run.Cmd{Dir: dir, Name: name, Args: args})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *Env) Set(key, value string) {
	e.t.Helper()
	must(e.t, config.Set(e.Config, key, value, ""))
}

const Agents = "[adapter.claude.agents]\nplan = { args = [\"--permission-mode\", \"plan\"] }\nbuild = { args = [\"--permission-mode\", \"default\"] }\n"

func (e *Env) ConfigTOML(content string) {
	e.t.Helper()
	must(e.t, os.MkdirAll(string(e.Config), 0o755))
	must(e.t, os.WriteFile(e.Config.Path(config.ConfigFile), []byte(content), 0o644))
}

func (e *Env) Unset(key string) {
	e.t.Helper()
	must(e.t, config.Unset(e.Config, key, ""))
}

// JJ runs jj in the default workspace.
func (e *Env) JJ(args ...string) string { return e.Sh(e.Root, "jj", args...) }

// WS is the directory of workspace name ("" for the default one).
func (e *Env) WS(name string) string {
	if name == "" {
		return e.Root
	}
	return filepath.Join(e.Base, "proj-"+name)
}

func (e *Env) Write(ws, file, content string) {
	e.t.Helper()
	must(e.t, os.WriteFile(filepath.Join(e.WS(ws), file), []byte(content), 0o644))
}

// Commit adds a commit writing file in workspace name and leaves an empty
// working copy on top, as an agent's finished work looks.
func (e *Env) Commit(name, file, content string) {
	e.t.Helper()
	e.Write(name, file, content)
	e.Sh(e.WS(name), "jj", "describe", "-m", name+" "+file)
	e.Sh(e.WS(name), "jj", "new")
}

// Workspace adds workspace name on parent with bookmark name on one commit.
func (e *Env) Workspace(name, parent, file, content string) {
	e.t.Helper()
	e.JJ("workspace", "add", "--name", name, "-r", parent, e.WS(name))
	e.Write(name, file, content)
	e.Sh(e.WS(name), "jj", "describe", "-m", name+" work")
	e.Sh(e.WS(name), "jj", "bookmark", "create", name, "-r", "@")
	e.Sh(e.WS(name), "jj", "new")
}

// Tab gives workspace name a herdr tab whose agent has status.
func (e *Env) Tab(name, status string) { e.Agents["ai · proj-"+name] = status }

// RestoredTab gives workspace name another agentless tab with its label.
func (e *Env) RestoredTab(name string) { e.Restored["ai · proj-"+name]++ }

// TabCount is the number of tabs labelled for workspace name.
func (e *Env) TabCount(name string) int {
	label := "ai · proj-" + name
	n := e.Restored[label]
	if _, ok := e.Agents[label]; ok {
		n++
	}
	return n
}

// Log returns the description of every commit in revset, newest first.
func (e *Env) Log(revset string) []string {
	out := e.Sh(e.Root, "jj", "log", "--no-graph", "--ignore-working-copy", "-r", revset, "-T", `description.first_line() ++ "\n"`)
	var descs []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l != "" {
			descs = append(descs, l)
		}
	}
	return descs
}

// RemoteHead is the commit the bare remote has for branch.
func (e *Env) RemoteHead(branch string) string {
	out, err := run.Exec{}.Run(run.Cmd{Dir: e.Remote, Name: "git", Args: []string{"rev-parse", "refs/heads/" + branch}})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (e *Env) Repo() *ws.Repo {
	e.t.Helper()
	r, err := ws.Open(e.Runner(), e.Store, e.Config, e.Root)
	must(e.t, err)
	return r
}

// Called lists the recorded calls to program whose arguments contain sub.
func (e *Env) Called(program, sub string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, c := range e.Calls {
		if c.Name == program && strings.Contains(c.String(), sub) {
			out = append(out, c.String())
		}
	}
	return out
}

func (e *Env) Runner() run.Runner {
	return run.Func(func(c run.Cmd) (string, error) {
		e.mu.Lock()
		e.Calls = append(e.Calls, c)
		for k := range e.Fail {
			if strings.Contains(c.String(), k) {
				e.mu.Unlock()
				return "", fmt.Errorf("%s: forced failure", c)
			}
		}
		e.mu.Unlock()
		switch c.Name {
		case "gh":
			return e.gh(c.Args)
		case "herdr":
			return e.herdr(c.Args)
		case "direnv", "devenv":
			if e.Missing[c.Name] {
				return "", fmt.Errorf("%s: %w", c, exec.ErrNotFound)
			}
			return "", nil
		case "td":
			// Tasks is proj's database; another repo's is empty.
			if c.Dir != "" && c.Dir != e.Root && !strings.HasPrefix(filepath.Base(c.Dir), "proj-") {
				return "[]", nil
			}
			return e.td(c.Args)
		}
		c.Show = false
		out, err := run.Exec{}.Run(c)
		if err == nil && c.Name == "jj" && e.Hook != nil {
			e.Hook(c)
		}
		return out, err
	})
}

func result(v any) (string, error) {
	data, err := json.Marshal(map[string]any{"result": v})
	return string(data), err
}

func (e *Env) herdr(args []string) (string, error) {
	switch strings.Join(args[:2], " ") {
	case "tab list":
		var tabs []map[string]string
		for label := range e.Agents {
			tabs = append(tabs, map[string]string{"label": label, "tab_id": "t:" + label})
		}
		for label, n := range e.Restored {
			for i := range n {
				tabs = append(tabs, map[string]string{"label": label, "tab_id": fmt.Sprintf("r%d:%s", i, label)})
			}
		}
		return result(map[string]any{"tabs": tabs})
	case "agent list":
		var agents []map[string]string
		for label, status := range e.Agents {
			if status == "" {
				continue
			}
			agents = append(agents, map[string]string{"tab_id": "t:" + label, "pane_id": "p:" + label, "agent": "claude", "agent_status": status})
		}
		return result(map[string]any{"agents": agents})
	case "tab create":
		label := args[slices.Index(args, "--label")+1]
		e.Agents[label] = "idle"
		if e.LateAgents {
			e.Agents[label] = ""
		}
		return result(map[string]any{"root_pane": map[string]string{"pane_id": "p:" + label}})
	case "workspace list":
		var list []map[string]any
		for label, id := range e.HerdrWorkspaces {
			list = append(list, map[string]any{"workspace_id": id, "label": label, "focused": false})
		}
		return result(map[string]any{"workspaces": list})
	case "workspace create":
		label := args[slices.Index(args, "--label")+1]
		if e.HerdrWorkspaces == nil {
			e.HerdrWorkspaces = map[string]string{}
		}
		id := "w:" + label
		e.HerdrWorkspaces[label] = id
		e.Agents[id+":root"] = ""
		return result(map[string]any{"tab": map[string]string{"tab_id": "t:" + id + ":root"}, "root_pane": map[string]string{"pane_id": "p:" + id + ":root"}})
	case "tab rename":
		from := strings.TrimPrefix(args[2], "t:")
		delete(e.Agents, from)
		e.Agents[args[3]] = "idle"
		if e.LateAgents {
			e.Agents[args[3]] = ""
		}
	case "tab close":
		if label, ok := strings.CutPrefix(args[2], "t:"); ok {
			delete(e.Agents, label)
		} else if _, label, ok := strings.Cut(args[2], ":"); ok && e.Restored[label] > 0 {
			e.Restored[label]--
		}
	case "agent prompt":
		if !slices.Contains(args, "--wait") {
			return "", fmt.Errorf("fake herdr: agent prompt without --wait can be silently dropped")
		}
		e.Agents[strings.TrimPrefix(args[2], "p:")] = "working"
	}
	return result(map[string]any{})
}

func (e *Env) gh(args []string) (string, error) {
	switch {
	case args[0] == "auth" && args[1] == "token":
		return "tok-" + args[len(args)-1] + "\n", nil
	case args[0] == "pr" && args[1] == "list":
		branch := args[3]
		var out []map[string]any
		for _, pr := range e.PRs {
			if pr.Branch == branch {
				out = append(out, map[string]any{"number": pr.Number, "url": url(pr.Number), "state": pr.State, "headRefOid": pr.Head})
			}
		}
		data, err := json.Marshal(out)
		if out == nil {
			data = []byte("[]")
		}
		return string(data), err
	case args[0] == "pr" && args[1] == "create":
		n := len(e.PRs) + 1
		title := ""
		if i := slices.Index(args, "--title"); i >= 0 {
			title = args[i+1]
		}
		e.PRs[n] = &FakePR{Number: n, Branch: args[3], State: "OPEN", Head: e.RemoteHead(args[3]), Title: title}
		return "Creating pull request\n" + url(n) + "\n", nil
	case args[0] == "pr" && args[1] == "view":
		n, _ := strconv.Atoi(args[2])
		pr := e.PRs[n]
		if pr == nil {
			return "", fmt.Errorf("no PR %d", n)
		}
		data, err := json.Marshal(map[string]any{
			"number": pr.Number, "url": url(pr.Number), "state": pr.State, "headRefOid": pr.Head,
			"mergeable": mergeable(pr.Mergeable),
			"reviews":   nonNil(pr.Reviews), "comments": nonNil(pr.Comments), "statusCheckRollup": nonNil(pr.Checks),
		})
		return string(data), err
	case args[0] == "api":
		path := args[len(args)-1]
		parts := strings.Split(path, "/")
		n, _ := strconv.Atoi(parts[len(parts)-2])
		pr := e.PRs[n]
		if pr == nil {
			return "", fmt.Errorf("no PR %d", n)
		}
		data, err := json.Marshal([]any{nonNil(pr.Inline)})
		return string(data), err
	}
	return "", fmt.Errorf("fake gh: unhandled %v", args)
}

func nonNil(v []map[string]any) []map[string]any {
	if v == nil {
		return []map[string]any{}
	}
	return v
}

func url(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", n) }

func (e *Env) td(args []string) (string, error) {
	var out any
	switch args[0] {
	case "show":
		for _, t := range e.Tasks {
			if t.ID == args[1] {
				out = t
			}
		}
		if out == nil {
			return `{"error":{"code":"not_found","message":"issue not found: ` + args[1] + `"}}`, fmt.Errorf("exit status 1")
		}
	case "list":
		tasks := []td.Task{}
		for _, t := range e.Tasks {
			if i := slices.Index(args, "--labels"); i >= 0 && !slices.Contains(t.Labels, args[i+1]) {
				continue
			}
			if i := slices.Index(args, "--status"); i >= 0 && t.Status != args[i+1] {
				continue
			}
			tasks = append(tasks, t)
		}
		out = tasks
	case "block":
		for i := range e.Tasks {
			if e.Tasks[i].ID == args[1] {
				e.Tasks[i].Status = "blocked"
				out = map[string]any{"action": "blocked", "id": args[1]}
			}
		}
		if out == nil {
			return `{"error":{"code":"not_found","message":"issue not found: ` + args[1] + `"}}`, fmt.Errorf("exit status 1")
		}
	case "update":
		for i := range e.Tasks {
			if e.Tasks[i].ID == args[1] {
				e.Tasks[i].UpdatedAt = time.Now().Format(time.RFC3339Nano)
				for j, a := range args {
					switch a {
					case "--add-label":
						e.Tasks[i].Labels = append(e.Tasks[i].Labels, args[j+1])
					case "--remove-label":
						e.Tasks[i].Labels = slices.DeleteFunc(e.Tasks[i].Labels, func(l string) bool { return l == args[j+1] })
					}
				}
				return "", nil
			}
		}
		return "", fmt.Errorf("fake td: no task %s", args[1])
	case "approve":
		for _, id := range args[1:] {
			if strings.HasPrefix(id, "-") {
				break
			}
			i := slices.IndexFunc(e.Tasks, func(t td.Task) bool { return t.ID == id })
			if i < 0 {
				return "", fmt.Errorf("fake td: no task %s", id)
			}
			e.Tasks[i].Status = "closed"
		}
		return "", nil
	case "unblock", "unstart":
		for i := range e.Tasks {
			if e.Tasks[i].ID == args[1] {
				e.Tasks[i].Status = "open"
				return "", nil
			}
		}
		return "", fmt.Errorf("fake td: no task %s", args[1])
	case "comment":
		if e.Comments == nil {
			e.Comments = map[string][]td.Comment{}
		}
		e.Comments[args[1]] = append(e.Comments[args[1]], td.Comment{Text: args[2], CreatedAt: time.Now().Format(time.RFC3339Nano)})
		return "", nil
	case "reject":
		for i := range e.Tasks {
			if e.Tasks[i].ID == args[1] {
				e.Tasks[i].Status = "open"
				e.Tasks[i].Logs = append(e.Tasks[i].Logs, td.Log{Message: "Rejected: " + args[slices.Index(args, "--reason")+1], Timestamp: time.Now().Format(time.RFC3339Nano)})
				return "", nil
			}
		}
		return "", fmt.Errorf("fake td: no task %s", args[1])
	case "comments":
		comments := e.Comments[args[1]]
		if comments == nil {
			comments = []td.Comment{}
		}
		out = comments
	case "dep":
		deps := e.Deps[args[1]]
		if deps == nil {
			deps = []string{}
		}
		out = map[string]any{"dependencies": deps}
	case "in-review":
		tasks := []td.Task{}
		for _, t := range e.Tasks {
			if t.Status == "in_review" {
				tasks = append(tasks, t)
			}
		}
		out = tasks
	default:
		return "", fmt.Errorf("fake td: unhandled %v", args)
	}
	data, err := json.Marshal(out)
	return string(data), err
}

func mergeable(m string) string {
	if m == "" {
		return "MERGEABLE"
	}
	return m
}
