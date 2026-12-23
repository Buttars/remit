package config

import (
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, d Dir, file, content string) {
	t.Helper()
	if err := os.MkdirAll(string(d), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.Path(file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T, d Dir) *Config {
	t.Helper()
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDefaultDir(t *testing.T) {
	t.Setenv("REMIT_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if got := DefaultDir(); got != "/xdg/remit" {
		t.Fatalf("DefaultDir = %s", got)
	}
	t.Setenv("REMIT_CONFIG_DIR", "/elsewhere")
	if got := DefaultDir(); got != "/elsewhere" {
		t.Fatalf("DefaultDir with REMIT_CONFIG_DIR = %s", got)
	}
	if got := Dir("").Path(LocalFile); got != "/elsewhere/local.toml" {
		t.Fatalf("zero Dir path = %s", got)
	}
}

func TestDefaults(t *testing.T) {
	c := load(t, Dir(t.TempDir()))
	want := Settings{
		Harness:       "claude",
		Environment:   []string{"direnv", "devenv"},
		Agents:        map[string]Agent{},
		CheckInterval: 30 * time.Second,
		PollInterval:  120 * time.Second,
		Land:          "pr",
		Pickup:        false,
		MaxSessions:   2,
	}
	if got := c.Settings(""); !reflect.DeepEqual(got, want) {
		t.Fatalf("Settings = %+v\nwant %+v", got, want)
	}
	for key, want := range map[string]any{
		"adapters.tasks": "td", "adapters.multiplexer": "herdr", "adapters.forge": "github",
		"adapter.herdr.workspace": nil, "adapter.github.login": nil,
	} {
		v, ok := c.Lookup(key, "")
		if !ok || v.Layer != LayerDefault || !reflect.DeepEqual(v.Value, want) {
			t.Errorf("Lookup(%s) = %+v, %v; want default %v", key, v, ok, want)
		}
		if want == nil && v.Note == "" {
			t.Errorf("Lookup(%s) has no note saying what unset means", key)
		}
	}
	if len(c.Check()) != 0 {
		t.Fatalf("Check on no files = %+v", c.Check())
	}
}

func TestPrecedence(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "max-sessions = 3\n[repos.r]\npath = \"/r\"\nmax-sessions = 5\n")
	write(t, d, LocalFile, "max-sessions = 4\n[repos.r]\nmax-sessions = 6\n")
	steps := []struct {
		value  int
		layer  string
		remove func()
	}{
		{6, "local.toml [repos.r]", func() { must(t, Unset(d, "max-sessions", "r")) }},
		{5, "config.toml [repos.r]", func() { write(t, d, ConfigFile, "max-sessions = 3\n[repos.r]\npath = \"/r\"\n") }},
		{4, "local.toml", func() { must(t, Unset(d, "max-sessions", "")) }},
		{3, "config.toml", func() { write(t, d, ConfigFile, "[repos.r]\npath = \"/r\"\n") }},
		{2, LayerDefault, nil},
	}
	for _, s := range steps {
		c := load(t, d)
		v, _ := c.Lookup("max-sessions", "r")
		if v.Value != s.value || v.Layer != s.layer || c.Settings("r").MaxSessions != s.value {
			t.Fatalf("max-sessions = %v from %s; want %d from %s", v.Value, v.Layer, s.value, s.layer)
		}
		if s.remove != nil {
			s.remove()
		}
	}
}

func TestRepoLayerOnlyForItsRepo(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "land = \"push\"\n[repos.a]\npath = \"/a\"\nland = \"pr\"\n[repos.b]\npath = \"/b\"\n")
	c := load(t, d)
	if got := c.Settings("a").Land; got != "pr" {
		t.Fatalf("a's land = %s", got)
	}
	if got := c.Settings("b").Land; got != "push" {
		t.Fatalf("b's land = %s, want the global push", got)
	}
	if got := c.Settings("").Land; got != "push" {
		t.Fatalf("global land = %s", got)
	}
	if c.RepoFor("/a/") != "a" || c.RepoFor("/b") != "b" || c.RepoFor("/c") != "" {
		t.Fatalf("RepoFor = %q %q %q", c.RepoFor("/a/"), c.RepoFor("/b"), c.RepoFor("/c"))
	}
}

func TestGlobalOnlyKeyIgnoredInRepo(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "[repos.a]\npath = \"/a\"\nwatchd.check-interval = \"5s\"\n")
	c := load(t, d)
	if got := c.Settings("a").CheckInterval; got != 30*time.Second {
		t.Fatalf("check-interval = %s, want the default: a repo can't set it", got)
	}
	if err := Set(d, "watchd.check-interval", "5s", "a"); err == nil {
		t.Fatal("Set accepted a global key per repo")
	}
}

