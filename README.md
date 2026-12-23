# Remit

Hand a backlog to coding agents and spend your attention only on intent and
judgement. You write tasks and approve results; Remit starts a session on
each task in its own jj workspace, stacks dependent work, returns rejections,
validates the result and lands what you approve as a PR or a push to trunk.

The CLI is `remit`; `ai-ws` still runs the same commands for one release and
prints the `remit` command to use instead. The design is in
[ARCHITECTURE.md](ARCHITECTURE.md), the vocabulary in
[CONTEXT.md](CONTEXT.md), and the decisions in [docs/adr](docs/adr).

## Requirements

Remit runs on Linux or macOS and drives these tools from `PATH`:

| Tool                                                     | For                                         |
| -------------------------------------------------------- | ------------------------------------------- |
| [jj](https://jj-vcs.github.io/jj/)                       | workspaces, bookmarks, stacks               |
| [td](https://github.com/Buttars/td), `nix` branch (fork) | tasks; the fork adds the hooks Remit needs  |
| [herdr](https://herdr.dev)                               | the tabs sessions run in                    |
| [gh](https://cli.github.com/), logged in                 | PRs, reviews and checks                     |
| claude or opencode                                       | the agent harness                           |
| diffnav, fzf                                             | `remit diff`'s viewer and the pickers       |
| direnv, devenv (optional)                                | trusted dev shells in new workspaces        |

Repos must use jj with a GitHub remote, and `trunk()` must resolve.

## Install with Nix

The flake exposes the package (`package.nix`). The
[nix-config](https://github.com/Buttars/nix-config) `ai` capability shows a
full home-manager setup: environment, config file and the watchd service.

## Install without Nix

1. Install the binary and td:

   ```sh
   go install github.com/Buttars/kybern/cmd/remit@latest
   git clone -b nix https://github.com/Buttars/td && (cd td && go install .)
   ```

2. Point td's hooks at Remit in your shell profile:

   ```sh
   export TD_SEND_COMMAND="remit run --no-focus"
   export TD_REVIEW_COMMAND="remit diff"
   export TD_GO_COMMAND="remit session go"
   export TD_CLOSE_HOOK="remit internal hook closed"
   export HERDR_AGENT=opencode   # or claude (the default)
   ```

3. Write `~/.config/ai-ws/config.json`, mapping each agent to how each harness
   starts it:

   ```json
   {
     "agents": {
       "plan": {
         "claude": { "args": ["--permission-mode", "plan"] },
         "opencode": { "agent": "plan", "args": [] }
       },
       "build": {
         "claude": { "args": ["--permission-mode", "default"] },
         "opencode": { "agent": "build", "args": [] }
       },
       "validate": {
         "claude": { "args": ["--permission-mode", "default"] },
         "opencode": { "agent": "build", "args": [] }
       }
     }
   }
   ```

4. Run watchd as a user service. On systemd:

   ```ini
   # ~/.config/systemd/user/ai-ws-watchd.service
   [Unit]
   Description=ai-ws watchd

   [Service]
   ExecStart=%h/go/bin/remit watchd
   Environment=HERDR_AGENT=opencode
   Environment=PATH=%h/go/bin:/usr/local/bin:/usr/bin:/bin
   Restart=on-failure

   [Install]
   WantedBy=default.target
   ```

   ```sh
   systemctl --user enable --now ai-ws-watchd
   ```

   Make sure the service's `PATH` reaches every tool above.

5. Check the setup: `remit doctor` in a repo lists anything missing.

Release binaries are planned (see the roadmap in ARCHITECTURE.md).

## Use

In a jj repo with td initialised (`td init`):

```sh
td create "Add a health check" --type task \
  -d "Expose /healthz" --acceptance "GET /healthz returns 200; go test passes"
remit run <id>         # start a session on it now
remit pickup on        # or let watchd start sessions on specified tasks itself
```

Review with `remit diff <id>` (or `d` in td monitor) and approve with
`remit approve <id>`; watchd lands the bookmark. `remit status` shows every
workspace, its tasks, session, PR and CI. `remit help` covers the rest.

## Development

```sh
nix develop --command go test ./...
```

The landing tests drive real jj and git, which the dev shell provides.
[CONTRIBUTING.md](CONTRIBUTING.md) covers proposing and landing a change, and
[CHANGELOG.md](CHANGELOG.md) what has changed.
