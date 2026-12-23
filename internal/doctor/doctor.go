// Package doctor lists the tasks, workspaces and configuration in a repo that
// need the user's attention, after the context it resolved. It only reads,
// and judges each problem with the same functions pickup, remit run and
// watchd act on, so it reports what they would trip over.
package doctor

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/pickup"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/status"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/watchd"
	"github.com/Buttars/kybern/internal/ws"
)

const (
	KindForgeAccount    = "forge-account"
	KindPRNoSession     = "pr-no-session"
	KindNotLanded       = "not-landed"
	KindStale           = "stale"
	KindNoWorkspace     = "no-workspace"
	KindHarnessSettings = "harness-settings"
	KindOldConfig       = "old-config"
	KindUnspecified     = "unspecified"
	KindAgent           = "agent"
	KindUnknownRepo     = "unknown-repo"
	KindBookmarkGone    = "bookmark-gone"
	KindNoAgent         = "no-agent"
	KindMissingDep      = "missing-dep"
	KindSplitDeps       = "split-deps"
	KindCorruptRecord   = "corrupt-record"
	KindDevShell        = "dev-shell"
	KindWatchd          = "watchd"
)

// Finding is one problem. Fix is a command to run when the fix is mechanical,
// otherwise the decision to make.
type Finding struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
	Info    bool   `json:"info,omitempty"`
}

type Env struct {
	R       run.Runner
	Repo    *ws.Repo
	Tasks   td.TD
	Version string
}

func Problems(fs []Finding) int {
	n := 0
	for _, f := range fs {
		if !f.Info {
			n++
		}
	}
	return n
}

// Context is what doctor resolved before checking: the repo, the adapter
// serving each seam, the forge account the repo is handled as (status.Unknown
// when it can't be resolved) and Remit's version.
type Context struct {
	Repo     string   `json:"repo"`
	Adapters Adapters `json:"adapters"`
	Account  string   `json:"account"`
	Version  string   `json:"version"`
}

type Adapters struct {
	Tasks       string   `json:"tasks"`
	Multiplexer string   `json:"multiplexer"`
	Forge       string   `json:"forge"`
	Harness     string   `json:"harness"`
	Environment []string `json:"environment"`
}

type Report struct {
	Context  Context   `json:"context"`
	Findings []Finding `json:"findings"`
}

// Check resolves the context, then runs every check: configuration first,
// then state, then workspaces by name, then tasks by ID.
func Check(e Env) (Report, error) {
	github, login, ghErr := status.GitHub(e.Repo)
	s := e.Repo.Settings
	rep := Report{Context: Context{
		Repo: e.Repo.Name,
		Adapters: Adapters{Tasks: "td", Multiplexer: "herdr", Forge: "github", Harness: s.Harness,
			Environment: s.Environment},
		Account: login,
		Version: e.Version,
	}, Findings: []Finding{}}
	if login == "" {
		rep.Context.Account = status.Unknown
	}
	out := configFindings(e)
	if f := accountFinding(login, ghErr); f != nil {
		out = append(out, *f)
	}
	if !watchd.Up(e.Repo.Store) {
		out = append(out, Finding{Kind: KindWatchd, Subject: "watchd", Message: "is not running, so approved work doesn't land and queued messages aren't delivered", Fix: watchd.Start})
	}
	bad, err := e.Repo.Store.Corrupt()
	if err != nil {
		return rep, err
	}
	for _, p := range bad {
		out = append(out, Finding{Kind: KindCorruptRecord, Subject: p, Message: "does not parse, so ai-ws skips it and whatever it records is not acted on",
			Fix: "repair it, or delete it to drop what it records: rm " + p})
	}
	shells, err := devShellFindings(e)
	if err != nil {
		return rep, err
	}
	out = append(out, shells...)
	workspaces, err := workspaceFindings(e, github)
	if err != nil {
		return rep, err
	}
	out = append(out, workspaces...)
	tasks, err := taskFindings(e)
	rep.Findings = append(append(rep.Findings, out...), tasks...)
	return rep, err
}

