package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
)

func Resolve(key, repo string) (*Key, error) {
	k := find(key)
	switch {
	case k == nil:
		return nil, fmt.Errorf("%s is not a setting Remit knows; the closest is %s\nrun: remit help config", key, Closest(key, repo != ""))
	case repo == "" && !k.Global:
		return nil, fmt.Errorf("%s is set per repo\nrun: remit config ... %s --repo NAME", key, key)
	case repo != "" && !k.Repo:
		return nil, fmt.Errorf("%s is a global setting, so a repo can't set it\nrun: the same command without --repo", key)
	}
	return k, nil
}

func Set(d Dir, key, value, repo string) error {
	k, err := Resolve(key, repo)
	if err != nil {
		return err
	}
	v, err := k.Parse(value)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return SetValue(d, key, v, repo)
}

func SetValue(d Dir, key string, v any, repo string) error {
	return edit(d, func(raw map[string]any) error {
		return put(raw, path(key, repo), v)
	})
}

func Unset(d Dir, key, repo string) error {
	if _, err := Resolve(key, repo); err != nil {
		return err
	}
	return edit(d, func(raw map[string]any) error {
		if del(raw, path(key, repo)) {
			return nil
		}
		where := "no layer sets it there"
		if c, _ := Load(d); c != nil {
			if _, ok := c.scope(0, repo)[key]; ok {
				where = "it comes from " + d.Path(ConfigFile) + ", which Remit doesn't write: change it there"
			}
		}
		return fmt.Errorf("%s is not set in %s; %s", layerKey(key, repo), d.Path(LocalFile), where)
	})
}

func layerKey(key, repo string) string {
	if repo == "" {
		return key
	}
	return "repos." + repo + "." + key
}

func path(key, repo string) []string {
	p := strings.Split(key, ".")
	if repo != "" {
		p = append([]string{"repos", repo}, p...)
	}
	return p
}

func put(m map[string]any, p []string, v any) error {
	for i, seg := range p[:len(p)-1] {
		next, ok := m[seg]
		if !ok {
			n := map[string]any{}
			m[seg], m = n, n
			continue
		}
		if m, ok = next.(map[string]any); !ok {
			return fmt.Errorf("%s is set to a value, so it can't hold %s: unset it first", strings.Join(p[:i+1], "."), strings.Join(p, "."))
		}
	}
	m[p[len(p)-1]] = v
	return nil
}

// del keeps an emptied agent table: its presence configures the agent.
func del(m map[string]any, p []string) bool {
	return delAt(m, nil, p)
}

func delAt(m map[string]any, at, p []string) bool {
	if len(p) == 1 {
		_, ok := m[p[0]]
		delete(m, p[0])
		return ok
	}
	sub, ok := m[p[0]].(map[string]any)
	at = append(at, p[0])
	if !ok || !delAt(sub, at, p[1:]) {
		return false
	}
	key := at
	if len(key) > 2 && key[0] == "repos" {
		key = key[2:]
	}
	if k := find(strings.Join(key, ".")); len(sub) == 0 && (k == nil || k.Kind != Table) {
		delete(m, p[0])
	}
	return true
}

func edit(d Dir, change func(map[string]any) error) error {
	d = d.resolve()
	if err := os.MkdirAll(string(d), 0o755); err != nil {
		return err
	}
	unlock, err := lock(d.Path(LocalFile + ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	file := d.Path(LocalFile)
	raw, perr := readFile(file)
	if perr != nil {
		return fmt.Errorf("%w; nothing was written\nrun: remit doctor", perr)
	}
	if err := change(raw); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString("# Written by remit (remit config set, remit pickup). Your settings go in config.toml.\n\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(raw); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(string(d), ".local.toml-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func lock(p string) (func(), error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func Register(d Dir, root, name string) (string, error) {
	c, err := Load(d)
	var pe *ParseError
	if err != nil && !errors.As(err, &pe) {
		return "", err
	}
	if n := c.RepoFor(root); n != "" {
		return n, nil
	}
	taken := map[string]bool{}
	for _, n := range c.Repos() {
		taken[n] = true
	}
	try := name
	for i := 2; taken[try]; i++ {
		try = fmt.Sprintf("%s-%d", name, i)
	}
	return try, SetValue(d, "path", filepath.Clean(root), try)
}
