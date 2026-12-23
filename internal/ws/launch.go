package ws

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/herdr"
	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/pickup"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
)

// MaxName is the longest bookmark name a task launch derives from a title.
const MaxName = 30

// AgentWait is how long Launch waits for the new agent before queueing its
// opening prompt for watchd instead.
var AgentWait = 30 * time.Second

// Slug turns a task title into a bookmark name of at most MaxName characters,
// cut at a word boundary when one is in reach. It is "" when the title has no
// letters or digits.
func Slug(title string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(title) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(c)
			dash = false
		} else {
			dash = true
		}
	}
	return truncate(b.String(), MaxName)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if s[n] == '-' {
		return strings.TrimRight(s[:n], "-")
	}
	s = s[:n]
	if i := strings.LastIndexByte(s, '-'); i > 0 {
		s = s[:i]
	}
	return s
}

// Unique returns base, or base with the smallest suffix -2, -3, … that taken
// rejects, shortened so the result stays within MaxName.
func Unique(base string, taken func(string) (bool, error)) (string, error) {
	for n := 1; ; n++ {
		name := base
		if n > 1 {
			suffix := "-" + strconv.Itoa(n)
			name = truncate(base, MaxName-len(suffix)) + suffix
		}
		t, err := taken(name)
		if err != nil || !t {
			return name, err
		}
	}
}

// NewName picks the bookmark name for a task: a slug of its title (its ID when
// the title has none) that no bookmark, local or remote, workspace directory
// nor unfinished launch uses yet.
func (r *Repo) NewName(id, title string) (string, error) {
	base := Slug(title)
	if base == "" {
		base = Slug(id)
	}
	pending, err := r.Store.Launches(r.Root)
	if err != nil {
		return "", err
	}
	return Unique(base, func(name string) (bool, error) {
		if r.exists(name) || slices.ContainsFunc(pending, func(l state.Launch) bool { return l.Name == name }) {
			return true, nil
		}
		return r.JJ.BookmarkTaken(name)
	})
}

// Launch describes an agent to start on a td task.
type Launch struct {
	Task string
	// On is the bookmark to build on, for a task stacked on its parent's
	// work. Empty means trunk().
	On             string
	HerdrWorkspace string
	// Harness is the harness command ($HERDR_AGENT); Config says how it
	// starts a session in the task's agent.
	Harness string
	Config  config.Config
	Focus   bool
	// NoWait queues the opening prompt for watchd at once instead of waiting
	// up to AgentWait for the agent.
	NoWait bool
	// Force starts a task that ready would refuse.
	Force bool
	// Started, when set, runs once the agent is up, before the launch is
	// done: a launch stopped before then runs it again when finished.
	Started func(name string)
}

// OpeningPrompt is an agent's first prompt. It names the bookmark because
// the agent can't otherwise tell which one is its own, and says the bookmark
// needs no moving: landing advances it over the agent's commits (Advance).
// plans are the plan tasks task depends on: build tasks don't repeat their
// plan, so without them the agent would miss it.
func OpeningPrompt(task, bookmark string, plans []string) string {
	p := "Work " + task + ". Your bookmark is " + bookmark + ": commit with `jj describe` then `jj new`; landing moves " + bookmark + " to your last commit."
	switch len(plans) {
	case 0:
	case 1:
		p += " Its plan is the Plan: comment on " + plans[0] + " (`td comments " + plans[0] + "`)."
	default:
		p += " Its plans are the Plan: comments on " + strings.Join(plans, ", ") + " (`td comments <id>`)."
	}
	return p
}

// Plans lists the plan tasks id depends on.
func Plans(tasks td.TD, id string) ([]string, error) {
	deps, err := tasks.Deps(id)
	if err != nil || len(deps) == 0 {
		return nil, err
	}
	all, err := tasks.All()
	if err != nil {
		return nil, err
	}
	byID := pickup.ByID(all)
	var out []string
	for _, d := range deps {
		// A dependency td no longer has is no plan to read; ai-ws task
		// --force may start a task with one.
		if t, ok := byID[d]; ok && pickup.IsPlan(t) {
			out = append(out, d)
		}
	}
	return out, nil
}