func accountFinding(login string, err error) *Finding {
	switch {
	case err == nil:
		return nil
	case login == "":
		return &Finding{Kind: KindForgeAccount, Subject: "forge account",
			Message: "can't tell which GitHub account this repo is handled as, so Remit can't read, open or follow its PRs",
			Fix:     "remit config set adapter.github.login LOGIN, with --repo NAME for this repo only"}
	}
	return &Finding{Kind: KindForgeAccount, Subject: "forge account " + login,
		Message: "gh has no token for " + login + ", so Remit can't read, open or follow this repo's PRs",
		Fix:     "gh auth login, as " + login}
}

// workspaceFindings judges each Remit workspace by its row in remit status.
// A finding that needs a column status couldn't read is not guessed at.
func workspaceFindings(e Env, github *gh.GH) ([]Finding, error) {
	rows, err := status.Collect(e.Repo, e.Tasks, github)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b status.Row) int { return strings.Compare(a.Bookmark, b.Bookmark) })
	var out []Finding
	for _, r := range rows {
		w := r.Workspace
		if w == nil {
			continue
		}
		name := r.Bookmark
		add := func(kind, msg, fix string) {
			out = append(out, Finding{Kind: kind, Subject: name, Message: msg, Fix: fix})
		}
		merged := w.PR != nil && w.PR.State == "MERGED"
		if w.PR != nil && w.PR.State == "OPEN" && !r.HasAgent() && r.Agent != status.Unknown {
			n := fmt.Sprint(w.PR.Number)
			add(KindPRNoSession, "PR #"+n+" is open but no session is in its tab, so its review comments and checks reach no one",
				"your decision: follow PR #"+n+" yourself (gh pr view "+n+"), or close it and run remit done "+name)
		}
		closed := len(r.Tasks) > 0 && !slices.ContainsFunc(r.Tasks, func(t td.Task) bool { return t.Status != "closed" })
		if closed && w.Head && !w.OnTrunk && !merged && !w.Landed {
			add(KindNotLanded, "its tasks are all closed but it has not landed", "remit land "+name)
		}
		var why string
		switch {
		case !w.Head:
			why = "its bookmark is gone"
		case w.OnTrunk:
			why = "its bookmark is on trunk"
		case merged:
			why = "its PR merged"
		case len(r.Tasks) == 0 && r.Agent == status.NoTab:
			why = "no task names it and it has no tab"
		}
		if why != "" {
			add(KindStale, "is stale: "+why+", so the workspace is left over", "remit done "+name)
		}
	}
	return out, nil
}

// devShellFindings reports each Remit workspace whose dev shell files differ
// from trunk(), which Remit doesn't allow. It can't tell whether the user has
// since allowed one.
func devShellFindings(e Env) ([]Finding, error) {
	names, err := e.Repo.JJ.WorkspaceNames()
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var out []Finding
	for _, name := range names {
		if info, err := os.Stat(e.Repo.Dir(name)); name == "default" || err != nil || !info.IsDir() {
			continue
		}
		held, err := e.Repo.DevShellHeld(name)
		if err != nil {
			return nil, err
		}
		if held == nil {
			continue
		}
		files := strings.Join(held.Files, ", ")
		out = append(out, Finding{Kind: KindDevShell, Subject: name,
			Message: files + " differ from trunk(), so Remit didn't allow its dev shell; the session works without it",
			Fix:     "your decision: read " + files + " in " + e.Repo.Dir(name) + ", then allow it: " + strings.Join(held.Allow, "; ")})
	}
	return out, nil
}

