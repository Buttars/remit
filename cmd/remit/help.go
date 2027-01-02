package main

import (
	"fmt"
	"strings"
)

type command struct {
	name, usage, summary, detail string
	stage                        string
	flags                        flags
	// min and max bound the positionals; max -1 has no bound.
	min, max int
	// raw commands run without a config that parses.
	raw, hidden bool
	// queues commands leave work for watchd, so warn when it isn't running.
	queues bool
	// check refuses a bad command line before anything runs or is logged.
	check func(parsed) error
	run   func(*cli, parsed) error
}

// The main help lists commands by journey stage, in this order.
const (
	stageRun     = "RUN WORK"
	stageReview  = "REVIEW"
	stageLand    = "LAND AND RECOVER"
	stageOperate = "OPERATE"
	stageSession = "REACH A SESSION"
	stageTask    = "IN A SESSION (remit task)"
)

var stages = []string{stageRun, stageReview, stageLand, stageOperate, stageSession, stageTask}

// groups are the nouns whose commands are two words.
var groups = map[string]bool{"session": true, "task": true, "internal": true, "config": true}

var commands = []*command{
	{name: "run", usage: "WORK [--on BOOKMARK] [--no-focus] [--force]", stage: stageRun,
		summary: "start a session on a task, or restart one",
		flags:   flags{"--on": true, "--no-focus": false, "--force": false}, min: 1, max: 1, queues: true, run: runCmd,
		detail: `WORK is a task ID, or a bookmark name, which starts that bookmark's open task.

A task without a bookmark gets workspace ../<repo>-NAME and bookmark NAME, a slug
of its title (at most 30 characters, -2, -3 on collisions), and the label
bookmark:NAME. A herdr tab opens there, running a session of the harness
(adapters.harness, default claude) in the task's agent (remit help labels) with TD_TASK set, and
the session is told to work the task, naming the plan tasks to read. It builds
on --on BOOKMARK, else trunk(), or the bookmark of a dependency still in review.
When the workspace's dev shell is devenv without an .envrc, the session runs in
` + "`devenv shell`" + ` and the tab's shell doesn't start devenv's hook.

A task whose session is gone gets one back on its bookmark and is unblocked,
resuming its session where the harness can, with any review comments it missed.

A task in progress without a bookmark, started with td directly, is adopted: it
gets a workspace as above, a comment naming the session that had started it,
and is unstarted so its new session can start it. Refused while the main
checkout has uncommitted changes, which may be its work. Pickup never adopts.

Refused for a task blocked without a bookmark, in review or closed, or lacking a
description or acceptance criteria (a plan task needs no criteria). Also
refused, unless --force, for a held task, one deferred past today, one with a
dependency not in review or closed (a plan task: not closed), and an epic none
of whose open children could start (each child is listed with what stops it).
--no-focus leaves focus where it is; td monitor's W uses it.`},
	{name: "pickup", usage: "on|off", stage: stageRun,
		summary: "let watchd start sessions on this repo's tasks, or stop it",
		min:     1, max: 1, check: checkPickup, run: pickupCmd,
		detail: `Turning it on registers the repo. watchd then starts sessions on tasks that can
be picked up: open, specified, without the hold or needs-info label, not
deferred, without a bookmark: label, and with every dependency in review or
closed. Higher priority goes first, then older. remit help labels has more.`},
	{name: "diff", usage: "[WORK]", stage: stageReview,
		summary: "open a bookmark's own commits in diffnav",
		max:     1, run: diffCmd,
		detail: `The diff starts at the nearest bookmark below, so a stacked bookmark shows only
its own work, and it takes in commits the session made past the bookmark, which
land with it. Uncommitted work in the workspace doesn't show. Without WORK, pick
among the bookmarks of in-review tasks. td monitor's d runs it on the selected
task (TD_REVIEW_COMMAND).`},
	{name: "approve", usage: "[WORK...] [--all] [-m TEXT]", stage: stageReview,
		summary: "approve the in-review tasks on each bookmark",
		flags:   flags{"--all": false, "-m": true}, max: -1, check: checkApprove, run: approveCmd,
		detail: `Every in-review task on each WORK's bookmark is approved with td approve, -m
being the reason. Inside a workspace, WORK defaults to its bookmark. Outside
one, pick among every bookmark with an in-review task, or take them all with
--all. A task still validating is approved after a warning.

Closing the last open task on a bookmark queues it for watchd to land; when they
are all plan tasks, the bookmark and workspace are dropped instead.`},
	{name: "land", usage: "WORK", stage: stageLand,
		summary: "recovery: retry a landing that was refused",
		min:     1, max: 1, queues: true, run: landCmd,
		detail: `Approval is the normal path: it queues the bookmark and watchd lands it. A
refused landing names this command.
Refused while any task on the bookmark is not approved (closed). A refusal its
session must fix (uncommitted changes, commits off the bookmark, a conflict) asks
the session to fix it and hand off; then you run this command.

It moves the bookmark forward over commits its session made past it, rebases it
onto trunk(), then opens a PR and hands it to the session, or pushes it as trunk
when the repo sets land = "push". It waits while a bookmark below it is not on
trunk yet, and exits 0 saying so.`},
	{name: "done", usage: "WORK", stage: stageLand,
		summary: "remove one workspace and its tab",
		min:     1, max: 1, run: doneCmd,
		detail: `Refused while the workspace has uncommitted changes.`},
	{name: "prune", usage: "", stage: stageLand,
		summary: "remove every workspace whose work is done",
		max:     0, run: pruneCmd,
		detail: `Removes workspaces whose bookmark reached trunk, was deleted, or whose PR merged,
and starts following any open PR it finds for a bookmark. watchd does the same
on its own, except for deleted bookmarks.`},
	{name: "status", usage: "[WORK] [--json]", stage: stageOperate,
		summary: "one row per workspace: bookmark, tasks, session, PR and CI",
		flags:   flags{"--json": false}, max: 1, run: statusCmd,
		detail: `Then a row for each bookmark with an unfinished task but no workspace (agent: no
workspace), and one, bookmark -, for tasks worked outside remit (agent: outside
remit). With WORK it prints that one row. A column it can't read (herdr down, no
network) shows ?.

It shows state only: remit doctor reports what is wrong. --json prints a JSON
array of {bookmark, tasks: [{id, status}], agent, pr, ci}.`},
	{name: "doctor", usage: "[--json]", stage: stageOperate,
		summary: "every finding in this repo and Remit's setup, each with its fix",
		flags:   flags{"--json": false}, max: 0, raw: true, run: doctorCmd,
		detail: `It opens with the context it resolved: the repo, the adapter serving each seam,
the GitHub account the repo is handled as, and Remit's version. Then one finding
per problem, with its subject, what is wrong and its fix: a command when the fix
is mechanical, else the decision to make.

Tasks: not specified, an unknown or duplicate agent: label, a bookmark: label
whose bookmark is gone, an open, in-progress or blocked task whose bookmark has
no live session, an unfinished task whose bookmark has no workspace, a missing
dependency, a repo: label Remit doesn't know, dependencies on separate branches.
Workspaces: an open PR with no session in its tab, a bookmark whose tasks are
all closed but that has not landed, a stale workspace (bookmark gone, on trunk or
merged, or no task and no tab), a dev shell Remit didn't allow because its
.envrc or devenv files differ from trunk(). Config: a file that doesn't parse
(with its line), an unknown key (with the closest known one), a key at a layer
that doesn't have it, a value of the wrong type or out of range, an adapter
Remit doesn't know or a seam with none selected, a registered repo without a
path, whose path is missing or that shares one, an agent with settings for
another harness but not the active one, a GitHub account it can't resolve or gh
has no token for, and what is left of the old model: ai-ws.* jj keys,
~/.config/ai-ws/config.json, HERDR_AGENT, AI_WS_* and td hooks running ai-ws or
td-review. A local.toml value that overrides config.toml's is reported as a
note. State: a record that does not parse, which Remit skips, and watchd not
running.

It changes nothing, and exits 1 when it finds anything but notes. It runs when
the config doesn't parse. --json prints {context: {repo, adapters, account,
version}, findings: [{kind, subject, message, fix, info}]}, info true on a note.`},
	{name: "config show", usage: "[--repo NAME] [--json]", stage: stageOperate,
		summary: "the effective settings, each with the layer it came from",
		flags:   flags{"--repo": true, "--json": false}, max: 0, raw: true, run: configShowCmd,
		detail: `Shows the settings of repo NAME, or of the registered repo it runs in, else the
global ones. A value local.toml sets over config.toml's says so. Runs when the
config doesn't parse, leaving out the file that doesn't. remit help config lists
the keys. --json prints {dir, repo, repos, settings: [{key, value, layer,
overrides, note}]}.`},
	{name: "config get", usage: "KEY [--repo NAME]", stage: stageOperate,
		summary: "print one setting's effective value",
		flags:   flags{"--repo": true}, min: 1, max: 1, raw: true, run: configGetCmd,
		detail: `For repo NAME, or the registered repo it runs in, else globally. A list prints
as TOML. An unset key without a default prints nothing, and says on stderr what
that means.`},
	{name: "config set", usage: "KEY VALUE [--repo NAME]", stage: stageOperate,
		summary: "set one setting in local.toml",
		flags:   flags{"--repo": true}, min: 2, max: 2, raw: true, run: configSetCmd,
		detail: `Writes local.toml, never config.toml, globally or with --repo NAME in
[repos.NAME]. NAME needs a path first: remit config set path /abs --repo NAME.
VALUE is read as the key's type: true or false, a whole number, a duration such
as 30s, or a list as a TOML array or comma-separated. A key Remit doesn't know,
one the layer doesn't have, or a value out of range is refused. It prints the
value the key now resolves to, which a narrower layer may still override.`},
	{name: "config unset", usage: "KEY [--repo NAME]", stage: stageOperate,
		summary: "remove one setting from local.toml",
		flags:   flags{"--repo": true}, min: 1, max: 1, raw: true, run: configUnsetCmd,
		detail: `Refused when local.toml doesn't set KEY at that layer; a key config.toml sets is
changed there. It prints the value the key now resolves to.`},
	{name: "log", usage: "[-f]", stage: stageOperate,
		summary: "print the debug log, or follow it with -f",
		flags:   flags{"-f": false}, max: 0, run: logCmd,
		detail: `Every remit run with its outcome, notifications, messages queued
for and delivered to sessions, and the errors watchd carries on past.`},
	{name: "watchd", usage: "", stage: stageOperate,
		summary: "run the background service (normally started for you)",
		max:     0, run: watchdCmd,
		detail: `Landing needs it: approval queues a bookmark and watchd lands it. In every repo
Remit knows, it also returns a rejected task's review comments to its session,
blocks a task whose session is gone ("agent gone") or whose stacked bookmark a
rebase left conflicted, relays PR review comments, failing checks and merge
conflicts, and starts sessions with pickup on. remit help config lists its
intervals. run, land and session tell warn when it isn't running. It exits
with a failure when a newer remit migrates the state, so its service restarts
it on the new binary.`},
	{name: "session go", usage: "[WORK]", stage: stageSession,
		summary: "focus the session's tab",
		max:     1, run: goCmd,
		detail: `It focuses the agent's pane in the bookmark's tab, or the tab when no agent runs
there. Without WORK, pick among open tasks that have a bookmark. A task without
one has no tab: the error says why and what to run. td monitor's o runs it
(TD_GO_COMMAND).`},
	{name: "session tell", usage: "WORK -m TEXT", stage: stageSession,
		summary: "queue a message for the session, delivered once it is idle",
		flags:   flags{"-m": true}, min: 1, max: 1, queues: true, check: checkMessage, run: tellCmd,
		detail: `-m - reads the message from stdin.`},
	{name: "task verdict", usage: "pass|fail|gap -m TEXT | steered", stage: stageTask,
		summary: "a validate session's verdict on its task or epic",
		flags:   flags{"-m": true}, min: 1, max: 1, check: checkVerdict, run: verdictCmd,
		detail: `Acts on the session's task (REMIT_TASK, or TD_TASK).

pass comments "Validated: TEXT" on the task. fail rejects it with TEXT as the
reason, which returns it to its build session. An epic's session reports gaps
with gap, which comments the report on the epic, blocks it and waits for the
user to steer; once the agreed fix tasks exist, steered unblocks it.`},
	{name: "task reply", usage: "-m TEXT [--pr N]", stage: stageTask,
		summary: "comment on the bookmark's PR as the caller, marked as a session's",
		flags:   flags{"-m": true, "--pr": true}, max: 0, check: checkReply, run: replyCmd,
		detail: `The PR is the session's bookmark's, or --pr N. The comment ends with the marker
that tells watchd a session wrote it, so it isn't relayed back.`},
	{name: "internal session-exec", usage: "[--record TASK] AGENT -- COMMAND...", hidden: true,
		summary: "open an opencode session created in AGENT",
		flags:   flags{"--record": true}, min: 2, max: -1, check: checkSessionExec, run: sessionExecCmd},
	{name: "internal hook", usage: "closed ID", hidden: true,
		summary: "td's close hook: queue the bookmark for watchd once its tasks are closed",
		min:     2, max: 2, check: checkHook, run: hookClosedCmd,
		detail: `Once every task labelled with the closed task's bookmark is closed, it queues the
bookmark for watchd to land, warning when watchd isn't running, or drops it when
they are all plan tasks.`},
}

