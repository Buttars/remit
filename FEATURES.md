# Features

Every feature Remit has, grouped by what the user is doing when they use it.
Each one says which goal or principle in [ARCHITECTURE.md](ARCHITECTURE.md)
it serves.

**A new feature needs an entry here, tied to a goal, before any work on it
starts.** A feature that serves no goal is cut.

Status:

- **keep**: stays as it is.
- **merge**: combined with another feature.
- **redesign**: stays, but its shape changes. Command names, config keys and
  state belong to the CLI, config and state designs in `docs/design/`.
- **cut**: removed.
- **new**: not in ai-ws; added by Remit.

Goals and principles are referred to by name: _many agents_, _intent and
judgement_, _keep moving_ (ADR-0001), _swappable tools_, _nothing stops
silently_, _contract ships_, _one source of truth_, _one pattern_.

## Write intent

| Feature                                                       | Status   | Serves                 | Notes                                                                                     |
| ------------------------------------------------------------- | -------- | ---------------------- | ----------------------------------------------------------------------------------------- |
| Specified tasks: goal and acceptance criteria                 | keep     | intent and judgement   | A plan task needs only a goal                                                             |
| `agent:NAME` label; default plan for epics, build otherwise   | keep     | intent and judgement   |                                                                                           |
| Plan tasks: one `Plan:` comment, dependents wait for approval | keep     | one source of truth    | ADR-0001 addendum                                                                         |
| `hold` label and td defer                                     | keep     | intent and judgement   |                                                                                           |
| `needs-info` label and comment on unspecified tasks           | keep     | nothing stops silently | Applied only under pickup; `doctor` reports unspecified tasks regardless. Help to correct |
| `validate` label on a task                                    | keep     | intent and judgement   | Label naming belongs to the CLI design                                                    |
| Epics: outcomes as acceptance criteria                        | keep     | intent and judgement   |                                                                                           |
| `repo:` label for a bookmark in another repo                  | redesign | many agents            | Resolved through registered repos, not `~/Projects` or basenames                          |
| Workspace without a task (`ai-ws NAME`)                       | cut      | —                      | Work starts from a task. Unknown commands become errors                                   |

## Run work

| Feature                                                                    | Status   | Serves                 | Notes                                                                               |
| -------------------------------------------------------------------------- | -------- | ---------------------- | ----------------------------------------------------------------------------------- |
| `ai-ws task ID` with `--on`, `--no-focus`, `--force`                       | keep     | many agents            | Flags before or after the ID, for td's hook                                         |
| Refusals for unstartable and not-ready tasks, naming the reason            | keep     | nothing stops silently |                                                                                     |
| Adopt an unmanaged task with `remit run`                                   | keep     | nothing stops silently | ADR-0008. Never through pickup; refused while the main checkout has changes         |
| Bookmark naming from the task title                                        | keep     | many agents            |                                                                                     |
| Opening prompt, naming the plans to read                                   | keep     | one source of truth    |                                                                                     |
| Session started in its agent (harness settings, opencode session creation) | keep     | swappable tools        | Moves into the harness adapter                                                      |
| Harness choice (`$HERDR_AGENT`: claude or opencode)                        | redesign | swappable tools        | A setting in the config design, not an env var                                      |
| Agent tabs in a named herdr workspace (`ai-ws.herdr-workspace`)            | redesign | swappable tools        | A multiplexer adapter setting, not a herdr-specific key                             |
| Resume a task's harness session on restart                                 | redesign | intent and judgement   | New `resume` capability: record the session ID; resume when known, else start fresh |
| Unattended pickup: eligibility, priority order, slots per repo             | keep     | many agents            |                                                                                     |
| Stacking on dependencies in review                                         | keep     | keep moving            |                                                                                     |
| direnv and devenv allowed in new workspaces                                | keep     | intent and judgement   | Reviewed in the trust model                                                         |
| Message queue and `ai-ws tell`                                             | keep     | intent and judgement   |                                                                                     |
| Agent-gone blocking                                                        | keep     | nothing stops silently | A closed tab is never reopened                                                      |
| Rejected task relaunched when its session is gone                          | cut      | —                      | Blocked instead; the user restarts it, resuming the session                         |
| Rebase conflict detection and blocking                                     | keep     | nothing stops silently |                                                                                     |
| Reaching a session: focus its tab, message it, read its screen and status  | redesign | swappable tools        | One group of commands; the task-agent skill uses them instead of raw herdr calls    |

## Review

| Feature                                                                 | Status   | Serves               | Notes                                                        |
| ----------------------------------------------------------------------- | -------- | -------------------- | ------------------------------------------------------------ |
| Diff of a bookmark's own commits (`td-review ID`)                       | merge    | intent and judgement | Into ai-ws                                                   |
| Picker of bookmarks in review                                           | merge    | intent and judgement | Into ai-ws                                                   |
| `td-review approve [--all]`, warning before approving a validating task | merge    | intent and judgement | Into ai-ws                                                   |
| Task validation: stacked workspace, validate session, pass or fail      | keep     | intent and judgement | ADR-0005. Validate sessions may respawn                      |
| Epic validation on the top of its stack                                 | keep     | intent and judgement |                                                              |
| Validation verdicts (`validate pass/fail/gap/steered`)                  | redesign | intent and judgement | Three endings for epics; the CLI design settles the verdicts |
| `validating` marker                                                     | keep     | swappable tools      | Status naming belongs to the CLI design                      |

