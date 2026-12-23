// remit runs coding-agent sessions on specified tasks, one jj workspace each,
// and lands their work. Commands: help.go (remit help).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/doctor"
	"github.com/Buttars/kybern/internal/land"
	"github.com/Buttars/kybern/internal/logx"
	"github.com/Buttars/kybern/internal/monitor"
	"github.com/Buttars/kybern/internal/review"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/status"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/watchd"
	"github.com/Buttars/kybern/internal/ws"
)

// version is the release version doctor shows.
var version = "dev"

func main() {
	os.Exit(Main(filepath.Base(os.Args[0]), os.Args[1:]))
}

// errQuiet fails a command whose output already said why.
var errQuiet = errors.New("quiet failure")

// Main runs one command line and returns its exit code. name is the program
// name: "ai-ws" reads the old grammar (alias.go).
func Main(name string, args []string) int {
	c := &cli{}
	if name == "ai-ws" {
		var err error
		if args, c.task, err = translate(args); err != nil {
			return c.exit(err)
		}
	}
	cmd, rest, err := lookup(args)
	if err != nil {
		return c.exit(err)
	}
	c.cmd = cmd
	if cmd == nil {
		return 0
	}
	p, err := parse(rest, cmd.flags)
	if err == nil && p.has("--help") {
		fmt.Print(commandHelp(cmd))
		return 0
	}
	if err == nil && (len(p.pos) < cmd.min || cmd.max >= 0 && len(p.pos) > cmd.max) {
		err = usagef("wrong number of arguments")
	}
	if err == nil && cmd.check != nil {
		err = cmd.check(p)
	}
	if err != nil {
		return c.exit(err)
	}
	if err := state.Default().Prepare(); err != nil {
		return c.exit(err)
	}
	if cmd.name != "log" {
		logx.Open(state.Default().Root, "remit")
		cwd, _ := os.Getwd()
		logx.Printf("run %q in %s (REMIT_TASK=%q TD_TASK=%q TD_MONITOR=%q)", args, cwd, os.Getenv("REMIT_TASK"), os.Getenv("TD_TASK"), os.Getenv("TD_MONITOR"))
	}
	// A config that doesn't parse fails the command, except the ones that
	// run without one: doctor reports it as a finding.
	if !cmd.raw {
		if _, err := c.config(); err != nil {
			return c.exit(err)
		}
	}
	if err := cmd.run(c, p); err != nil {
		return c.exit(err)
	}
	if cmd.queues {
		if warn := watchd.NotRunning(state.Default()); warn != "" {
			fmt.Fprintln(os.Stderr, "remit:", warn)
		}
	}
	logx.Printf("ok")
	return 0
}

// exit reports err and returns the exit code it calls for.
func (c *cli) exit(err error) int {
	var u usageError
	switch {
	case errors.As(err, &u):
		logx.Printf("error: usage: %v", err)
		fmt.Fprintln(os.Stderr, "remit:", err)
		if c.cmd != nil {
			fmt.Fprintf(os.Stderr, "usage: remit %s\nrun: remit help %s\n", strings.TrimSpace(c.cmd.name+" "+c.cmd.usage), c.cmd.name)
		} else {
			fmt.Fprintln(os.Stderr, "run: remit help")
		}
		return 2
	case errors.Is(err, land.ErrNotLanded):
		logx.Printf("exit: not landed")
		return 1
	case errors.Is(err, errQuiet):
		logx.Printf("exit: 1")
		return 1
	}
	logx.Printf("error: %v", err)
	fmt.Fprintln(os.Stderr, "remit:", err)
	return 1
}

// cli holds what one run resolves lazily.
type cli struct {
	cmd *command
	// task overrides REMIT_TASK, for the old grammar, which named it.
	task string
	cwd  string
	cfg  *config.Config
	repo *ws.Repo
	// r runs external commands; tests replace it.
	r run.Runner
}

func (c *cli) dir() (string, error) {
	if c.cwd == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		c.cwd = cwd
	}
	return c.cwd, nil
}