func TestOverrideReported(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "land = \"push\"\n")
	write(t, d, LocalFile, "land = \"pr\"\n")
	c := load(t, d)
	v, _ := c.Lookup("land", "")
	if v.Value != "pr" || v.Overrides != ConfigFile {
		t.Fatalf("land = %+v, want pr overriding config.toml", v)
	}
}

func TestAgents(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, `
[adapter.claude.agents]
plan = { args = ["--permission-mode", "plan"] }
build = {}
[adapter.opencode.agents]
plan = { agent = "plan" }
`)
	c := load(t, d)
	s := c.Settings("")
	if !slices.Equal(s.Known(), []string{"build", "plan"}) || !slices.Equal(s.Agents["plan"].Args, []string{"--permission-mode", "plan"}) {
		t.Fatalf("claude agents = %+v", s.Agents)
	}
	write(t, d, LocalFile, "adapters.harness = \"opencode\"\n")
	s = load(t, d).Settings("")
	if s.Harness != "opencode" || !slices.Equal(s.Known(), []string{"plan"}) || s.Agents["plan"].Agent != "plan" {
		t.Fatalf("opencode settings = %+v", s)
	}
	if got := c.AgentHarnesses(); !reflect.DeepEqual(got, map[string][]string{"build": {"claude"}, "plan": {"claude", "opencode"}}) {
		t.Fatalf("AgentHarnesses = %v", got)
	}
}

func TestParseErrorKeepsTheOtherFile(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "land = \"push\"\nmax-sessions = = 3\n")
	write(t, d, LocalFile, "pickup = true\n")
	c, err := Load(d)
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 2 || pe.Path != d.Path(ConfigFile) {
		t.Fatalf("Load err = %v, want config.toml's line 2", err)
	}
	if s := c.Settings(""); !s.Pickup || s.Land != "pr" {
		t.Fatalf("Settings = %+v, want local.toml's pickup and no config.toml", s)
	}
}

func TestCheck(t *testing.T) {
	exists := t.TempDir()
	tests := []struct {
		name, config, local string
		kind, subject, want string
		info                bool
	}{
		{"parse error", "land =\n", "", ProblemParse, "config.toml", "line 1", false},
		{"unknown key", "max-session = 3\n", "", ProblemUnknown, "max-session in", "closest is max-sessions", false},
		{"unknown agent field", "[adapter.claude.agents]\nplan = { arg = [] }\n", "", ProblemUnknown, "adapter.claude.agents.plan.arg", "adapter.claude.agents.plan.args", false},
		{"unknown repo key", "[repos.r]\npath = \"" + exists + "\"\nlnad = \"push\"\n", "", ProblemUnknown, "repos.r.lnad", "closest is land", false},
		{"global key per repo", "[repos.r]\npath = \"" + exists + "\"\nwatchd.poll-interval = \"1s\"\n", "", ProblemUnknown, "repos.r.watchd.poll-interval", "global setting", false},
		{"repo key globally", "path = \"/x\"\n", "", ProblemUnknown, "path in", "per repo", false},
		{"wrong type", "pickup = \"yes\"\n", "", ProblemValue, "pickup in", "not true or false", false},
		{"bad duration", "watchd.check-interval = \"soon\"\n", "", ProblemValue, "watchd.check-interval", "duration", false},
		{"non-positive interval", "watchd.poll-interval = \"0s\"\n", "", ProblemValue, "watchd.poll-interval", "not positive", false},
		{"non-positive max-sessions", "", "max-sessions = 0\n", ProblemValue, "max-sessions in", "not positive", false},
		{"unknown land", "land = \"merge\"\n", "", ProblemValue, "land in", "pr, push", false},
		{"unknown adapter", "adapters.harness = \"pi\"\n", "", ProblemAdapter, "adapters.harness", "claude, opencode", false},
		{"no adapter selected", "adapters.forge = \"\"\n", "", ProblemAdapter, "adapters.forge", "selects no forge adapter", false},
		{"unknown environment adapter", "adapters.environment = [\"direnv\", \"nix\"]\n", "", ProblemAdapter, "adapters.environment", `"nix"`, false},
		{"repo without path", "[repos.r]\nland = \"push\"\n", "", ProblemRepo, "repos.r", "has no path", false},
		{"repo path missing", "[repos.r]\npath = \"/no/such/dir\"\n", "", ProblemRepo, "repos.r", "/no/such/dir is missing", false},
		{"relative repo path", "[repos.r]\npath = \"rel\"\n", "", ProblemValue, "repos.r.path", "absolute", false},
		{"two repos one path", "[repos.a]\npath = \"" + exists + "\"\n[repos.b]\npath = \"" + exists + "\"\n", "", ProblemRepo, "repos.a, repos.b", "share the path", false},
		{"repos not a table", "repos = 3\n", "", ProblemValue, "repos in", "not a table", false},
		{"local overrides config", "land = \"push\"\n", "land = \"pr\"\n", ProblemOverride, "land", `local.toml's "pr" overrides config.toml's "push"`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Dir(t.TempDir())
			if tt.config != "" {
				write(t, d, ConfigFile, tt.config)
			}
			if tt.local != "" {
				write(t, d, LocalFile, tt.local)
			}
			c, _ := Load(d)
			ps := c.Check()
			if len(ps) != 1 {
				t.Fatalf("Check = %+v, want one problem", ps)
			}
			p := ps[0]
			if p.Kind != tt.kind || !strings.Contains(p.Subject, tt.subject) || !strings.Contains(p.Message, tt.want) || p.Info != tt.info || p.Fix == "" {
				t.Fatalf("Check = %+v\nwant kind %s, subject ~%q, message ~%q, info %v", p, tt.kind, tt.subject, tt.want, tt.info)
			}
		})
	}
}