func configFindings(e Env) []Finding {
	var out []Finding
	cfg := e.Repo.Config
	for _, p := range cfg.Check() {
		out = append(out, Finding{Kind: p.Kind, Subject: p.Subject, Message: p.Message, Fix: p.Fix, Info: p.Info})
	}
	h := e.Repo.Settings.Harness
	by := cfg.AgentHarnesses()
	for _, name := range slices.Sorted(maps.Keys(by)) {
		if !slices.Contains(by[name], h) {
			out = append(out, Finding{Kind: KindHarnessSettings, Subject: "agent " + name,
				Message: "has settings for " + strings.Join(by[name], ", ") + " but not " + h + ", so tasks labelled agent:" + name + " are refused under it",
				Fix:     "add adapter." + h + ".agents." + name + " to " + cfg.Dir.Path(config.ConfigFile) + ", or run its tasks under a harness it has settings for"})
		}
	}
	old, err := oldConfigFindings(e)
	if err != nil {
		out = append(out, Finding{Kind: KindOldConfig, Subject: "ai-ws.* jj keys", Message: "can't be read: " + err.Error(),
			Fix: "check them by hand: jj config list ai-ws"})
	}
	return append(out, old...)
}

var oldKeys = map[string]string{
	"ai-ws.land":            "land",
	"ai-ws.pickup":          "pickup",
	"ai-ws.max-agents":      "max-sessions",
	"ai-ws.herdr-workspace": "adapter.herdr.workspace",
	"ai-ws.github-login":    "adapter.github.login",
}

var tdHooks = map[string]string{
	"TD_SEND_COMMAND":   "remit run --no-focus",
	"TD_REVIEW_COMMAND": "remit diff",
	"TD_GO_COMMAND":     "remit session go",
	"TD_CLOSE_HOOK":     "remit internal hook closed",
}

func oldConfigFindings(e Env) ([]Finding, error) {
	var out []Finding
	unused := "no longer configures anything"
	repoFlag, register := "", ""
	for _, scope := range []string{"--user", "--repo"} {
		keys, err := e.Repo.JJ.ConfigList(scope, "ai-ws")
		if err != nil {
			return out, err
		}
		if scope == "--repo" {
			name := e.Repo.ConfigName
			if name == "" {
				name = e.Repo.Name
				register = "remit config set path " + e.Repo.Root + " --repo " + name + "; "
			}
			repoFlag = " --repo " + name
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			unset := "jj config unset " + scope + " " + k
			key, ok := oldKeys[k]
			if !ok {
				out = append(out, Finding{Kind: KindOldConfig, Subject: k + " (jj " + strings.TrimPrefix(scope, "--") + ")", Message: unused, Fix: unset})
				continue
			}
			value := keys[k]
			set := "remit config set " + key + " " + quoteArg(value)
			switch {
			case scope == "--repo" && key == "pickup" && value == "true":
				set = "remit pickup on"
			case scope == "--repo" && key == "pickup":
				set = "remit pickup off"
			case scope == "--repo":
				set = register + set + repoFlag
			}
			out = append(out, Finding{Kind: KindOldConfig, Subject: k + " (jj " + strings.TrimPrefix(scope, "--") + ")",
				Message: unused + "; its setting is " + key,
				Fix:     set + "; then " + unset})
		}
	}
	if old := oldConfigJSON(); old != "" {
		if _, err := os.Stat(old); err == nil {
			out = append(out, Finding{Kind: KindOldConfig, Subject: old, Message: unused + "; its agents are adapter.HARNESS.agents.AGENT settings",
				Fix: "write them into " + e.Repo.Config.Dir.Path(config.ConfigFile) + " (remit help config), then delete it, and nix-config's ai.ws.agents that writes it"})
		}
	}
	if v := os.Getenv("HERDR_AGENT"); v != "" {
		out = append(out, Finding{Kind: KindOldConfig, Subject: "$HERDR_AGENT", Message: unused + "; the harness is adapters.harness",
			Fix: "remit config set adapters.harness " + quoteArg(filepath.Base(strings.Fields(v + " x")[0])) + "; then remove HERDR_AGENT from your environment"})
	}
	for env, key := range map[string]string{"AI_WS_CHECK_INTERVAL": "watchd.check-interval", "AI_WS_WATCH_INTERVAL": "watchd.poll-interval"} {
		if v := os.Getenv(env); v != "" {
			out = append(out, Finding{Kind: KindOldConfig, Subject: "$" + env, Message: unused + "; its setting is " + key,
				Fix: "remit config set " + key + " " + quoteArg(v+"s") + "; then remove " + env + " from watchd's environment"})
		}
	}
	for _, env := range slices.Sorted(maps.Keys(tdHooks)) {
		f := strings.Fields(os.Getenv(env))
		if len(f) == 0 {
			continue
		}
		if bin := filepath.Base(f[0]); bin == "ai-ws" || bin == "td-review" {
			out = append(out, Finding{Kind: KindOldConfig, Subject: "$" + env, Message: "runs " + bin + ", which remit replaces",
				Fix: "set " + env + "=\"" + tdHooks[env] + "\""})
		}
	}
	slices.SortStableFunc(out, func(a, b Finding) int { return strings.Compare(a.Subject, b.Subject) })
	return out, nil
}

