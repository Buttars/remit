// Package config reads Remit's settings (docs/design/config.md).
package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	// ConfigFile is only read: Nix may render it as a read-only store symlink.
	ConfigFile = "config.toml"
	LocalFile  = "local.toml"
)

var files = []string{ConfigFile, LocalFile}

type Dir string

func DefaultDir() Dir {
	if d := os.Getenv("REMIT_CONFIG_DIR"); d != "" {
		return Dir(d)
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return Dir(filepath.Join(base, "remit"))
}

func (d Dir) resolve() Dir {
	if d == "" {
		return DefaultDir()
	}
	return d
}

func (d Dir) Path(file string) string { return filepath.Join(string(d.resolve()), file) }

type ParseError struct {
	Path string
	Line int
	Err  error
}

func (e *ParseError) Error() string {
	msg := e.Err.Error()
	var pe toml.ParseError
	if errors.As(e.Err, &pe) {
		msg = pe.Message
	}
	if e.Line > 0 {
		return fmt.Sprintf("%s doesn't parse: line %d: %s", e.Path, e.Line, msg)
	}
	return fmt.Sprintf("%s doesn't parse: %s", e.Path, msg)
}

func (e *ParseError) Unwrap() error { return e.Err }

type Config struct {
	Dir      Dir
	global   [2]map[string]any
	repos    [2]map[string]map[string]any
	notTable [2][]string
	Errs     []*ParseError
}

func Load(d Dir) (*Config, error) {
	c := &Config{Dir: d.resolve()}
	for i, name := range files {
		c.global[i] = map[string]any{}
		c.repos[i] = map[string]map[string]any{}
		raw, err := readFile(c.Dir.Path(name))
		if err != nil {
			c.Errs = append(c.Errs, err)
			continue
		}
		for k, v := range raw {
			if k != "repos" {
				flatten(c.global[i], k, v, false)
				continue
			}
			repos, ok := v.(map[string]any)
			if !ok {
				c.notTable[i] = append(c.notTable[i], "repos")
				continue
			}
			for name, r := range repos {
				entry, ok := r.(map[string]any)
				if !ok {
					c.notTable[i] = append(c.notTable[i], "repos."+name)
					continue
				}
				c.repos[i][name] = map[string]any{}
				for k, v := range entry {
					flatten(c.repos[i][name], k, v, true)
				}
			}
		}
	}
	if len(c.Errs) > 0 {
		return c, c.Errs[0]
	}
	return c, nil
}

func readFile(path string) (map[string]any, *ParseError) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, &ParseError{Path: path, Err: err}
	}
	raw := map[string]any{}
	if _, err := toml.Decode(string(data), &raw); err != nil {
		pe := &ParseError{Path: path, Err: err}
		var tpe toml.ParseError
		if errors.As(err, &tpe) {
			pe.Line = tpe.Position.Line
		}
		return nil, pe
	}
	return raw, nil
}

// flatten keeps an empty table only where the schema has one: its presence
// configures an agent.
func flatten(out map[string]any, key string, v any, repo bool) {
	m, ok := v.(map[string]any)
	if !ok {
		out[key] = v
		return
	}
	if len(m) == 0 {
		if k := find(key); k != nil && k.Kind == Table {
			out[key] = m
		}
		return
	}
	for sub, sv := range m {
		flatten(out, key+"."+sub, sv, repo)
	}
}

const LayerDefault = "default"

func layerName(file, repo string) string {
	if repo == "" {
		return file
	}
	return file + " [repos." + repo + "]"
}

type Value struct {
	Key       string `json:"key"`
	Value     any    `json:"value"`
	Layer     string `json:"layer"`
	Overrides string `json:"overrides,omitempty"`
	Note      string `json:"note,omitempty"`
}

type layer struct {
	file   int
	repo   string
	values map[string]any
}

func (l layer) name() string { return layerName(files[l.file], l.repo) }

func (c *Config) scope(file int, repo string) map[string]any {
	if repo == "" {
		return c.global[file]
	}
	return c.repos[file][repo]
}

func (c *Config) layers(repo string) []layer {
	var out []layer
	if repo != "" {
		for i := len(files) - 1; i >= 0; i-- {
			if v, ok := c.repos[i][repo]; ok {
				out = append(out, layer{i, repo, v})
			}
		}
	}
	for i := len(files) - 1; i >= 0; i-- {
		out = append(out, layer{i, "", c.global[i]})
	}
	return out
}

