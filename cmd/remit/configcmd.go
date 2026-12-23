package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/jj"
)

func (c *cli) configRepo(cfg *config.Config, p parsed) (string, error) {
	if name := p.get("--repo"); p.has("--repo") {
		if !slices.Contains(cfg.Repos(), name) {
			return "", fmt.Errorf("no repo is registered as %s, so it has no settings of its own\nrun: remit config show, which lists the registered repos", name)
		}
		return name, nil
	}
	dir, err := c.dir()
	if err != nil {
		return "", err
	}
	root, err := jj.JJ{R: c.runner(), Dir: dir}.WorkspaceRoot("default")
	if err != nil {
		return "", nil
	}
	return cfg.RepoFor(root), nil
}

func (c *cli) loadConfig() *config.Config {
	cfg, err := c.config()
	if err != nil {
		fmt.Fprintf(os.Stderr, "remit: %v; its settings are left out\nrun: remit doctor\n", err)
	}
	return cfg
}

func configShowCmd(c *cli, p parsed) error {
	cfg := c.loadConfig()
	repo, err := c.configRepo(cfg, p)
	if err != nil {
		return err
	}
	values := cfg.Effective(repo)
	if p.has("--json") {
		for i := range values {
			values[i].Value = jsonValue(values[i].Value)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"dir": string(cfg.Dir), "repo": repo, "repos": append([]string{}, cfg.Repos()...), "settings": append([]config.Value{}, values...)})
	}
	where := "global settings"
	if repo != "" {
		where = "settings of repos." + repo
	}
	fmt.Printf("# %s, from %s\n", where, cfg.Dir)
	for _, v := range values {
		line := v.Key + " = " + config.Format(v.Value)
		if v.Value == nil {
			line = v.Key + " unset: " + v.Note
		}
		from := v.Layer
		if v.Overrides != "" {
			from += ", overriding " + v.Overrides
		}
		fmt.Printf("%-40s # %s\n", line, from)
	}
	if repos := cfg.Repos(); repo == "" && len(repos) > 0 {
		fmt.Println("\n# registered repos (remit config show --repo NAME)")
		for _, name := range repos {
			fmt.Printf("%s  %s\n", name, cfg.RepoPath(name))
		}
	}
	return nil
}

func jsonValue(v any) any {
	if d, ok := v.(time.Duration); ok {
		return config.Format(d)
	}
	return v
}

func configGetCmd(c *cli, p parsed) error {
	cfg := c.loadConfig()
	repo, err := c.configRepo(cfg, p)
	if err != nil {
		return err
	}
	key := p.pos[0]
	if _, err := config.Resolve(key, repo); err != nil && config.Find(key) == nil {
		return err
	}
	v, _ := cfg.Lookup(key, repo)
	if v.Value == nil {
		fmt.Fprintf(os.Stderr, "remit: %s is unset: %s\n", key, v.Note)
		return nil
	}
	fmt.Println(config.Format(v.Value))
	return nil
}

func configSetCmd(c *cli, p parsed) error {
	repo, err := c.changeRepo(p)
	if err != nil {
		return err
	}
	key := p.pos[0]
	if err := config.Set(c.conf, key, p.pos[1], repo); err != nil {
		return err
	}
	return c.reportChange(key, repo)
}

func configUnsetCmd(c *cli, p parsed) error {
	repo, err := c.changeRepo(p)
	if err != nil {
		return err
	}
	key := p.pos[0]
	if err := config.Unset(c.conf, key, repo); err != nil {
		return err
	}
	return c.reportChange(key, repo)
}

func (c *cli) changeRepo(p parsed) (string, error) {
	if !p.has("--repo") {
		return "", nil
	}
	name := p.get("--repo")
	cfg := c.loadConfig()
	if p.pos[0] != "path" && cfg.RepoPath(name) == "" {
		return "", fmt.Errorf("no repo is registered as %s\nrun: remit config set path /absolute/path --repo %s, or remit pickup in the repo", name, name)
	}
	return name, nil
}

func (c *cli) reportChange(key, repo string) error {
	cfg, _ := config.Load(c.conf)
	v, _ := cfg.Lookup(key, repo)
	what := config.Format(v.Value)
	if v.Value == nil {
		what = "unset: " + v.Note
	}
	fmt.Printf("%s = %s  # %s\n", key, what, v.Layer)
	return nil
}