// Unmanaged reports whether t was claimed through td directly: in progress or
// blocked with no bookmark: label, so no workspace, agent or landing.
func Unmanaged(t td.Task) bool {
	return t.Label("bookmark") == "" && (t.Status == "in_progress" || t.Status == "blocked")
}

// startable refuses a task that already has an agent, can't be started from
// its status, or is not specified. An unmanaged task in progress is adopted.
// Unlike ready, --force does not override it.
func startable(t td.Task, known []string) error {
	if b := t.Label("bookmark"); b != "" {
		return fmt.Errorf("%s already has agent %s; press o in td monitor or run remit session go %s to reach it", t.ID, b, t.ID)
	}
	switch t.Status {
	case "open", "in_progress":
	case "blocked":
		return fmt.Errorf("%s is blocked outside remit; answer it and unblock it (td unblock %s), then run remit run %s", t.ID, t.ID, t.ID)
	case "in_review":
		return fmt.Errorf("%s is in review; to redo it in a workspace, reject it (td reject %s), then run remit run %s", t.ID, t.ID, t.ID)
	default:
		return fmt.Errorf("%s is %s; only open tasks, or ones in progress outside remit, can be started", t.ID, t.Status)
	}
	if missing := pickup.Missing(t, known); len(missing) > 0 {
		return fmt.Errorf("%s is missing its %s; add them with td update %s", t.ID, strings.Join(missing, " and "), t.ID)
	}
	return nil
}

const forceHint = "; remit run --force starts it anyway"

// ready refuses a task an agent could make no progress on: one pickup.Blockers
// stops, or an epic none of whose open children could start.
func ready(tasks td.TD, t td.Task, now time.Time) error {
	all, err := tasks.All()
	if err != nil {
		return err
	}
	byID := pickup.ByID(all)
	blockers := func(x td.Task) ([]string, error) {
		deps, err := tasks.Deps(x.ID)
		return pickup.Blockers(x, deps, byID, now), err
	}
	why, err := blockers(t)
	if err != nil {
		return err
	}
	if len(why) > 0 {
		return fmt.Errorf("%s can't start: %s%s", t.ID, strings.Join(why, "; "), forceHint)
	}
	if t.Type != "epic" {
		return nil
	}
	var children []string
	for _, c := range all {
		if c.ParentID != t.ID || c.Status == "closed" {
			continue
		}
		why, err := blockers(c)
		if err != nil {
			return err
		}
		if b := c.Label("bookmark"); b != "" {
			why = append([]string{"has agent " + b}, why...)
		}
		if c.Status != "open" {
			why = append([]string{c.Status}, why...)
		}
		if len(why) == 0 {
			return nil
		}
		children = append(children, "\n  "+c.ID+": "+strings.Join(why, "; "))
	}
	if len(children) == 0 {
		return fmt.Errorf("epic %s has no open children%s", t.ID, forceHint)
	}
	return fmt.Errorf("none of epic %s's open children can start%s%s", t.ID, forceHint, strings.Join(children, ""))
}

