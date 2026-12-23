# Agents working on Remit

Read [ARCHITECTURE.md](ARCHITECTURE.md) for the design,
[CONTEXT.md](CONTEXT.md) for the vocabulary and [FEATURES.md](FEATURES.md)
for what Remit does and why. Use CONTEXT.md's terms exactly, and avoid the
words it lists under _Avoid_. The process for proposing a change is in
[CONTRIBUTING.md](CONTRIBUTING.md); this file holds the rules for doing one.

## Before starting

- **Feature gate.** A new feature, or a change to how an existing one behaves,
  needs an entry in FEATURES.md tied to a goal or principle before any work on
  it. If your task adds behaviour that FEATURES.md doesn't list, stop and block
  the task with the question rather than adding the entry yourself: the user
  decides what is a feature.
- **Tracking.** Public features and bugs are GitHub Issues on this repo. A td
  task that serves one carries the label `issue:<number>`; td holds only the
  steps agents take. Never create or edit a GitHub issue without the user's
  say-so.

## Where things go

One source of truth (ARCHITECTURE.md Principles):

| What                             | Where                               |
| -------------------------------- | ----------------------------------- |
| A term                           | CONTEXT.md                          |
| A feature and the goal it serves | FEATURES.md                         |
| A decision that meets ADR bar    | `docs/adr/NNNN-title.md`            |
| A user-facing design             | `docs/design/`                      |
| A plan                           | the `Plan:` comment on its td task  |
| A user-visible change            | CHANGELOG.md, under `## Unreleased` |

Write an ADR when a decision is hard to reverse, would surprise a reader, and
came from a real trade-off. Follow the existing ADRs' shape: `status`
front matter, the decision first, then Consequences and Revisit when. Never
edit an accepted ADR's decision; add an addendum or a new ADR that supersedes
it.

## Code

- Go, module `github.com/Buttars/kybern`. Binaries in `cmd/`, everything else
  in `internal/<package>`.
- jj is called directly through `internal/jj`. Every other external tool goes
  through its seam's package (`internal/td`, `internal/herdr`, `internal/gh`),
  never by shelling out from elsewhere (ADR-0004).
- A refusal or failure says why and names the command that resumes the work
  (_nothing stops silently_).
- Help text in `cmd/` is user documentation: update it with the behaviour.

## Verification

Run inside the dev shell (`nix develop`, or direnv), which provides jj and git
for the landing tests.

- Without asking: `gofmt -l .`, `go vet ./internal/<pkg>/...`, and the tests of
  the packages you changed: `go test ./internal/<pkg>/...`.
- Ask first: the full suite, `go test ./...`. CI runs it on every PR and push
  to master.
- Test logic: rules, state changes, refusals, parsing. Don't test the tools
  Remit drives; test the adapter code that calls them against a real binary
  where the package already does (`internal/testrepo`).
- Record in the handoff what you ran and its result, and what you did not run.

## Commits

This repo uses jj. Commit with `jj describe -m "..."` then `jj new`.

Conventional commits: `<type>(<scope>): <summary>`, imperative, at most 80
characters, no trailing period.

- **Types:** `feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `build`,
  `chore`. A cut feature is `chore`; a redesign is `feat`.
- **Scope:** the one `internal/` package or `cmd/` binary the change is about
  (`watchd`, `land`, `remit`), or `adr` for an ADR. Omit it when the
  change spans several.
- **Body:** omit it, except `Fixes #<number>` or `Refs #<number>` when the
  change serves a GitHub issue.
- One logical change per commit. A refactor never shares a commit with a
  behaviour change.
- A user-visible change adds its line to CHANGELOG.md in the same commit.