// oldConfigJSON is where home-manager wrote the agents before config.toml.
func oldConfigJSON() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "ai-ws", "config.json")
}

func quoteArg(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_=./:,@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func taskFindings(e Env) ([]Finding, error) {
	all, err := e.Tasks.All()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, func(a, b td.Task) int { return strings.Compare(a.ID, b.ID) })
	byID := pickup.ByID(all)
	known := e.Repo.Settings.Known()
	var out []Finding
	for _, t := range all {
		if t.Status == "closed" {
			continue
		}
		add := func(kind, msg, fix string) {
			out = append(out, Finding{Kind: kind, Subject: t.ID, Message: msg, Fix: fix})
		}
		agent := pickup.AgentMissing(t, known)
		notAgent := func(s string) bool { return s == agent }
		switch {
		case t.Type == "epic":
			if m := slices.DeleteFunc(pickup.EpicMissing(t, known), notAgent); len(m) > 0 {
				add(KindUnspecified, "is missing its "+strings.Join(m, " and ")+"; the epic will not be validated",
					"write them: td update "+t.ID+" --description … --acceptance …")
			}
		case t.Status == "open":
			if m := slices.DeleteFunc(pickup.Missing(t, known), notAgent); len(m) > 0 {
				add(KindUnspecified, "is missing its "+strings.Join(m, " and ")+"; no agent will start it",
					"write them: td update "+t.ID+" --description … --acceptance …")
			}
		}
		if agent != "" && len(e.Repo.Config.Errs) == 0 {
			name, labels := pickup.Agent(t)
			fix := "label it with the agent it should run in: td update " + t.ID + " --remove-label agent:" + name + " --add-label agent:…"
			if len(labels) > 1 {
				fix = "keep one of agent:" + strings.Join(labels, ", agent:") + ": td update " + t.ID + " --remove-label agent:…"
			}
			add(KindAgent, "needs "+agent, fix)
		}
		// No finding for a task without a bookmark: label. It is unmanaged,
		// worked or finished outside remit on purpose; remit status lists it.
		b := t.Label("bookmark")
		if b != "" {
			f, err := bookmarkFinding(e, t, b)
			if err != nil {
				return nil, err
			}
			if f != nil {
				out = append(out, *f)
			}
		}
		deps, err := e.Tasks.Deps(t.ID)
		if err != nil {
			return nil, err
		}
		for _, d := range pickup.MissingDeps(deps, byID) {
			add(KindMissingDep, "depends on "+d+", which does not exist; it can't start until that is met",
				"td dep rm "+t.ID+" "+d)
		}
		if t.Status == "open" && t.Type != "epic" && b == "" && len(deps) > 0 {
			_, skip, err := watchd.StackBase(e.Repo, deps, byID)
			if err != nil {
				return nil, err
			}
			if skip == watchd.SplitDeps {
				add(KindSplitDeps, skip+", so watchd will not pick it up",
					"choose the bookmark it builds on (remit run "+t.ID+" --on …), or land one dependency first")
			}
		}
	}
	return out, nil
}