// Launch opens a workspace for a td task and starts an agent there, scoped to
// the task through TD_TASK, and tells it to work the task. A task that has a
// bookmark but whose agent is gone gets a new agent on that bookmark instead.
// It returns the bookmark name. A launch stopped part way is finished.
func (r *Repo) Launch(tasks td.TD, l Launch) (string, error) {
	unlock, err := r.Store.Lock(r.launchLock(l.Task))
	if err != nil {
		return "", err
	}
	defer unlock()
	if rec, err := r.Store.LoadLaunch(r.Root, l.Task); err != nil {
		return "", err
	} else if rec != nil {
		return r.finishLaunch(tasks, *rec, l.Focus, l.NoWait, l.started)
	}
	task, err := tasks.Show(l.Task)
	if err != nil {
		return "", err
	}
	known := l.Config.Known(HarnessName(l.Harness))
	if b := task.Label("bookmark"); b != "" && task.Status != "closed" && task.Status != "in_review" {
		if alive, err := r.AgentAlive(b); err != nil || alive {
			if err == nil {
				err = startable(task, known)
			}
			return "", err
		}
		return b, r.restart(tasks, l.Config, l.Harness, task, b)
	}
	if err := startable(task, known); err != nil {
		return "", err
	}
	agent, sess, err := SessionCommand(l.Config, l.Harness, task)
	if err != nil {
		return "", err
	}
	if !l.Force {
		if err := ready(tasks, task, time.Now()); err != nil {
			return "", err
		}
	}
	adopt := task.Status == "in_progress"
	if adopt {
		if err := r.cleanMainCheckout(task.ID); err != nil {
			return "", err
		}
	}
	plans, err := Plans(tasks, task.ID)
	if err != nil {
		return "", err
	}
	base := "trunk()"
	if l.On != "" {
		base = jj.Bookmark(l.On)
		if ok, err := r.JJ.Has(base); err != nil || !ok {
			return "", fmt.Errorf("no bookmark %s to build %s on", l.On, l.Task)
		}
	}
	name, err := r.NewName(task.ID, task.Title)
	if err != nil {
		return "", err
	}
	rec := state.Launch{Repo: r.Root, Task: task.ID, Name: name, Base: base, Agent: agent, Session: sess,
		On: l.On, Prompt: OpeningPrompt(task.ID, name, plans), HerdrWorkspace: l.HerdrWorkspace,
		Adopt: adopt, AdoptFrom: task.ImplementerSession, At: time.Now().UTC()}
	if err := r.Store.SaveLaunch(rec); err != nil {
		return "", err
	}
	return r.finishLaunch(tasks, rec, l.Focus, l.NoWait, l.started)
}

func (r *Repo) launchLock(task string) string { return "launch-" + r.Name + "-" + task }

// ResumeLaunches finishes the launches that stopped part way, skipping any
// still running in another process. started runs for each once its agent is
// up.
func (r *Repo) ResumeLaunches(tasks td.TD, started func(state.Launch)) error {
	recs, err := r.Store.Launches(r.Root)
	if err != nil {
		return err
	}
	var failed []error
	for _, rec := range recs {
		unlock, ok, err := r.Store.TryLock(r.launchLock(rec.Task))
		if err != nil || !ok {
			failed = append(failed, err)
			continue
		}
		// Reread under the lock: the launch holding it may have just finished.
		if cur, err := r.Store.LoadLaunch(r.Root, rec.Task); err != nil || cur == nil {
			unlock()
			failed = append(failed, err)
			continue
		}
		_, err = r.finishLaunch(tasks, rec, false, true, func(string) { started(rec) })
		unlock()
		if err != nil {
			failed = append(failed, fmt.Errorf("launching %s: %w", rec.Task, err))
		}
	}
	return errors.Join(failed...)
}

// finishLaunch carries out rec's steps that are not done yet, so it serves a
// fresh launch and one stopped part way alike. The label goes on first, so
// nothing picks the task up a second time meanwhile. A failure before the
// bookmark exists undoes the launch and returns no name; one after it keeps
// the bookmark for a restart. Either way only a crash leaves rec behind.
func (r *Repo) finishLaunch(tasks td.TD, rec state.Launch, focus, noWait bool, started func(name string)) (string, error) {
	task, err := tasks.Show(rec.Task)
	if err != nil {
		return "", err
	}
	if task.Status == "closed" || task.Status == "in_review" {
		return "", r.Store.DeleteLaunch(r.Root, rec.Task)
	}
	name, dir := rec.Name, r.Dir(rec.Name)
	if task.Label("bookmark") != name {
		if err := tasks.AddLabel(task.ID, "bookmark:"+name); err != nil {
			return r.undoLaunch(tasks, rec, err)
		}
	}
	if !r.exists(name) {
		if err := r.JJ.WorkspaceAdd(name, dir, rec.Base); err != nil {
			return r.undoLaunch(tasks, rec, err)
		}
	}
	if ok, err := r.JJ.Has(jj.Bookmark(name)); err != nil || !ok {
		if err == nil {
			err = r.JJ.BookmarkCreate(name, jj.WorkingCopy(name))
		}
		if err != nil {
			return r.undoLaunch(tasks, rec, err)
		}
	}
	// Unstarted last, once the bookmark label keeps pickup off the open task:
	// td refuses a second session's start while the first still holds it.
	if rec.Adopt && task.Status == "in_progress" && task.ImplementerSession == rec.AdoptFrom {
		if err := r.adopt(tasks, rec); err != nil {
			return name, errors.Join(err, r.Store.DeleteLaunch(r.Root, rec.Task))
		}
	}
	err = r.startAgent(rec, dir, focus, noWait)
	if err == nil {
		started(name)
	}
	return name, errors.Join(err, r.Store.DeleteLaunch(r.Root, rec.Task))
}

