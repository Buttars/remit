# Changelog

Changes a user would notice, newest first. Remit has no releases yet; versions
will follow semver once the first one ships.

## Unreleased

### Added

- State records its layout version in a `version` file. A newer remit
  migrates older state on start, under `locks/migrate.lock`, after copying it
  to `backup-<old version>/`. An older remit refuses state from a newer one,
  naming both versions, and watchd exits when the version changes so its
  service restarts it on the new binary.
- `remit config show`, `get`, `set` and `unset` read and change settings,
  showing the layer each value comes from.
- `remit run` adopts a task started with td directly, outside a workspace: it
  gets a workspace and session as usual, and a comment naming the session that
  had started it. Refused while the main checkout has uncommitted changes.
  Pickup never adopts. `remit status` lists such tasks as `outside remit`.
- watchd tells the agent when its PR conflicts with trunk, once per PR head,
  with the steps to rebase, resolve and push. It never rebases or pushes
  itself.

### Changed

- **Settings move to `~/.config/remit/`.** Remit reads `config.toml`, yours,
  and `local.toml`, which `remit config set` and `unset` and `remit pickup`
  write; `[repos.NAME]` tables hold one repo's own settings
  (`remit help config`). `ai-ws.*` jj keys, `~/.config/ai-ws/config.json`,
  `HERDR_AGENT` and `AI_WS_CHECK_INTERVAL`/`AI_WS_WATCH_INTERVAL` no longer
  configure anything: the harness is `adapters.harness`, agents are
  `adapter.HARNESS.agents`, and `ai-ws.max-agents` is `max-sessions`.
  `remit doctor` names each leftover with the command that sets it.
- A config file that doesn't parse stops every command but `remit doctor` and
  `remit config`, naming the file and line. watchd does nothing until it
  parses, and notifies once.
- `remit doctor` checks the config: unknown keys with the closest known one,
  values of the wrong type or out of range, unknown adapters, repos whose path
  is missing or shared, and, as a note that doesn't fail it, a `local.toml`
  value overriding `config.toml`'s.
- `adapters.environment` chooses which of direnv and devenv are allowed in new
  workspaces.
- `remit status [WORK] [--json]` shows state only, one row or all, and drops
  its FLAGS column. What it flagged is now a `remit doctor` finding with its
  fix: an open PR with no session, closed work that hasn't landed, a stale
  workspace, and an unfinished task whose bookmark has no workspace.
- `remit doctor` opens with the context it resolved: the repo, its adapters,
  the GitHub account the repo is handled as, and Remit's version. It reports
  an account it can't resolve or gh has no token for. `--json` prints
  `{context, findings}` instead of a bare array of findings.
- td-review is folded into remit, and its binary is gone. `remit diff [WORK]`
  opens a bookmark's diff, `remit session go [WORK]` focuses its session, and
  `remit approve [WORK…] [--all] [-m TEXT]` approves every in-review task on
  each bookmark, the workspace's own by default. Outside a workspace it picks
  bookmarks, not tasks, and `--all` takes every in-review bookmark. td's close
  hook is `remit internal hook closed`. Point `TD_REVIEW_COMMAND`,
  `TD_GO_COMMAND` and `TD_CLOSE_HOOK` at these commands.
- Every stop state names what resumes it: an agent gone, a failed pickup and a
  rejection whose agent is gone name `remit run`, needs-info comments name the
  field to add, and a rejection in an unregistered repo names how to register
  it. `remit run`, `land` and `session tell` warn when watchd isn't running,
  and `remit doctor` reports it.
- `remit session go` on a task without a bookmark says whether it hasn't started,
  is being worked outside remit, or was finished outside it, and what to run.
  `remit run` refusals name the command that gets the task going.
- `remit doctor` no longer reports a task in review without a bookmark: it is
  work finished outside remit, and approval already handles it.
- The CLI is `remit`. Its commands are `run`, `land`, `done`, `prune`,
  `pickup`, `status`, `doctor`, `log`, `watchd`, `session tell`,
  `task verdict` and `task reply`. Wherever a command takes WORK, you can give
  a task ID or a bookmark name. Flags can go anywhere, and free text goes in
  `-m`. Errors go to stderr prefixed `remit:`, and a usage error exits 2.
  `remit help` lists the commands by journey stage.
- Validate sessions give their verdict with `remit task verdict`, and replies
  on a PR use `remit task reply`. Both act on the session's own task.
- watchd is the only landing path: approval queues the bookmark and watchd
  lands it. `ai-ws land` remains as the recovery command a refused landing
  names.
- A landed workspace is removed at once. The handoff replaces the session
  summary agents wrote before their workspace closed.
- Restarting a task resumes its harness session where the harness can, and a
  tab the user closed is never reopened.
- Landing deletes the bookmark's branch from the remote.
- `ai-ws land` refuses a bookmark while any of its tasks is not approved. A
  refusal the agent must fix asks it to fix and hand off, and tells the user
  to run `ai-ws land`; agents no longer land their own work.
- A new workspace's dev shell is allowed only when its `.envrc` and devenv
  files match trunk. Otherwise the session is told it isn't loaded and why, and
  `remit doctor` names the allow command for you to run once you've read them.

### Deprecated

- `ai-ws` still runs its old commands for one release. It prints the `remit`
  command to use instead.

### Removed

- `ai-ws whoami`. `remit doctor` shows the account in its context header.
- `ai-ws NAME`, the workspace without a task. Work starts from a task.
- The agent GitHub account (`agent-exec`, `agent_token_files`).

### Fixed

- A PR remit opens for a bookmark with several commits is titled with its
  oldest commit's subject, as a single-commit PR already was, instead of the
  bookmark name. Its body still lists the commits.
- A bookmark whose commits change no files, as a task that only changed td
  leaves it, lands as a no-op: no push or PR, its bookmark and workspace go,
  and the bookmarks stacked on it land. It used to fail to push forever.
- A session in a workspace with both `.envrc` and `devenv.nix` starts. Its tab
  now carries devenv's hook guard, so an allowed `devenv.nix` no longer starts
  a nested `devenv shell` that loses the session command. A failing
  `devenv allow` no longer refuses the launch there, since direnv loads the
  shell; it failed whenever the `devenv` on PATH was a flake wrapper.
- A session in a workspace whose dev shell is devenv starts when devenv's
  shell hook is on. The hook started a nested `devenv shell` at the tab's first
  prompt, and the session command was lost to it. The session now runs in
  `devenv shell` itself.
- A tab herdr restored after a reboot no longer stays open beside its
  task's relaunched agent: opening an agent tab closes any tab with the same
  label, and removing a workspace closes all of them.
- Landing targets trunk's own bookmark, not a merged one beside it.
- watchd writes its own errors to the debug log.
- A state record that does not parse is skipped instead of stalling watchd
  for every repo, and `ai-ws doctor` reports its path.
- watchd stopped part way through a step finishes it when it restarts. A
  launch no longer leaves an orphan workspace or a `-2` sibling, a validation
  is never stuck labelled `validating`, a merge always records the landing and
  removes the branch, and a needs-info label always comes with its comment.
  A notice or message may repeat after a restart, but none is lost.