// lookup finds the command args name and returns the arguments after its
// name. A nil command means help was printed.
func lookup(args []string) (*command, []string, error) {
	if len(args) == 0 {
		return nil, nil, usagef("no command given")
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		return nil, nil, printHelp(args[1:])
	}
	if args[0] == "--version" {
		fmt.Println("remit", version)
		return nil, nil, nil
	}
	name, n := args[0], 1
	if groups[name] {
		if len(args) < 2 {
			return nil, nil, usagef("%s needs a command", name)
		}
		name, n = name+" "+args[1], 2
	}
	for _, c := range commands {
		if c.name == name {
			return c, args[n:], nil
		}
	}
	return nil, nil, usagef("unknown command %q", name)
}

func printHelp(topic []string) error {
	name := strings.Join(topic, " ")
	switch name {
	case "":
		fmt.Print(mainHelp())
		return nil
	case "config":
		fmt.Print(configHelp)
		return nil
	case "labels":
		fmt.Print(labelsHelp)
		return nil
	}
	for _, c := range commands {
		if c.name == name {
			fmt.Print(commandHelp(c))
			return nil
		}
	}
	return usagef("no help for %q", name)
}

func commandHelp(c *command) string {
	s := "usage: remit " + strings.TrimSpace(c.name+" "+c.usage) + "\n\n" + c.summary + ".\n"
	if c.detail != "" {
		s += "\n" + c.detail + "\n"
	}
	return s
}

