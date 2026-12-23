// Package review links td tasks to workspace bookmarks through their labels:
// `bookmark:<name>`, plus `repo:<dir>` (a directory under ~/Projects) when the
// bookmark lives in another repo than the task database.
package review

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/pickup"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

type Reviewer struct {
	R        run.Runner
	Store    state.Store
	Projects string // ~/Projects
	TD       td.TD  // runs where the command was started
}

// Target is where a task's work lives.
type Target struct {
	Bookmark string
	Repo     string // repo: label, "" for the current repo
}

func (t Target) Dir(projects, cwd string) (string, error) {
	if t.Repo == "" {
		return cwd, nil
	}
	if t.Repo == "." || t.Repo == ".." || strings.ContainsAny(t.Repo, `/\`) {
		return "", fmt.Errorf("repo:%s is not a directory name under %s", t.Repo, projects)
	}
	dir := filepath.Join(projects, t.Repo)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("no repo at %s", dir)
	}
	return dir, nil
}

func targetOf(task td.Task) Target {
	return Target{Bookmark: task.Label("bookmark"), Repo: task.Label("repo")}
}

// Resolve reads WORK, a task ID or a bookmark name, as the bookmark it names.
// A value that is both is read as a task ID. A bookmark name is in another
// repo only when every task carrying it names that repo.
func (rv Reviewer) Resolve(work string) (Target, error) {
	if task, err := rv.TD.Show(work); err == nil {
		t := targetOf(task)
		if t.Bookmark == "" {
			return t, noBookmark(task)
		}
		return t, nil
	}
	on, err := rv.TD.WithLabel("bookmark:" + work)
	if err != nil {
		return Target{}, err
	}
	t := Target{Bookmark: work}
	if len(on) > 0 {
		t.Repo = on[0].Label("repo")
	}
	for _, task := range on {
		if task.Label("repo") != t.Repo {
			t.Repo = ""
			break
		}
	}
	return t, nil
}

func noBookmark(t td.Task) error {
	switch {
	case t.Status == "open":
		return fmt.Errorf("%s hasn't started, so it has no workspace; start it with remit run %s", t.ID, t.ID)
	case ws.Unmanaged(t):
		return fmt.Errorf("%s is being worked outside remit, so it has no workspace or agent tab; remit run %s moves it into one", t.ID, t.ID)
	default:
		return fmt.Errorf("%s was finished outside remit, so it has no bookmark to show", t.ID)
	}
}

// Pick lets the user choose among the bookmarks of in-review tasks.
func (rv Reviewer) Pick() (Target, error) {
	tasks, err := rv.TD.InReview()
	if err != nil {
		return Target{}, err
	}
	return pick(tasks, "in-review")
}

// PickOpen lets the user choose among the bookmarks of open tasks.
func (rv Reviewer) PickOpen() (Target, error) {
	tasks, err := rv.TD.Open()
	if err != nil {
		return Target{}, err
	}
	return pick(tasks, "open")
}

// Go focuses the agent in the target's workspace tab, or the tab when no
// agent runs there.
func (rv Reviewer) Go(dir string, t Target) error {
	repo, err := ws.Open(rv.R, rv.Store, dir)
	if err != nil {
		return err
	}
	label := repo.TabLabel(t.Bookmark)
	tab, err := repo.Herdr.TabID(label)
	if err != nil {
		return err
	}
	if tab == "" {
		return fmt.Errorf("no herdr tab %q", label)
	}
	agent, err := repo.Herdr.AgentInTab(tab)
	if err != nil {
		return err
	}
	if agent == nil {
		return repo.Herdr.FocusTab(tab)
	}
	return repo.Herdr.FocusAgent(agent.PaneID)
}

func pick(tasks []td.Task, kind string) (Target, error) {
	lines, err := bookmarkLines(tasks, kind)
	if err != nil {
		return Target{}, err
	}
	picked, err := fzf(lines, "--delimiter", "\t", "--with-nth", "1,3")
	if err != nil || len(picked) == 0 {
		return Target{}, err
	}
	return lineTarget(picked[0]), nil
}

// bookmarkLines lists "Bookmark\tRepo\tTasks" for each bookmark tasks carry.
func bookmarkLines(tasks []td.Task, kind string) ([]string, error) {
	groups := map[Target][]string{}
	for _, task := range tasks {
		if t := targetOf(task); t.Bookmark != "" {
			title := task.ID + " " + task.Title
			if ws.IsValidating(task) {
				title += " [validating]"
			}
			groups[t] = append(groups[t], title)
		}
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("no %s task has a bookmark: label", kind)
	}
	var lines []string
	for t, titles := range groups {
		lines = append(lines, t.Bookmark+"\t"+t.Repo+"\t"+strings.Join(titles, " · "))
	}
	sort.Strings(lines)
	return lines, nil
}

func lineTarget(line string) Target {
	f := strings.Split(line, "\t")
	return Target{Bookmark: f[0], Repo: f[1]}
}

// ShowDiff pipes the bookmark's own commits into diffnav. The base is the
// nearest bookmark below, so a stacked bookmark shows only its own work.
func (rv Reviewer) ShowDiff(dir string, t Target) error {
	j := jj.JJ{R: rv.R, Dir: dir}
	b := jj.Bookmark(t.Bookmark)
	if ok, _ := j.Has(b); !ok {
		return fmt.Errorf("no bookmark %s in %s", t.Bookmark, dir)
	}
	base := "fork_point(heads(::" + b + "- & (bookmarks() | root())))"
	// Commits the agent made past the bookmark land with it (ws.Advance), so
	// they belong in the diff. Without a workspace the revset fails: no extra.
	to := b
	last := jj.WorkingCopy(t.Bookmark) + "-"
	if ok, err := j.Has(b + " & ::(" + last + ")"); err == nil && ok {
		to = last
	}
	diff, err := rv.R.Run(run.Cmd{Dir: dir, Name: "jj", Args: []string{"diff", "--ignore-working-copy", "--git", "--from", base, "--to", to}})
	if err != nil {
		return err
	}
	// diffnav exits 0 on empty input, which would leave nothing on screen.
	if strings.TrimSpace(diff) == "" {
		return fmt.Errorf("bookmark %s has no changes (uncommitted work in its workspace does not show)", t.Bookmark)
	}
	nav := exec.Command("diffnav")
	nav.Stdin = strings.NewReader(diff)
	nav.Stdout, nav.Stderr = os.Stdout, os.Stderr
	return nav.Run()
}

// Approve approves the in-review tasks on each of targets, with message as
// td's reason when it is set. Without targets it approves the current
// workspace's bookmark; outside a workspace, every in-review bookmark with
// all, else those picked with fzf.
func (rv Reviewer) Approve(cwd string, targets []Target, all bool, message string) error {
	j := jj.JJ{R: rv.R, Dir: cwd}
	root, err := j.WorkspaceRoot("default")
	if err != nil {
		return err
	}
	here, err := j.WorkspaceRoot("")
	if err != nil {
		return err
	}
	repo := filepath.Base(root)
	tasks, err := rv.TD.InReview()
	if err != nil {
		return err
	}
	if len(targets) == 0 && here != root {
		targets = []Target{{Bookmark: strings.TrimPrefix(filepath.Base(here), repo+"-")}}
	}
	if len(targets) == 0 {
		lines, err := bookmarkLines(tasks, "in-review")
		if err != nil {
			return err
		}
		if !all {
			if lines, err = fzf(lines, "--multi", "--delimiter", "\t", "--with-nth", "1,3", "--prompt", "approve> "); err != nil || len(lines) == 0 {
				return err
			}
		}
		for _, l := range lines {
			targets = append(targets, lineTarget(l))
		}
	}
	var ids []string
	for _, t := range targets {
		on := approvable(tasks, t, repo)
		if len(on) == 0 {
			return fmt.Errorf("no in-review task has label bookmark:%s, so there is nothing to approve on it\nrun: remit status", t.Bookmark)
		}
		for _, id := range on {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	for _, w := range validatingWarnings(tasks, ids) {
		fmt.Fprintln(os.Stderr, w)
	}
	args := append([]string{"approve"}, ids...)
	if message != "" {
		args = append(args, "--reason", message)
	}
	_, err = rv.R.Run(run.Cmd{Dir: rv.TD.Dir, Name: "td", Args: args, Show: true})
	return err
}

// Closed is TD_CLOSE_HOOK: once every task labelled with the closed task's
// bookmark is closed, queue the bookmark for watchd to land, or drop it when
// those are all plan tasks (ws.DropPlan). It never lands: watchd is the only
// landing path. stopped reports that watchd is not running, which it has
// printed along with how to start it.
func (rv Reviewer) Closed(cwd, id string) (stopped bool, err error) {
	task, err := rv.TD.Show(id)
	if err != nil {
		return false, err
	}
	t := targetOf(task)
	if t.Bookmark == "" {
		return false, nil
	}
	tasks, err := rv.TD.WithLabel("bookmark:" + t.Bookmark)
	if err != nil {
		return false, err
	}
	var pending []string
	plans := true
	for _, other := range tasks {
		if other.Label("repo") != t.Repo {
			continue
		}
		if other.Status != "closed" {
			pending = append(pending, other.ID)
		}
		plans = plans && pickup.IsPlan(other)
	}
	if len(pending) > 0 {
		fmt.Printf("remit: %s lands once these are closed too: %s\n", t.Bookmark, strings.Join(pending, ", "))
		return false, nil
	}
	dir, err := t.Dir(rv.Projects, cwd)
	if err != nil {
		return false, err
	}
	repo, err := ws.Open(rv.R, rv.Store, dir)
	if err != nil {
		return false, err
	}
	if plans {
		return false, repo.DropPlan(t.Bookmark)
	}
	if err := rv.Store.QueueLand(repo.Root, t.Bookmark); err != nil {
		return false, err
	}
	if !rv.Store.Held("watchd") {
		fmt.Fprintf(os.Stderr, "remit: %s is queued, but watchd is not running, so it will not land until watchd starts: %s\n", t.Bookmark, StartWatchd)
		return true, nil
	}
	fmt.Printf("remit: watchd is landing %s\n", t.Bookmark)
	return false, nil
}

// StartWatchd is how to start watchd, as its user service or by hand.
const StartWatchd = "systemctl --user start ai-ws-watchd (or run remit watchd)"

// fzf returns the lines the user picked; none when they cancelled.
func fzf(lines []string, args ...string) ([]string, error) {
	cmd := exec.Command("fzf", args...)
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 1 || exit.ExitCode() == 130) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var picked []string
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if sc.Text() != "" {
			picked = append(picked, sc.Text())
		}
	}
	return picked, nil
}

// validatingWarnings warns about each of ids still validating. Approving one
// is allowed: the user may judge the work without waiting for the verdict.
func validatingWarnings(tasks []td.Task, ids []string) []string {
	var out []string
	for _, task := range tasks {
		if ws.IsValidating(task) && slices.Contains(ids, task.ID) {
			out = append(out, "remit: warning: "+task.ID+" is still validating; approving it anyway")
		}
	}
	return out
}

// approvable lists the IDs of tasks on target. A target in the current repo
// also takes tasks whose repo: label names it, repo.
func approvable(tasks []td.Task, target Target, repo string) []string {
	var ids []string
	for _, task := range tasks {
		t := targetOf(task)
		if t.Bookmark != target.Bookmark || t.Repo != target.Repo && (target.Repo != "" || t.Repo != repo) {
			continue
		}
		ids = append(ids, task.ID)
	}
	return ids
}