// Lookup passes over a value of the wrong type or out of range, as if unset
// there, so one bad layer doesn't stop Remit: doctor reports it.
func (c *Config) Lookup(key, repo string) (v Value, ok bool) {
	k := find(key)
	if k == nil {
		return Value{Key: key}, false
	}
	v = Value{Key: key, Value: k.Default, Layer: LayerDefault, Note: k.Note}
	for _, l := range c.layers(repo) {
		if !k.at(l.repo) {
			continue
		}
		raw, set := l.values[key]
		if !set {
			continue
		}
		val, err := k.convert(raw)
		if err != nil {
			continue
		}
		v.Value, v.Layer, v.Note = val, l.name(), ""
		if files[l.file] == LocalFile {
			if _, also := c.scope(0, l.repo)[key]; also {
				v.Overrides = layerName(ConfigFile, l.repo)
			}
		}
		break
	}
	return v, true
}

func (c *Config) Effective(repo string) []Value {
	keys := map[string]bool{}
	for _, k := range schema {
		if !strings.Contains(k.Pattern, "*") && (k.Global || repo != "" && k.Repo) {
			keys[k.Pattern] = true
		}
	}
	for _, l := range c.layers(repo) {
		for key := range l.values {
			if k := find(key); k != nil && strings.Contains(k.Pattern, "*") {
				keys[key] = true
			}
		}
	}
	var out []Value
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if v, _ := c.Lookup(key, repo); v.Value != nil || v.Note != "" || v.Layer != LayerDefault {
			out = append(out, v)
		}
	}
	return out
}

func (c *Config) Repos() []string {
	names := map[string]bool{}
	for i := range files {
		for n := range c.repos[i] {
			names[n] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

func (c *Config) RepoPath(name string) string {
	v, _ := c.Lookup("path", name)
	if v.Layer == LayerDefault {
		return ""
	}
	s, _ := v.Value.(string)
	return s
}

func (c *Config) RepoFor(root string) string {
	for _, n := range c.Repos() {
		if p := c.RepoPath(n); p != "" && filepath.Clean(p) == filepath.Clean(root) {
			return n
		}
	}
	return ""
}

type Agent struct {
	Args []string
	// Agent is the agent an opencode session is created in before the TUI
	// opens it, since opencode has no flag that picks one.
	Agent string
}

type Settings struct {
	Harness        string
	Environment    []string
	Agents         map[string]Agent
	HerdrWorkspace string
	GithubLogin    string
	CheckInterval  time.Duration
	PollInterval   time.Duration
	Land           string
	Pickup         bool
	MaxSessions    int
}

func (s Settings) Known() []string { return slices.Sorted(maps.Keys(s.Agents)) }

func (c *Config) Settings(repo string) Settings {
	get := func(key string) any { v, _ := c.Lookup(key, repo); return v.Value }
	str := func(key string) string { s, _ := get(key).(string); return s }
	s := Settings{
		Harness:        str("adapters.harness"),
		Environment:    get("adapters.environment").([]string),
		HerdrWorkspace: str("adapter.herdr.workspace"),
		GithubLogin:    str("adapter.github.login"),
		CheckInterval:  get("watchd.check-interval").(time.Duration),
		PollInterval:   get("watchd.poll-interval").(time.Duration),
		Land:           str("land"),
		Pickup:         get("pickup").(bool),
		MaxSessions:    get("max-sessions").(int),
		Agents:         map[string]Agent{},
	}
	prefix := "adapter." + s.Harness + ".agents."
	for _, name := range c.agents(s.Harness) {
		a := Agent{}
		if v, ok := get(prefix + name + ".args").([]string); ok {
			a.Args = v
		}
		a.Agent = str(prefix + name + ".agent")
		s.Agents[name] = a
	}
	return s
}

func (c *Config) agents(harness string) []string {
	prefix := "adapter." + harness + ".agents."
	names := map[string]bool{}
	for i := range files {
		for key := range c.global[i] {
			rest, ok := strings.CutPrefix(key, prefix)
			if !ok || find(key) == nil {
				continue
			}
			names[strings.SplitN(rest, ".", 2)[0]] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

func (c *Config) AgentHarnesses() map[string][]string {
	out := map[string][]string{}
	for _, h := range Adapters["harness"] {
		for _, a := range c.agents(h) {
			out[a] = append(out[a], h)
		}
	}
	return out
}

func Format(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case []string:
		q := make([]string, len(v))
		for i, s := range v {
			q[i] = fmt.Sprintf("%q", s)
		}
		return "[" + strings.Join(q, ", ") + "]"
	case time.Duration:
		return formatDuration(v)
	case map[string]any:
		return "{}"
	}
	return fmt.Sprint(v)
}

func formatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
