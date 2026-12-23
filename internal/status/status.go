// Package status gathers, for every Remit workspace in a repo, its td tasks,
// its agent and its PR. It reports state only and only reads; doctor judges
// what is wrong with it.
package status

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/identity"
	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

// Unknown is a column status can't read.
const Unknown = "?"

// Agent column values other than herdr's own agent status.
const (
	NoTab       = "no tab"
	NoAgent     = "no agent"
	NoWorkspace = "no workspace"
	Unmanaged   = "outside remit"
)

type Row struct {
	Bookmark string
	Tasks    []td.Task
	Agent    string // agent status, NoTab, NoAgent, NoWorkspace, Unmanaged or Unknown
	PR       string // "#N STATE", "-" or Unknown
	CI       string
	// Workspace holds what doctor judges a workspace by. It is nil for a row
	// without a workspace.
	Workspace *Workspace
}

type Workspace struct {
	Head    bool // the bookmark exists
	OnTrunk bool
	Landed  bool
	PR      *gh.PR
	PRKnown bool
}

// HasAgent reports whether an agent is in the row's tab.
func (r Row) HasAgent() bool {
	return !slices.Contains([]string{NoTab, NoAgent, NoWorkspace, Unmanaged, Unknown, "-"}, r.Agent)
}

// Collect builds one row per Remit workspace, then one per bookmark: label
// with an unfinished task and no workspace, then one, bookmark "-", for the
// unmanaged tasks. github is nil when the repo's account can't be resolved.
// A source that can't be read (herdr not running, GitHub unreachable) shows
// as Unknown rather than failing the command.
func Collect(repo *ws.Repo, tasks td.TD, github *gh.GH) ([]Row, error) {
	names, err := repo.JJ.WorkspaceNames()
	if err != nil {
		return nil, err
	}
	all, err := tasks.All()
	if err != nil {
		return nil, err
	}
	byBookmark := map[string][]td.Task{}
	var bookmarks []string
	var unmanaged []td.Task
	for _, t := range all {
		if ws.Unmanaged(t) {
			unmanaged = append(unmanaged, t)
			continue
		}
		b := t.Label("bookmark")
		if r := t.Label("repo"); b == "" || r != "" && r != repo.Name {
			continue
		}
		if byBookmark[b] == nil {
			bookmarks = append(bookmarks, b)
		}
		byBookmark[b] = append(byBookmark[b], t)
	}
	agents := readAgents(repo)

	validations, err := repo.Store.Validations(repo.Root)
	if err != nil {
		return nil, err
	}
	// A validate workspace belongs to its task's row, which shows validating.
	validating := map[string]bool{}
	for _, v := range validations {
		if !v.Cleared {
			validating[v.Name] = true
		}
	}

	var rows []Row
	seen := map[string]bool{}
	for _, name := range names {
		if name == "default" || validating[name] {
			continue
		}
		if info, err := os.Stat(repo.Dir(name)); err != nil || !info.IsDir() {
			continue // not made by Remit
		}
		seen[name] = true
		rows = append(rows, workspaceRow(repo, name, byBookmark[name], agents, github))
	}
	for _, b := range bookmarks {
		if seen[b] || !slices.ContainsFunc(byBookmark[b], func(t td.Task) bool { return t.Status != "closed" }) {
			continue
		}
		rows = append(rows, Row{Bookmark: b, Tasks: byBookmark[b], Agent: NoWorkspace, PR: "-", CI: "-"})
	}
	if len(unmanaged) > 0 {
		rows = append(rows, Row{Bookmark: "-", Tasks: unmanaged, Agent: Unmanaged, PR: "-", CI: "-"})
	}
	return rows, nil
}

