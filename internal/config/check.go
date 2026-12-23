package config

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

const (
	ProblemParse    = "config-parse"
	ProblemUnknown  = "config-unknown"
	ProblemValue    = "config-value"
	ProblemAdapter  = "config-adapter"
	ProblemRepo     = "config-repo"
	ProblemOverride = "config-override"
)

type Problem struct {
	Kind    string
	Subject string
	Message string
	Fix     string
	Info    bool
}

func (c *Config) Check() []Problem {
	var out []Problem
	for _, e := range c.Errs {
		out = append(out, Problem{Kind: ProblemParse, Subject: e.Path, Message: strings.TrimPrefix(e.Error(), e.Path+" "),
			Fix: "correct line " + fmt.Sprint(e.Line) + " of " + e.Path + "; every command but doctor and config refuses to run until it parses"})
	}
	for i, name := range files {
		path := c.Dir.Path(name)
		for _, s := range c.notTable[i] {
			out = append(out, Problem{Kind: ProblemValue, Subject: s + " in " + path, Message: "is not a table of repos",
				Fix: c.fix(i, "write it as [repos.NAME] tables with a path", s, "")})
		}
		out = append(out, c.checkScope(i, "", c.global[i])...)
		for _, repo := range slices.Sorted(maps.Keys(c.repos[i])) {
			out = append(out, c.checkScope(i, repo, c.repos[i][repo])...)
		}
	}
	out = append(out, c.checkRepos()...)
	return append(out, c.overrides()...)
}

func (c *Config) fix(file int, what, key, repo string) string {
	if files[file] == ConfigFile {
		return what + " in " + c.Dir.Path(ConfigFile) + ", or the Nix settings that render it"
	}
	return what + ", or drop it: remit config unset " + key + repoFlag(repo)
}

func repoFlag(repo string) string {
	if repo == "" {
		return ""
	}
	return " --repo " + repo
}

func (c *Config) checkScope(file int, repo string, values map[string]any) []Problem {
	var out []Problem
	path := c.Dir.Path(files[file])
	for _, key := range slices.Sorted(maps.Keys(values)) {
		subject := layerKey(key, repo) + " in " + path
		k := find(key)
		switch {
		case k == nil:
			near := Closest(key, repo != "")
			out = append(out, Problem{Kind: ProblemUnknown, Subject: subject, Message: "is not a setting Remit knows, so nothing reads it; the closest is " + near,
				Fix: c.fix(file, "rename it to "+layerKey(near, repo), key, repo)})
			continue
		case !k.at(repo) && repo != "":
			out = append(out, Problem{Kind: ProblemUnknown, Subject: subject, Message: "is a global setting, so a repo can't set it and nothing reads it there",
				Fix: c.fix(file, "move it out of [repos."+repo+"] to the top level", key, repo)})
			continue
		case !k.at(repo):
			out = append(out, Problem{Kind: ProblemUnknown, Subject: subject, Message: "is set per repo, so nothing reads it at the top level",
				Fix: c.fix(file, "move it into a [repos.NAME] table", key, repo)})
			continue
		}
		if _, err := k.typed(values[key]); err != nil {
			out = append(out, Problem{Kind: ProblemValue, Subject: subject, Message: err.Error() + "; Remit uses the next layer's value",
				Fix: c.fix(file, "give it "+k.Kind.String(), key, repo)})
			continue
		}
		if _, err := k.convert(values[key]); err != nil {
			kind := ProblemValue
			if strings.HasPrefix(key, "adapters.") {
				kind = ProblemAdapter
			}
			out = append(out, Problem{Kind: kind, Subject: subject, Message: err.Error() + "; Remit uses the next layer's value",
				Fix: c.fix(file, "correct it", key, repo)})
		}
	}
	return out
}

func (c *Config) checkRepos() []Problem {
	var out []Problem
	byPath := map[string][]string{}
	for _, name := range c.Repos() {
		subject := "repos." + name
		p := c.RepoPath(name)
		if p == "" && c.pathSet(name) {
			continue
		}
		if p == "" {
			out = append(out, Problem{Kind: ProblemRepo, Subject: subject, Message: "has no path, so Remit can't find the repo",
				Fix: "set it: remit config set path /absolute/path --repo " + name})
			continue
		}
		byPath[p] = append(byPath[p], name)
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			out = append(out, Problem{Kind: ProblemRepo, Subject: subject, Message: "its path " + p + " is missing, so Remit skips it",
				Fix: "correct its path: remit config set path /absolute/path --repo " + name + ", or remove the repos." + name + " table"})
		}
	}
	for _, p := range slices.Sorted(maps.Keys(byPath)) {
		if names := byPath[p]; len(names) > 1 {
			out = append(out, Problem{Kind: ProblemRepo, Subject: "repos." + strings.Join(names, ", repos."),
				Message: "share the path " + p + ", so which one's settings apply is ambiguous",
				Fix:     "keep one of them and remove the others' tables"})
		}
	}
	return out
}

func (c *Config) pathSet(name string) bool {
	for i := range files {
		if _, ok := c.repos[i][name]["path"]; ok {
			return true
		}
	}
	return false
}

func (c *Config) overrides() []Problem {
	var out []Problem
	scopes := []string{""}
	scopes = append(scopes, slices.Sorted(maps.Keys(c.repos[1]))...)
	for _, repo := range scopes {
		local, user := c.scope(1, repo), c.scope(0, repo)
		for _, key := range slices.Sorted(maps.Keys(local)) {
			theirs, ok := user[key]
			if !ok {
				continue
			}
			out = append(out, Problem{Kind: ProblemOverride, Subject: layerKey(key, repo), Info: true,
				Message: fmt.Sprintf("local.toml's %s overrides config.toml's %s", show(local[key]), show(theirs)),
				Fix:     "to use config.toml's: remit config unset " + key + repoFlag(repo)})
		}
	}
	return out
}

func show(raw any) string {
	if k, ok := raw.([]any); ok {
		s := make([]string, len(k))
		for i, e := range k {
			s[i] = fmt.Sprintf("%q", e)
		}
		return "[" + strings.Join(s, ", ") + "]"
	}
	if s, ok := raw.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return Format(raw)
}