// bookmarkFinding checks t's bookmark b in the repo that holds it.
func bookmarkFinding(e Env, t td.Task, b string) (*Finding, error) {
	target, err := watchd.BookmarkRepo(e.R, e.Repo.Store, e.Repo, t)
	if err != nil {
		return nil, err
	}
	if target == nil {
		r := t.Label("repo")
		return &Finding{Kind: KindUnknownRepo, Subject: t.ID, Message: "repo:" + r + " names a repo Remit has not registered, so watchd can't reach its bookmark " + b,
			Fix: "run remit pickup on in " + r + " to register it, or correct the label: td update " + t.ID + " --remove-label repo:" + r}, nil
	}
	exists, err := target.JJ.Has(jj.Bookmark(b))
	if err != nil {
		return nil, err
	}
	in := ""
	if target != e.Repo {
		in = " in " + target.Name
	}
	if !exists {
		if t.Status == "in_review" {
			return &Finding{Kind: KindBookmarkGone, Subject: t.ID, Message: "is in review but its bookmark " + b + in + " is gone",
				Fix: "recover the bookmark (jj op log), or reject it to redo the work: td reject " + t.ID}, nil
		}
		return &Finding{Kind: KindBookmarkGone, Subject: t.ID, Message: "its bookmark " + b + in + " is gone, so its agent can't be restarted",
			Fix: "td update " + t.ID + " --remove-label bookmark:" + b}, nil
	}
	if t.Status == "open" && watchd.Launching(t) {
		return nil, nil
	}
	fix := "remit run " + t.ID
	if target != e.Repo {
		fix = "cd " + target.Root + " && " + fix
	}
	working := t.Status == "open" || t.Status == "in_progress" || t.Status == "blocked"
	if info, err := os.Stat(target.Dir(b)); err != nil || !info.IsDir() {
		switch {
		case working:
			return &Finding{Kind: KindNoWorkspace, Subject: t.ID, Message: "is " + t.Status + " on bookmark " + b + in + ", which has no workspace, so no session can work it", Fix: fix}, nil
		case t.Status == "in_review":
			return &Finding{Kind: KindNoWorkspace, Subject: t.ID, Message: "is in review on bookmark " + b + in + ", which has no workspace, so a rejection would reach no session",
				Fix: "your decision: approve it to land the bookmark, or reject it and restart it: td reject " + t.ID + ", then " + fix}, nil
		}
		return nil, nil
	}
	if !working {
		return nil, nil
	}
	alive, err := target.AgentAlive(b)
	if err != nil || alive {
		return nil, err
	}
	return &Finding{Kind: KindNoAgent, Subject: t.ID, Message: "is " + t.Status + " on bookmark " + b + in + " but no agent is working it", Fix: fix}, nil
}

// Print writes the context, then one finding per block: subject and message,
// then the fix.
func Print(w io.Writer, rep Report) error {
	c, a := rep.Context, rep.Context.Adapters
	if _, err := fmt.Fprintf(w, "repo: %s\nadapters: tasks %s, multiplexer %s, forge %s, harness %s, environment %s\naccount: %s\nversion: %s\n\n",
		c.Repo, a.Tasks, a.Multiplexer, a.Forge, a.Harness, strings.Join(a.Environment, " and "), c.Account, c.Version); err != nil {
		return err
	}
	if len(rep.Findings) == 0 {
		_, err := fmt.Fprintln(w, "no findings")
		return err
	}
	for _, f := range rep.Findings {
		if _, err := fmt.Fprintf(w, "%s: %s\n  fix: %s\n", f.Subject, f.Message, f.Fix); err != nil {
			return err
		}
	}
	return nil
}
