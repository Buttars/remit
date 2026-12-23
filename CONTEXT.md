# Remit

Remit runs coding agents on tasks: the td tasks that describe the work, the jj
workspaces that carry it, and how that work gets reviewed and landed. The user
supplies intent (tasks) and judgement (approval, merge); everything between is
Remit's.

## Tasks

**Specified**:
A task with a goal (description) and acceptance criteria, and, when it names
an agent, exactly one that is configured. A plan task needs no acceptance
criteria: approving its plan is its acceptance. An open, specified task that is
not held or deferred can be picked up by an agent (ADR-0002).
_Avoid_: complete (td's alias for close), ready (td's word for any open task)

**Needs info**:
An open task that is not specified. A label and a comment say which field is
missing, so no agent picks it up.
_Avoid_: draft, incomplete

**Unmanaged**:
A task claimed through td directly rather than by Remit: in progress or
blocked with no `bookmark:` label, so it has no workspace, agent or landing.
It is deliberate, such as work only the user can do, and not a fault. Remit
leaves it alone until `remit run` adopts it (ADR-0008); pickup never does.
_Avoid_: orphaned, stray, untracked

**Hold**:
A label on a specified task that keeps agents from picking it up until the user
removes it. Defer covers dated parking; hold covers "not until I say."
_Avoid_: parked, paused

**Plan**:
The single written account of how a piece of work will be built: the one
`Plan:` comment on a plan task, a task whose agent is plan. The build tasks it
creates depend on the plan task and hold only their own goal and criteria,
never a copy of the plan. A plan task's dependents start once it is approved,
not in review (ADR-0001). Approving it drops its bookmark: there is nothing to
land. An approved plan is not edited; a new plan task supersedes it. A plan
does not outlive its tasks; anything that must becomes a design doc backed by
ADRs.
_Avoid_: spec, proposal, design (for the temporary kind)

## Review

**In review**:
A task whose work is finished and waiting for approval. A task that depends on
it may already start (ADR-0001).
_Avoid_: submitted, pending

**Validating**:
The status between in review and approval, while a validate session checks
work against what it was meant to deliver (ADR-0005). Every epic is validated;
a task only when labelled `validate`. td has no such status, so it is
`in_review` plus the `validating` label.
_Avoid_: testing, QA, verifying

**Gap**:
A difference validation finds between what an epic was meant to deliver and
what was built. The user decides how each is closed: a fix task, or accepted
as is.
_Avoid_: failure, defect

**Approved**:
A task whose finished work a reviewer has accepted. Approval closes the task.
_Avoid_: reviewed, accepted, done

## Agents

**Agent**:
A named way of working, such as plan, build or validate, that a session starts
in. A task picks one with an `agent:<name>` label; otherwise an epic gets plan
and any other task build. Each harness maps it to its own agent or mode
(`adapter.<harness>.agents`). Older code and herdr still say "agent" for the
harness itself.
_Avoid_: role, mode, persona

**Session**:
One harness process (claude, opencode) working one task in its workspace. It
starts in one agent.
_Avoid_: instance, run, worker

**Agent tab**:
The multiplexer tab a session runs in, attached to one workspace.
_Avoid_: workspace, pane

## Work in version control

**Registered repo**:
A repository agents may work in. `remit pickup on` registers it. Tasks whose
bookmark lives in another repo name it with a `repo:` label.
_Avoid_: project, repo dir

**Workspace**:
A jj working copy and the bookmark it carries, created for one piece of agent
work. It lives exactly as long as its bookmark.
_Avoid_: worktree, herdr workspace

**Bookmark**:
The unit of work that lands. One or more tasks share a bookmark through a
`bookmark:` label, and it lands once the last of them is approved.
_Avoid_: branch, PR

**Stack**:
Bookmarks built one on top of another because each task depends on the task
below it. They land in order, bottom first.
_Avoid_: chain, train

**Proposed**:
A bookmark whose work has left the agent's hands as an open PR but has not
reached trunk.
_Avoid_: landed, submitted

**Landed**:
A bookmark whose work is on trunk, whether pushed directly or through a merged
PR.
_Avoid_: merged, shipped, done