func mainHelp() string {
	var b strings.Builder
	b.WriteString(`remit: run coding-agent sessions on specified tasks, one jj workspace each, and
land their work.

WORK is a task ID or a bookmark name. Flags go before or after the arguments.
Free text goes in -m TEXT, or -m - to read it from stdin.
`)
	for _, stage := range stages {
		fmt.Fprintf(&b, "\n%s\n", stage)
		for _, c := range commands {
			if c.stage == stage && !c.hidden {
				line := strings.TrimSpace(c.name + " " + c.usage)
				if len(line) > 26 {
					fmt.Fprintf(&b, "  remit %s\n  %-32s %s\n", line, "", c.summary)
				} else {
					fmt.Fprintf(&b, "  remit %-26s %s\n", line, c.summary)
				}
			}
		}
	}
	b.WriteString(`
remit help COMMAND    one command in full
remit help config     setup, settings, intervals and files
remit help labels     the labels Remit reads and sets, validation and pickup
remit --version       the version

ai-ws runs the same commands for one more release, and prints the remit
command to use instead.
`)
	return b.String()
}

const labelsHelp = `LABELS
  bookmark:NAME   the bookmark a task's work is on. Set by remit run; set it by
                  hand to put a task on an existing bookmark.
  repo:NAME       the bookmark lives in repo NAME under ~/Projects.
  agent:NAME      the agent the task's session starts in.
  hold            keeps a specified task from starting until you remove it;
                  td defer parks it until a date.
  needs-info      set by watchd, with pickup on, on an open task that is not
                  specified, with one comment naming the missing field. It comes
                  off once the field is filled in.
  validate        validate the task when it enters review.
  validating      set by watchd while a task is validated.

HOW IT FITS TOGETHER
  In td monitor, d runs remit diff on the selected task to read the bookmark's
  diff, and o runs remit session go to jump to its session. Closing the last
  task with that bookmark queues it, and watchd lands it within seconds; watchd
  is the only landing path, so approval warns when it is not running. In PR
  mode the session stays
  until the PR merges: watchd relays review comments, failing checks and
  merge conflicts to it. After the merge, or a push to trunk, the workspace and
  tab go at once; the session's handoff is the record of what it did. Stacked
  bookmarks wait for the one below to reach trunk, then land on their own once
  their tasks are closed.

  watchd returns a rejected task's review comments to its session, and blocks a
  task whose session is gone ("agent gone") or whose stacked bookmark a rebase
  left conflicted (naming the files). A tab you closed is never reopened:
  remit run ID restarts the task.

AGENTS (agent:NAME)
  Each task's session starts in one agent: the one its agent:NAME label names,
  else plan for an epic and build for anything else. adapter.HARNESS.agents
  says how each harness starts it: claude gets the listed args
  (--permission-mode plan), and an opencode session is created in the agent
  and then opened, since opencode has no flag for it. A default agent with no
  settings for the harness starts the harness as it is; a named one that is
  missing is refused, as is more than one agent: label. Validate sessions start
  in validate, or the harness as it is without settings for it.

  A plan task is one whose agent is plan. Its plan is a Plan: comment on it, so
  it needs a description but no acceptance criteria, and approving it drops its
  bookmark and workspace instead of landing them (kept, with a notification, if
  they carry commits). A task depending on it waits for approval, not review,
  and its opening prompt names the plan tasks to read.

VALIDATION (validate)
  A task labelled validate is validated when it enters review: watchd labels it
  validating (still in_review in td) and starts a session in the validate agent
  in workspace ../<repo>-NAME-validate, stacked on the task's bookmark. The
  session ends it with remit task verdict pass or fail. Either way the
  validating label comes off, and the workspace, tab and bookmark go once the
  session is idle. A session gone without a verdict is replaced; each review is
  validated once. Validate sessions count against max-sessions.
  remit approve warns before approving a validating task, but approves it.

  Every epic is validated, against its acceptance criteria, once all its tasks
  are in review or closed: on the top of their stack, in workspace
  NAME-validate-epic. Its session passes it, or reports its gaps with
  remit task verdict gap, which comments the report on the epic, blocks it and
  waits for the user to steer. The session then creates the agreed fix tasks in
  the epic, records dismissed gaps as accepted, and runs
  remit task verdict steered, which unblocks the epic. When every fix task is
  in review, a fresh session revalidates every outcome. An epic without
  acceptance criteria is not validated (with pickup on, it is also labelled
  needs-info); one whose tasks are on separate branches is not validated, and
  watchd says so.

UNATTENDED PICKUP (remit pickup on)
  A task naming an agent: that is not configured, or more than one, counts as
  not specified: it gets needs-info and a comment naming the agent. When a
  dependency is still in review, the new bookmark is built on top of the
  dependency's.
`