func (r *Repo) adopt(tasks td.TD, rec state.Launch) error {
	from := ""
	if rec.AdoptFrom != "" {
		from = " under session " + rec.AdoptFrom
	}
	note := "Adopted by remit into workspace " + rec.Name + ". It was in progress outside remit" + from +
		", which may still be running in " + r.Root + "."
	if err := tasks.Comment(rec.Task, note); err != nil {
		return err
	}
	if err := tasks.Unstart(rec.Task); err != nil {
		return fmt.Errorf("unstarting %s for its new session: %w; run td unstart %s, then remit run %s", rec.Task, err, rec.Task, rec.Task)
	}
	return nil
}

// cleanMainCheckout refuses to adopt task while the default workspace has
// uncommitted changes: they are likely its work, and the new workspace starts
// without them.
func (r *Repo) cleanMainCheckout(task string) error {
	if err := r.JJ.Snapshot(); err != nil {
		return err
	}
	dirty, err := r.JJ.Has(jj.WorkingCopy("default") + " & ~empty()")
	if err != nil || !dirty {
		return err
	}
	return fmt.Errorf("%s is in progress outside remit, and %s has uncommitted changes that may be its work, "+
		"which a new workspace would start without. Finish it there, or set the changes aside (jj new) and run remit run %s",
		task, r.Root, task)
}

func (r *Repo) startAgent(rec state.Launch, dir string, focus, noWait bool) error {
	if err := r.Store.SaveRepo(r.Root); err != nil {
		return err
	}
	note, err := r.allowEnv(rec.Name)
	if err != nil {
		return err
	}
	if err := r.RecordSession(rec.Task, rec.Session); err != nil {
		return err
	}
	label := r.TabLabel(rec.Name)
	tab, err := r.Herdr.TabID(label)
	if err != nil {
		return err
	}
	if tab == "" {
		if err := r.openAgentTab(r.where(rec.HerdrWorkspace), rec.Name, rec.Agent, []string{"TD_TASK=" + rec.Task}, focus); err != nil {
			return err
		}
	}
	opening := rec.Prompt
	if note != "" {
		opening += " " + note
	}
	if noWait {
		// Queued under the launch's time, a resumed launch rewrites the same
		// message rather than queueing a second one.
		return r.Store.Enqueue(state.Message{Repo: r.Root, Name: rec.Name, Text: opening, Queued: rec.At})
	}
	return r.prompt(rec.Name, opening)
}

// undoLaunch removes what rec's launch made before cause stopped it. Should
// that fail too, rec stays for ResumeLaunches to finish.
func (r *Repo) undoLaunch(tasks td.TD, rec state.Launch, cause error) (string, error) {
	err := r.Remove(rec.Name)
	if err == nil {
		err = r.deleteBookmark(rec.Name)
	}
	if err == nil {
		err = tasks.RemoveLabel(rec.Task, "bookmark:"+rec.Name)
	}
	if err == nil {
		err = r.Store.DeleteLaunch(r.Root, rec.Task)
	}
	if err != nil {
		return rec.Name, fmt.Errorf("%w (and undoing the launch of %s: %v)", cause, rec.Name, err)
	}
	return "", cause
}

// AgentAlive reports whether NAME's tab has an agent in it.
func (r *Repo) AgentAlive(name string) (bool, error) {
	tab, err := r.Herdr.TabID(r.TabLabel(name))
	if err != nil || tab == "" {
		return false, err
	}
	agent, err := r.Herdr.AgentInTab(tab)
	return agent != nil, err
}

// RestartPrompt is the first prompt of a resumed session, which already
// knows its task.
func RestartPrompt(task, bookmark string) string {
	return "Your tab was closed and " + task + " restarted in this session. Carry on where you left off on bookmark " + bookmark + "."
}