func workspaceRow(repo *ws.Repo, name string, tasks []td.Task, agents func(string) string, github *gh.GH) Row {
	row := Row{Bookmark: name, Tasks: tasks, Agent: agents(repo.TabLabel(name)), PR: "-", CI: "-"}
	w := &Workspace{PRKnown: true}
	row.Workspace = w
	b := jj.Bookmark(name)
	head, _ := repo.JJ.Revs(b)
	w.Head = len(head) > 0
	if w.Head {
		w.OnTrunk, _ = repo.JJ.Has(b + " & ::trunk()")
	}
	w.Landed = repo.Store.Landed(repo.Root, name)

	if github == nil {
		w.PRKnown = false
	} else if rec, err := repo.Store.LoadPR(repo.Root, name); err != nil {
		w.PRKnown = false
	} else if rec != nil {
		w.PR, err = github.View(rec.Number)
		w.PRKnown = err == nil
	} else if w.Head && !w.OnTrunk {
		w.PR, err = github.PRForHead(name, head[0])
		if err == nil && w.PR != nil {
			w.PR, err = github.View(w.PR.Number)
		}
		w.PRKnown = err == nil
	}
	switch {
	case !w.PRKnown:
		w.PR = nil
		row.PR, row.CI = Unknown, Unknown
	case w.PR != nil:
		row.PR = fmt.Sprintf("#%d %s", w.PR.Number, strings.ToLower(w.PR.State))
		row.CI = w.PR.CI()
	}
	return row
}

// readAgents lists herdr's tabs and agents once and returns a lookup of the
// agent state in the tab with a given label.
func readAgents(repo *ws.Repo) func(label string) string {
	tabs, err := repo.Herdr.Tabs()
	if err != nil {
		return func(string) string { return Unknown }
	}
	agents, err := repo.Herdr.Agents()
	if err != nil {
		return func(string) string { return Unknown }
	}
	return func(label string) string {
		tab, ok := tabs[label]
		if !ok {
			return NoTab
		}
		for _, a := range agents {
			if a.TabID == tab {
				return a.Status
			}
		}
		return NoAgent
	}
}

// GitHub returns gh acting as the repo's account, and that account's login.
// gh is nil when the account or its token can't be found; login is "" when
// the account itself can't be.
func GitHub(repo *ws.Repo) (github *gh.GH, login string, err error) {
	x := identity.Resolver{R: repo.JJ.R, Store: repo.Store}
	login, err = x.Login(repo.JJ, repo.Settings.GithubLogin)
	if err != nil {
		return nil, "", err
	}
	token, err := x.Token(login)
	if err != nil {
		return nil, login, err
	}
	return &gh.GH{R: repo.JJ.R, Dir: repo.Root, Token: token}, login, nil
}

func taskStatus(t td.Task) string {
	if ws.IsValidating(t) {
		return ws.Validating
	}
	return t.Status
}

func Print(w io.Writer, rows []Row) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "BOOKMARK\tTASKS\tAGENT\tPR\tCI")
	for _, r := range rows {
		tasks := make([]string, len(r.Tasks))
		for i, t := range r.Tasks {
			tasks[i] = t.ID + " " + taskStatus(t)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Bookmark, orDash(strings.Join(tasks, ", ")), r.Agent, r.PR, r.CI)
	}
	return tw.Flush()
}

type jsonTask struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type jsonRow struct {
	Bookmark string     `json:"bookmark"`
	Tasks    []jsonTask `json:"tasks"`
	Agent    string     `json:"agent"`
	PR       string     `json:"pr"`
	CI       string     `json:"ci"`
}

// PrintJSON writes the rows as a JSON array of {bookmark, tasks: [{id,
// status}], agent, pr, ci}, with the values Print shows.
func PrintJSON(w io.Writer, rows []Row) error {
	out := make([]jsonRow, len(rows))
	for i, r := range rows {
		tasks := make([]jsonTask, len(r.Tasks))
		for j, t := range r.Tasks {
			tasks[j] = jsonTask{t.ID, taskStatus(t)}
		}
		out[i] = jsonRow{r.Bookmark, tasks, r.Agent, r.PR, r.CI}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