func (c *cli) config() (config.Config, error) {
	if c.cfg == nil {
		cfg, err := config.Load()
		if err != nil {
			return cfg, err
		}
		c.cfg = &cfg
	}
	return *c.cfg, nil
}

func (c *cli) openRepo() (*ws.Repo, error) {
	if c.repo == nil {
		dir, err := c.dir()
		if err != nil {
			return nil, err
		}
		if c.repo, err = ws.Open(c.runner(), state.Default(), dir); err != nil {
			return nil, err
		}
	}
	return c.repo, nil
}

func (c *cli) tasks() (td.TD, *ws.Repo, error) {
	repo, err := c.openRepo()
	if err != nil {
		return td.TD{}, nil, err
	}
	return td.TD{R: c.runner(), Dir: repo.Root}, repo, nil
}

// sessionTask is the task a session's command acts on.
func (c *cli) sessionTask() (string, error) {
	for _, id := range []string{c.task, os.Getenv("REMIT_TASK"), os.Getenv("TD_TASK")} {
		if id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("remit %s acts on a session's task, and REMIT_TASK is not set: run it inside the session", c.cmd.name)
}

// bookmark resolves WORK, a task ID or a bookmark name, to a bookmark name.
// A value that is both is read as a task ID.
func (c *cli) bookmark(work string) (string, error) {
	tasks, _, err := c.tasks()
	if err != nil {
		return "", err
	}
	t, err := tasks.Show(work)
	if err != nil {
		return work, nil
	}
	if b := t.Label("bookmark"); b != "" {
		return b, nil
	}
	return "", fmt.Errorf("%s has no bookmark: no session has started on it\nrun: remit run %s", t.ID, t.ID)
}

// taskOf resolves WORK to a task ID: the task itself, or the one open task on
// a bookmark of that name.
func (c *cli) taskOf(work string) (string, error) {
	tasks, _, err := c.tasks()
	if err != nil {
		return "", err
	}
	if t, err := tasks.Show(work); err == nil {
		return t.ID, nil
	}
	on, err := tasks.WithLabel("bookmark:" + work)
	if err != nil {
		return "", err
	}
	var open []string
	for _, t := range on {
		if t.Status != "closed" && t.Status != "in_review" {
			open = append(open, t.ID)
		}
	}
	switch len(open) {
	case 0:
		return "", fmt.Errorf("%s is not a task, nor a bookmark with an open task", work)
	case 1:
		return open[0], nil
	}
	return "", fmt.Errorf("bookmark %s has %d open tasks (%s)\nrun: remit run with one of their IDs", work, len(open), strings.Join(open, ", "))
}

func runCmd(c *cli, p parsed) error {
	cfg, _ := c.config()
	tasks, repo, err := c.tasks()
	if err != nil {
		return err
	}
	id, err := c.taskOf(p.pos[0])
	if err != nil {
		return err
	}
	// With watchd running, it delivers the opening prompt once the agent is
	// up, so the caller (td monitor's W) isn't held for it.
	l := ws.Launch{Task: id, On: p.get("--on"), Force: p.has("--force"), Focus: !p.has("--no-focus"),
		HerdrWorkspace: os.Getenv("HERDR_ACTIVE_WORKSPACE_ID"), Harness: ws.DefaultAgent(), Config: cfg, NoWait: repo.Store.Held("watchd")}
	name, err := repo.Launch(tasks, l)
	if name != "" {
		fmt.Println("launched", name)
	}
	return err
}

func checkPickup(p parsed) error {
	if p.pos[0] != "on" && p.pos[0] != "off" {
		return usagef("pickup takes on or off, not %q", p.pos[0])
	}
	return nil
}

func pickupCmd(c *cli, p parsed) error {
	repo, err := c.openRepo()
	if err != nil {
		return err
	}
	return repo.SetPickup(p.pos[0] == "on")
}

// lander resolves the repo's GitHub account, which only the commands that
// talk to GitHub need.
func (c *cli) lander() (*land.Lander, error) {
	repo, err := c.openRepo()
	if err != nil {
		return nil, err
	}
	return land.New(c.runner(), repo, "")
}

func landCmd(c *cli, p parsed) error {
	name, err := c.bookmark(p.pos[0])
	if err != nil {
		return err
	}
	l, err := c.lander()
	if err != nil {
		return err
	}
	return l.Land(name)
}

func doneCmd(c *cli, p parsed) error {
	name, err := c.bookmark(p.pos[0])
	if err != nil {
		return err
	}
	return c.repo.Remove(name)
}

func pruneCmd(c *cli, _ parsed) error {
	repo, err := c.openRepo()
	if err != nil {
		return err
	}
	here, err := repo.JJ.In(c.cwd).WorkspaceRoot("")
	if err != nil {
		return err
	}
	l, err := c.lander()
	if err != nil {
		return err
	}
	return l.Prune(here, true)
}

func statusCmd(c *cli, p parsed) error {
	tasks, repo, err := c.tasks()
	if err != nil {
		return err
	}
	github, _, _ := status.GitHub(repo)
	rows, err := status.Collect(repo, tasks, github)
	if err != nil {
		return err
	}
	if len(p.pos) == 1 {
		if rows, err = c.statusRow(tasks, rows, p.pos[0]); err != nil {
			return err
		}
	}
	if p.has("--json") {
		return status.PrintJSON(os.Stdout, rows)
	}
	return status.Print(os.Stdout, rows)
}

// statusRow keeps WORK's row. A task without a bookmark is shown alone in the
// row of work outside remit.
func (c *cli) statusRow(tasks td.TD, rows []status.Row, work string) ([]status.Row, error) {
	name := work
	if t, err := tasks.Show(work); err == nil {
		if name = t.Label("bookmark"); name == "" {
			for _, r := range rows {
				if r.Agent == status.Unmanaged && slices.ContainsFunc(r.Tasks, func(u td.Task) bool { return u.ID == t.ID }) {
					r.Tasks = []td.Task{t}
					return []status.Row{r}, nil
				}
			}
			return nil, fmt.Errorf("%s has no bookmark: no session has started on it\nrun: remit run %s", t.ID, t.ID)
		}
	}
	for _, r := range rows {
		if r.Bookmark == name {
			return []status.Row{r}, nil
		}
	}
	return nil, fmt.Errorf("%s is not a task, nor a bookmark with a workspace or an unfinished task\nrun: remit status", work)
}

// doctorCmd prints doctor's context and findings, and fails quietly when
// there are any.
func doctorCmd(c *cli, p parsed) error {
	tasks, repo, err := c.tasks()
	if err != nil {
		return err
	}
	cfg, cfgErr := config.Load()
	rep, err := doctor.Check(doctor.Env{R: c.runner(), Repo: repo, Tasks: tasks,
		Cfg: cfg, CfgErr: cfgErr, Harness: ws.DefaultAgent(), Version: version})
	if err != nil {
		return err
	}
	if p.has("--json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(rep)
	} else {
		err = doctor.Print(os.Stdout, rep)
	}
	if err != nil {
		return err
	}
	logx.Printf("doctor: %d findings", len(rep.Findings))
	if len(rep.Findings) > 0 {
		return errQuiet
	}
	return nil
}

func (c *cli) reviewer() (review.Reviewer, string, error) {
	cwd, err := c.dir()
	if err != nil {
		return review.Reviewer{}, "", err
	}
	store := state.Default()
	if c.repo != nil {
		store = c.repo.Store
	}
	home, _ := os.UserHomeDir()
	return review.Reviewer{R: c.runner(), Store: store, Projects: filepath.Join(home, "Projects"),
		TD: td.TD{R: c.runner(), Dir: cwd}}, cwd, nil
}

// target is WORK's bookmark, or the one picked among pick's when WORK isn't
// given. An empty bookmark means the user cancelled the picker.
func target(rv review.Reviewer, p parsed, pick func() (review.Target, error)) (review.Target, error) {
	if len(p.pos) == 0 {
		return pick()
	}
	return rv.Resolve(p.pos[0])
}

func diffCmd(c *cli, p parsed) error {
	rv, cwd, err := c.reviewer()
	if err != nil {
		return err
	}
	t, err := target(rv, p, rv.Pick)
	if err != nil || t.Bookmark == "" {
		return err
	}
	dir, err := t.Dir(rv.Projects, cwd)
	if err != nil {
		return err
	}
	return rv.ShowDiff(dir, t)
}

func goCmd(c *cli, p parsed) error {
	rv, cwd, err := c.reviewer()
	if err != nil {
		return err
	}
	t, err := target(rv, p, rv.PickOpen)
	if err != nil || t.Bookmark == "" {
		return err
	}
	dir, err := t.Dir(rv.Projects, cwd)
	if err != nil {
		return err
	}
	return rv.Go(dir, t)
}

func checkApprove(p parsed) error {
	if p.has("--all") && len(p.pos) > 0 {
		return usagef("--all takes every in-review bookmark, so it takes no WORK")
	}
	if p.has("-m") {
		return checkMessage(p)
	}
	return nil
}

func approveCmd(c *cli, p parsed) error {
	var message string
	if p.has("-m") {
		var err error
		if message, err = p.message(); err != nil {
			return err
		}
	}
	rv, cwd, err := c.reviewer()
	if err != nil {
		return err
	}
	var targets []review.Target
	for _, work := range p.pos {
		t, err := rv.Resolve(work)
		if err != nil {
			return err
		}
		targets = append(targets, t)
	}
	return rv.Approve(cwd, targets, p.has("--all"), message)
}

func checkHook(p parsed) error {
	if p.pos[0] != "closed" {
		return usagef("unknown hook %q: the only one is closed", p.pos[0])
	}
	return nil
}

// hookClosedCmd is td's close hook. It holds td monitor's screen when watchd
// isn't running, so the warning about it is read.
func hookClosedCmd(c *cli, p parsed) error {
	rv, cwd, err := c.reviewer()
	if err != nil {
		return err
	}
	stopped, err := rv.Closed(cwd, p.pos[1])
	if stopped {
		monitor.Hold("remit")
	}
	return err
}

func tellCmd(c *cli, p parsed) error {
	text, err := p.message()
	if err != nil {
		return err
	}
	name, err := c.bookmark(p.pos[0])
	if err != nil {
		return err
	}
	return c.repo.Tell(name, text)
}

func checkVerdict(p parsed) error {
	switch kind := p.pos[0]; {
	case kind == "steered":
		if p.has("-m") {
			return usagef("verdict steered takes no -m")
		}
		return nil
	case kind != "pass" && kind != "fail" && kind != "gap":
		return usagef("verdict is pass, fail, gap or steered, not %q", kind)
	}
	return checkMessage(p)
}

func verdictCmd(c *cli, p parsed) error {
	kind := p.pos[0]
	var text string
	if kind != "steered" {
		var err error
		if text, err = p.message(); err != nil {
			return err
		}
	}
	id, err := c.sessionTask()
	if err != nil {
		return err
	}
	tasks, repo, err := c.tasks()
	if err != nil {
		return err
	}
	switch kind {
	case "gap":
		return repo.Gap(tasks, id, text)
	case "steered":
		cfg, _ := c.config()
		return repo.Steered(tasks, cfg.Known(ws.HarnessName(ws.DefaultAgent())), id)
	}
	return repo.Verdict(tasks, id, kind == "pass", text)
}

func checkReply(p parsed) error {
	if n := p.get("--pr"); p.has("--pr") {
		if _, err := strconv.Atoi(n); err != nil {
			return usagef("--pr takes a PR number, not %q", n)
		}
	}
	return checkMessage(p)
}

// checkMessage refuses a command whose -m is missing or empty. -m - is read
// later, by the command, so stdin isn't consumed twice.
func checkMessage(p parsed) error {
	if p.get("-m") == "-" {
		return nil
	}
	_, err := p.message()
	return err
}

// replyCmd posts text on the PR as a comment ending with land.Marker, so
// watchd doesn't relay the session's own reply back to it.
func replyCmd(c *cli, p parsed) error {
	text, err := p.message()
	if err != nil {
		return err
	}
	tasks, repo, err := c.tasks()
	if err != nil {
		return err
	}
	number := p.get("--pr")
	if number == "" {
		id, err := c.sessionTask()
		if err != nil {
			return err
		}
		t, err := tasks.Show(id)
		if err != nil {
			return err
		}
		b := t.Label("bookmark")
		pr, err := repo.Store.LoadPR(repo.Root, b)
		if err != nil {
			return err
		}
		if b == "" || pr == nil {
			return fmt.Errorf("%s's bookmark has no PR Remit follows\nrun: remit task reply --pr N -m TEXT", id)
		}
		number = strconv.Itoa(pr.Number)
	}
	_, err = c.runner().Run(run.Cmd{Dir: repo.Root, Name: "gh", Args: []string{"pr", "comment", number, "--body", text + "\n\n" + land.Marker}, Show: true})
	return err
}

// seconds reads env as a positive number of seconds, def when unset.
func seconds(env string, def time.Duration) (time.Duration, error) {
	s := os.Getenv(env)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s=%q is not a positive number of seconds", env, s)
	}
	return time.Duration(n) * time.Second, nil
}