## Steer

| Feature                                                               | Status | Serves               | Notes |
| --------------------------------------------------------------------- | ------ | -------------------- | ----- |
| Rejection comments returned to the build session                      | keep   | intent and judgement |       |
| Gap report, epic blocked, steering in the validate session's tab      | keep   | intent and judgement |       |
| Fix tasks created after steering; fresh revalidation of every outcome | keep   | intent and judgement |       |

## Land

| Feature                                                                       | Status   | Serves                 | Notes                                                                                     |
| ----------------------------------------------------------------------------- | -------- | ---------------------- | ----------------------------------------------------------------------------------------- |
| Approval queues the landing; watchd lands it                                  | redesign | intent and judgement   | The only landing path. watchd becomes required; the inline landing in the close hook goes |
| `ai-ws land NAME`                                                             | redesign | nothing stops silently | Recovery only: the command a refused landing names                                        |
| PR mode and push mode (`ai-ws.land`)                                          | keep     | intent and judgement   |                                                                                           |
| Advance over commits past the bookmark; Freshen a stale workspace             | keep     | nothing stops silently |                                                                                           |
| Rebase conflict reverted and reported                                         | keep     | nothing stops silently |                                                                                           |
| Waiting bookmarks land after their parent                                     | keep     | keep moving            |                                                                                           |
| PR comments, failing checks and merge conflicts relayed to the session        | keep     | intent and judgement   | watchd only detects a conflict and tells the agent; the agent rebases and resolves it     |
| `<!-- ai-ws -->` marker and `ai-ws reply`                                     | keep     | intent and judgement   |                                                                                           |
| Merge handling; PR closed without merging; following a PR after its workspace | keep     | keep moving            |                                                                                           |
| Approved plan drops its bookmark                                              | keep     | one source of truth    |                                                                                           |
| Session summary before the workspace closes                                   | merge    | one source of truth    | Into the handoff, which must cover decisions and anything left undone. No 20-minute wait  |
| Agent GitHub account (`agent-exec`, `agent_token_files`, account detection)   | cut      | —                      | Unused. The marker already separates agent comments                                       |

## Recover

| Feature                                                         | Status   | Serves                 | Notes                                                                      |
| --------------------------------------------------------------- | -------- | ---------------------- | -------------------------------------------------------------------------- |
| Restart a blocked task with `ai-ws task ID` or td monitor's `W` | keep     | nothing stops silently | Resumes the session when the harness can                                   |
| `ai-ws done NAME`: finish one workspace                         | keep     | intent and judgement   | Stays separate from prune                                                  |
| `ai-ws prune`: sweep finished workspaces                        | keep     | intent and judgement   | watchd's prune also handles deleted bookmarks                              |
| Automatic removal after landing, and automatic prune            | redesign | intent and judgement   | Two per-repo settings, both on by default                                  |
| `ai-ws doctor`: every finding, with a fix                       | redesign | nothing stops silently | Owns every finding, including status's flags and the resolved GitHub login |

## Operate

| Feature                                                             | Status   | Serves                 | Notes                                              |
| ------------------------------------------------------------------- | -------- | ---------------------- | -------------------------------------------------- |
| `ai-ws status`: what is running                                     | redesign | many agents            | State only, flags move to `doctor`; gains `--json` |
| `ai-ws whoami`                                                      | merge    | —                      | Into `doctor`                                      |
| `remit --version` and the version in the `doctor` header            | new      | nothing stops silently | Built in from the release tag (versioning design)  |
| `ai-ws pickup on\|off`                                              | keep     | many agents            |                                                    |
| `ai-ws watchd`                                                      | keep     | many agents            | Required for landing                               |
| `ai-ws log [-f]` and the debug log                                  | keep     | nothing stops silently | Must include watchd's own errors                   |
| Notifications                                                       | keep     | nothing stops silently |                                                    |
| td monitor keybinds (`d`, `o`, `W`) and the Enter-to-continue pause | keep     | intent and judgement   | td calls ai-ws through its hooks                   |
| Per-repo login resolution                                           | keep     | swappable tools        | Several gh accounts                                |
| `td-review` as a separate binary                                    | merge    | one pattern            | Into ai-ws                                         |
| Plumbing commands (`session-exec`, `watchd`, td hook entry points)  | redesign | one pattern            | A hidden `internal` group, out of the main help    |
| Config across jj keys, config.json, env vars, Nix and labels        | redesign | one pattern            | The config design                                  |
| State keyed by repo basename; markers that never expire             | redesign | one source of truth    | The state design and registered repos              |
