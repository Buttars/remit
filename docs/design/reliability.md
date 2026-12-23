# Reliability standard

Status: accepted 2026-12-09.

watchd runs unattended and lands work, so it has to survive being stopped at
any moment. This document sets what that means and lists where today's code
falls short.

## Rules

1. **Nothing that matters lives in memory.** Everything watchd needs to
   carry on is in state ([state.md](state.md)) or in the tools it drives. A
   restart at any moment loses nothing. At worst a notice repeats once.
2. **Every handler is idempotent.** Each side effect is either detectable when
   the handler runs again, or recorded before it happens. Delivery is at least
   once: a message or relay may repeat after a crash, but none is lost, and a
   crash never leaves work stuck in a state no handler picks up again.
3. **One bad record stalls nothing.** A record that doesn't parse is skipped,
   and `remit doctor` reports it with its path. Every other record, and every
   other repo, carries on.
4. **Nothing stops silently.** Every stop state names the command that resumes
   it, or the decision the user has to make
   ([cli.md](cli.md#output-and-errors)). That applies to block reasons,
   refusals and notifications alike.
5. **watchd is supervised.** It runs as a service that restarts on failure
   (the Nix module's `watchd.enable`, or the README's unit file). One
   instance runs per user, through its lock. A command that queues work for
   watchd warns when watchd isn't running, and `remit doctor` reports it.

Records are written to a temporary file and renamed (state.md), so a crash
never leaves half a record.

## Stop states

| Stop                                     | Names                                                         |
| ---------------------------------------- | ------------------------------------------------------------- |
| Agent gone (tab closed, session exited)  | `run: remit run WORK`                                         |
| Pickup failed to start a session         | `run: remit run WORK`                                         |
| Rebase conflict in a dependent           | to the session: fix and hand off; user: `remit run WORK`      |
| Rejected while the session is gone       | `run: remit run WORK`                                         |
| Rejected in a repo that isn't registered | `run: remit repo add PATH`                                    |
| Needs info                               | `decide:` the field to fill in                                |
| Landing refused                          | `run: remit land WORK`, after the named fix                   |
| Waiting on a parent                      | nothing; it lands after the parent                            |
| PR closed without merging                | `decide:` reopen it, or `remit done WORK`                     |
| Workspace kept after landing             | `run: remit done WORK`                                        |
| Gaps found by epic validation            | `decide:` steer in the validate session's tab                 |
| Validate session died                    | nothing; watchd starts a new one                              |
| watchd not running                       | `run: systemctl --user start remit-watchd`, or `remit watchd` |
| A corrupt record                         | `decide:` the path, from `remit doctor`                       |

## From today

These break the rules today. Each is a task.

- **Commands the table names that don't exist yet.** Until `remit repo add`
  ships, a rejection in an unregistered repo names `remit pickup on` in that
  repo, which registers it. Until the service is renamed, watchd not running
  names `systemctl --user start ai-ws-watchd`.
- **No service ships.** The README documents a hand-written systemd unit; the
  Nix module doesn't exist yet.