func TestCheckFixNamesTheFile(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "land = \"merge\"\n")
	write(t, d, LocalFile, "max-sessions = -1\n")
	ps := load(t, d).Check()
	if len(ps) != 2 || !strings.Contains(ps[0].Fix, d.Path(ConfigFile)) || !strings.Contains(ps[1].Fix, "remit config unset max-sessions") {
		t.Fatalf("Check = %+v", ps)
	}
}

func TestInvalidValueFallsThrough(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "max-sessions = 3\n")
	write(t, d, LocalFile, "max-sessions = \"lots\"\n")
	if got := load(t, d).Settings("").MaxSessions; got != 3 {
		t.Fatalf("MaxSessions = %d, want config.toml's 3 past local.toml's bad value", got)
	}
}

func TestSetAndUnset(t *testing.T) {
	d, root := Dir(t.TempDir()), t.TempDir()
	write(t, d, ConfigFile, "land = \"push\"\n")
	for _, s := range []struct{ key, value, repo string }{
		{"pickup", "true", ""},
		{"max-sessions", "4", ""},
		{"watchd.check-interval", "45s", ""},
		{"adapters.environment", "direnv", ""},
		{"adapter.claude.agents.plan.args", `["--permission-mode", "plan"]`, ""},
		{"adapter.claude.agents.build", "{}", ""},
		{"path", root, "r"},
		{"land", "pr", "r"},
	} {
		if err := Set(d, s.key, s.value, s.repo); err != nil {
			t.Fatalf("Set(%s, %s): %v", s.key, s.value, err)
		}
	}
	c := load(t, d)
	s := c.Settings("r")
	if !s.Pickup || s.MaxSessions != 4 || s.CheckInterval != 45*time.Second || !slices.Equal(s.Environment, []string{"direnv"}) ||
		s.Land != "pr" || !slices.Equal(s.Known(), []string{"build", "plan"}) || c.Settings("").Land != "push" {
		t.Fatalf("Settings = %+v", s)
	}
	if ps := c.Check(); len(ps) != 0 {
		t.Fatalf("Check after Set = %+v", ps)
	}
	data, _ := os.ReadFile(d.Path(ConfigFile))
	if string(data) != "land = \"push\"\n" {
		t.Fatalf("config.toml was rewritten: %q", data)
	}

	must(t, Unset(d, "adapter.claude.agents.plan.args", ""))
	if got := load(t, d).Settings(""); !slices.Equal(got.Known(), []string{"build", "plan"}) || got.Agents["plan"].Args != nil {
		t.Fatalf("agents after unsetting plan's args = %+v, want plan kept without args", got.Agents)
	}
	must(t, Unset(d, "adapter.claude.agents.plan", ""))
	if got := load(t, d).Settings("").Known(); !slices.Equal(got, []string{"build"}) {
		t.Fatalf("agents after unsetting plan = %v", got)
	}
	must(t, Unset(d, "adapter.claude.agents.build", ""))
	if got := load(t, d).Settings("").Known(); len(got) != 0 {
		t.Fatalf("agents after unsetting build = %v", got)
	}
	if err := Unset(d, "land", ""); err == nil || !strings.Contains(err.Error(), "config.toml") {
		t.Fatalf("Unset of config.toml's key = %v, want it named", err)
	}
	must(t, Unset(d, "land", "r"))
	must(t, Unset(d, "path", "r"))
	if repos := load(t, d).Repos(); len(repos) != 0 {
		t.Fatalf("an emptied repos table stays: %v", repos)
	}
}