func watchdCmd(_ *cli, _ parsed) error {
	logx.Printf("watchd starting")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// GitHub is polled less often than local td and herdr state, which is
	// cheap to read and what pickup and rejections wait on.
	poll, err := seconds("AI_WS_WATCH_INTERVAL", 120*time.Second)
	if err != nil {
		return err
	}
	check, err := seconds("AI_WS_CHECK_INTERVAL", 30*time.Second)
	if err != nil {
		return err
	}
	d := &watchd.Daemon{R: run.Exec{}, Store: state.Default(), Poll: poll, Check: check, Tick: 10 * time.Second}
	if err := d.Run(ctx); errors.Is(err, watchd.ErrRunning) {
		fmt.Fprintln(os.Stderr, "remit:", err)
	} else if err != nil {
		return err
	}
	return nil
}

// logCmd prints the debug log, then with -f keeps printing what is appended.
func logCmd(_ *cli, p parsed) error {
	follow := p.has("-f")
	path := logx.Path(state.Default().Root)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && !follow {
		fmt.Fprintln(os.Stderr, "remit: nothing logged yet at", path)
		return nil
	}
	for errors.Is(err, os.ErrNotExist) {
		time.Sleep(time.Second)
		f, err = os.Open(path)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if _, err := io.Copy(os.Stdout, f); err != nil {
			return err
		}
		if !follow {
			return nil
		}
		time.Sleep(time.Second)
	}
}