const configHelp = `SETUP, ON EACH MACHINE
  1. Switch to a configuration that includes the ai capability, then open a new
     shell (td's hooks come from TD_REVIEW_COMMAND, TD_GO_COMMAND,
     TD_SEND_COMMAND and TD_CLOSE_HOOK, which call remit).
  2. Check watchd runs: systemctl --user status ai-ws-watchd (Linux),
     launchctl list | grep ai-ws (macOS).
  3. Log gh in to every GitHub account you use (gh auth login; gh auth status
     lists them).

SETTINGS
  In $XDG_CONFIG_HOME/remit/ ($REMIT_CONFIG_DIR instead, when set), as TOML.
  config.toml is yours, written by hand or by Nix. local.toml is written by
  remit config set and unset and remit pickup, and overrides config.toml.
  A [repos.NAME] table, with the repo's absolute path, holds one repo's own
  settings, which override the global ones. Narrowest wins:
    defaults, config.toml, local.toml, config.toml [repos.NAME],
    local.toml [repos.NAME], then the task's labels (remit help labels)
  remit config show lists what applies, and where each value came from. A file
  that doesn't parse stops every command but doctor and config.

  adapters.harness = "claude"      the harness sessions run: claude or opencode
  adapters.environment = ["direnv", "devenv"]
                                   the dev shells allowed in new workspaces
  adapters.tasks, .multiplexer, .forge
                                   td, herdr, github: the only adapters so far
  [adapter.claude.agents]          how the harness starts a session in each
  plan = { args = ["--permission-mode", "plan"] }
                                   agent; an agent is configured when the
  [adapter.opencode.agents]        active harness has an entry. opencode
  plan = { agent = "plan" }        creates the session in agent, then opens it
  adapter.herdr.workspace = "L"    open session tabs in the herdr workspace
                                   labelled L, creating it when missing
                                   (default: the one remit runs in, else the
                                   focused one)
  adapter.github.login = "L"       handle the repo as GitHub account L. Otherwise
                                   the account comes from jj's user.email when it
                                   is a GitHub noreply address, else from the
                                   account the push remote's SSH key belongs to
  watchd.check-interval = "30s"    how often watchd checks tasks and sessions:
                                   pickup, rejections, gone sessions, conflicts
  watchd.poll-interval = "120s"    how often watchd polls GitHub and prunes
  land = "pr"                      or "push": push to trunk instead of a PR
  pickup = false                   let watchd start sessions on tasks on its own;
                                   remit pickup on sets it for the repo, and
                                   registers it. It applies only in repos
                                   Remit knows
  max-sessions = 2                 most sessions watchd keeps working on a
                                   repo's tasks, validate sessions included;
                                   sessions on a blocked or in-review task
                                   stay open but don't count
  [repos.NAME] path = "/abs/path"  a registered repo, and its own settings

  Every key but the adapter.HARNESS.agents and watchd ones can be set per repo.
  ai-ws.* jj keys, ~/.config/ai-ws/config.json, HERDR_AGENT and AI_WS_* no
  longer configure anything; remit doctor names each one left, and its setting.

ENVIRONMENT
  These describe the call rather than configure Remit:
  REMIT_TASK, TD_TASK      the task a session's commands act on
  TD_MONITOR               set by td monitor: a failure waits for Enter
  HERDR_ACTIVE_WORKSPACE_ID  the herdr workspace new tabs open in by default
FILES
  ~/.config/remit/config.toml    your settings; Remit only reads it
  ~/.config/remit/local.toml     written by remit config set and remit pickup
  ~/.local/state/ai-ws/           followed PRs, waiting bookmarks, queued
                                  messages, locks, cached account lookups
  ~/.local/state/ai-ws/ai-ws.log  the debug log (trimmed past 1 MB)
`