func TestSetRefuses(t *testing.T) {
	d := Dir(t.TempDir())
	for _, s := range []struct{ key, value, repo, want string }{
		{"max-sesions", "3", "", "closest is max-sessions"},
		{"max-sessions", "0", "", "not positive"},
		{"max-sessions", "two", "", "whole number"},
		{"pickup", "yes", "", "true or false"},
		{"watchd.poll-interval", "-5s", "", "not positive"},
		{"adapters.harness", "pi", "", "claude, opencode"},
		{"land", "merge", "", "pr, push"},
		{"path", "/r", "", "per repo"},
		{"path", "rel", "r", "absolute"},
		{"adapter.claude.agents.plan.agent", "plan", "", "closest"},
	} {
		if err := Set(d, s.key, s.value, s.repo); err == nil || !strings.Contains(err.Error(), s.want) {
			t.Errorf("Set(%s, %s, %q) = %v, want %q", s.key, s.value, s.repo, err, s.want)
		}
	}
	if _, err := os.Stat(d.Path(LocalFile)); err == nil {
		t.Fatal("a refused Set wrote local.toml")
	}
}

func TestSetRefusesBrokenLocal(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, LocalFile, "pickup = \n")
	if err := Set(d, "pickup", "true", ""); err == nil || !strings.Contains(err.Error(), "remit doctor") {
		t.Fatalf("Set over a broken local.toml = %v", err)
	}
	data, _ := os.ReadFile(d.Path(LocalFile))
	if string(data) != "pickup = \n" {
		t.Fatalf("local.toml was replaced: %q", data)
	}
}

func TestRegister(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "[repos.proj]\npath = \"/a/proj\"\n")
	if n, err := Register(d, "/a/proj", "proj"); err != nil || n != "proj" {
		t.Fatalf("Register of a registered repo = %q, %v", n, err)
	}
	n, err := Register(d, "/b/proj", "proj")
	if err != nil || n != "proj-2" {
		t.Fatalf("Register of a second proj = %q, %v", n, err)
	}
	if got := load(t, d).RepoFor("/b/proj"); got != "proj-2" {
		t.Fatalf("RepoFor = %q", got)
	}
}

func TestClosest(t *testing.T) {
	for key, want := range map[string]string{
		"lnad":                         "land",
		"adapter.herdr.worksapce":      "adapter.herdr.workspace",
		"adapter.claude.agent.plan":    "adapter.claude.agents.plan",
		"watchd.check_interval":        "watchd.check-interval",
		"adapters.harnes":              "adapters.harness",
		"adapter.opencode.agents.x.ag": "adapter.opencode.agents.x.args",
	} {
		if got := Closest(key, false); got != want {
			t.Errorf("Closest(%s) = %s, want %s", key, got, want)
		}
	}
}

func TestFormat(t *testing.T) {
	for v, want := range map[any]string{
		"pr": "pr", true: "true", 2: "2", 30 * time.Second: "30s", 2 * time.Minute: "2m", 90 * time.Minute: "1h30m",
	} {
		if got := Format(v); got != want {
			t.Errorf("Format(%v) = %q, want %q", v, got, want)
		}
	}
	if got := Format([]string{"a", "b c"}); got != `["a", "b c"]` {
		t.Errorf("Format(list) = %s", got)
	}
}

func TestEffectiveListsEveryKey(t *testing.T) {
	d := Dir(t.TempDir())
	write(t, d, ConfigFile, "[adapter.claude.agents]\nplan = {}\n[repos.r]\npath = \"/r\"\n")
	var keys []string
	for _, v := range load(t, d).Effective("r") {
		keys = append(keys, v.Key)
	}
	for _, want := range []string{"adapters.harness", "adapter.claude.agents.plan", "adapter.herdr.workspace", "land", "max-sessions", "path", "pickup", "watchd.poll-interval"} {
		if !slices.Contains(keys, want) {
			t.Errorf("Effective lacks %s: %v", want, keys)
		}
	}
	for _, v := range load(t, d).Effective("") {
		if v.Key == "path" {
			t.Errorf("global Effective lists path")
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