// sessionExecCmd runs `[--record TASK] AGENT -- COMMAND...`: opencode COMMAND
// opening a new session created in AGENT (opencode's default when ""),
// since opencode has no flag that picks the agent a session starts in. With
// --record the session's ID is recorded as TASK's, so restarting TASK
// resumes it.
func checkSessionExec(p parsed) error {
	if p.dash != 1 {
		return usagef("the harness command goes after --")
	}
	return nil
}

func sessionExecCmd(c *cli, p parsed) error {
	agent, command := p.pos[0], p.pos[1:]
	cwd, err := c.dir()
	if err != nil {
		return err
	}
	id, err := ws.NewOpencodeSession(run.Exec{}, command[0], agent, cwd)
	if err != nil {
		return err
	}
	if task := p.get("--record"); task != "" {
		repo, err := c.openRepo()
		if err == nil {
			err = repo.Store.SaveSession(repo.Root, task, state.Session{Harness: "opencode", ID: id})
		}
		if err != nil {
			// The session still runs; only a later restart loses it.
			fmt.Fprintln(os.Stderr, "remit: recording the session:", err)
		}
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		return err
	}
	return syscall.Exec(path, append(command, "--session", id), os.Environ())
}

func (c *cli) runner() run.Runner {
	if c.r == nil {
		return run.Exec{}
	}
	return c.r
}