// restart puts an agent back on a task whose agent is gone, unblocking it if
// watchd blocked it for that, and closes the old tab if it is still open. It
// resumes the task's recorded session where the harness can, and otherwise
// starts a fresh one with the opening prompt. A review note watchd kept for
// the task while its agent was gone goes with the first prompt.
func (r *Repo) restart(tasks td.TD, cfg config.Config, harness string, task td.Task, name string) error {
	agent, err := r.ResumeCommand(cfg, harness, task)
	if err != nil {
		return err
	}
	var sess state.Session
	text := RestartPrompt(task.ID, name)
	if agent == "" {
		if agent, sess, err = SessionCommand(cfg, harness, task); err != nil {
			return err
		}
		plans, err := Plans(tasks, task.ID)
		if err != nil {
			return err
		}
		text = OpeningPrompt(task.ID, name, plans)
	}
	note, err := r.Store.ReturnNote(r.Root, task.ID)
	if err != nil {
		return err
	}
	if note != "" {
		text += " " + note
	}
	if err := r.CloseTab(name); err != nil {
		return err
	}
	if task.Status == "blocked" {
		if err := tasks.Unblock(task.ID); err != nil {
			return err
		}
	}
	err = r.Relaunch(task.ID, name, agent, text, sess)
	if errors.Is(err, ErrNoBookmark) {
		return fmt.Errorf("%s's agent is gone and so is its bookmark %s; remove the bookmark:%s label to start it afresh", task.ID, name, name)
	}
	if err != nil || note == "" {
		return err
	}
	return r.Store.DropReturnNote(r.Root, task.ID)
}

// ErrNoBookmark means a relaunch found no bookmark to put the agent back on.
var ErrNoBookmark = errors.New("bookmark is gone")

// Relaunch starts a new agent for task on its existing bookmark name, whose
// tab is gone, and queues text as its opening prompt for watchd. The workspace is reused
// when it is still there, and otherwise added on top of the bookmark. sess
// is recorded for task before the agent starts.
func (r *Repo) Relaunch(task, name, agent, text string, sess state.Session) error {
	if ok, err := r.JJ.Has(jj.Bookmark(name)); err != nil {
		return err
	} else if !ok {
		return ErrNoBookmark
	}
	if err := r.RecordSession(task, sess); err != nil {
		return err
	}
	dir := r.Dir(name)
	if !r.exists(name) {
		if err := r.JJ.WorkspaceAdd(name, dir, jj.Bookmark(name)); err != nil {
			return err
		}
		note, err := r.allowEnv(name)
		if err != nil {
			return err
		}
		if note != "" {
			text += " " + note
		}
	}
	if err := r.Store.SaveRepo(r.Root); err != nil {
		return err
	}
	if err := r.openAgentTab(r.where(""), name, agent, []string{"TD_TASK=" + task}, false); err != nil {
		return err
	}
	return r.Store.Enqueue(state.Message{Repo: r.Root, Name: name, Text: text})
}

// where is the herdr workspace for a new agent tab: the repo's
// ai-ws.herdr-workspace when set, else id, else the focused one.
func (r *Repo) where(id string) herdr.Where {
	if label := r.JJ.Config("ai-ws.herdr-workspace"); label != "" {
		return herdr.Where{Label: label}
	}
	return herdr.Where{ID: id}
}

// prompt gives a freshly started agent its first prompt. Until herdr reports
// the agent idle it can't take one, so after AgentWait the prompt is queued
// for watchd.
func (r *Repo) prompt(name, text string) error {
	label := r.TabLabel(name)
	deadline := time.Now().Add(AgentWait)
	for {
		tab, err := r.Herdr.TabID(label)
		if err != nil {
			return err
		}
		if tab != "" {
			agent, err := r.Herdr.AgentInTab(tab)
			if err != nil {
				return err
			}
			if agent != nil && agent.Idle() {
				if err := r.Herdr.Prompt(agent.PaneID, text); err != nil {
					fmt.Fprintf(os.Stderr, "remit: prompting %s: %v; queued for watchd\n", name, err)
					return r.Tell(name, text)
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			return r.Tell(name, text)
		}
		time.Sleep(time.Second)
	}
}

func (l Launch) started(name string) {
	if l.Started != nil {
		l.Started(name)
	}
}
