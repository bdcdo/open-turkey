# Open Turkey

Open Turkey is a command-line productivity blocker for Linux backed by a
`systemd` service. A **block** groups **sites** (domains) and **apps** (process
names) under one name. While a block is active, the daemon checks that
all enforcement layers remain in effect.

## Build

```bash
export PATH="/usr/local/go/bin:$PATH"
make build            # CGO_ENABLED=0 go build -o open-turkey ./cmd/open-turkey
sudo ./install.sh     # Build and install the binary, wrapper, sudoers rule, service and database
```

The pure Go SQLite driver `modernc.org/sqlite` lets us build without CGo.
Run `CGO_ENABLED=0 go build ./...` to build all packages and
`CGO_ENABLED=0 go test ./...` to run the tests.

## Architecture

- The entry point in `cmd/open-turkey/main.go` delegates to `cli.Execute()`.
- The Cobra CLI in `internal/cli/` manages blocks in `block.go` and implements
  `start`, `stop`, `unlock` and `status` in `control.go`.
- The four enforcement layers in `internal/blocker/` manage `/etc/hosts`,
  iptables, browser policies (Firefox, Chrome, Chromium and Brave) and process termination.
  Firefox shares `policies.json` with other tools, so Open Turkey records the
  `WebsiteFilter.Block` entries it adds in `/var/lib/open-turkey/firefox-policy-state.json`
  and removes only those. It never rewrites an invalid or unreadable policy file.
- The systemd service in `internal/daemon/` checks the layers every five seconds
  and reapplies missing rules after manual changes.
- The SQLite database in `internal/db/` uses WAL mode and stores data in
  `/var/lib/open-turkey/open-turkey.db`.
- The typing challenge in `internal/lock/` discourages impulsive deactivation.
  A block started with `--lock` must be unlocked before it can be edited or stopped.
  Its length must be from `MinLockChars` (1) to `MaxLockChars` (4000), below the
  4,095-character line limit of a Linux terminal. `ActivateBlock` rejects
  other values before saving. For lengths saved by older versions, `unlock` uses
  `lock.UsableLength` and keeps the block locked until the challenge succeeds.
- Every check that guards a write to `active_blocks` runs in the same SQLite
  statement or transaction as the write. `ActivateBlock` refuses empty blocks,
  `StopBlock` deletes only an unlocked row, and the site and app edits check the
  lock and deactivate a block they empty in one transaction. `unlock` ends the
  activation it checked through its `ActivationID`. If another terminal stopped
  or restarted the block during the challenge, the newer activation stays in effect.
- Commands use `RunE` and return errors. They never call `os.Exit`, which would
  skip `defer database.Close()`. `Execute` prints `Error: ...` and exits with
  status 1. A failed unlock challenge returns `errUnlockFailed`, which `Execute`
  prints without that prefix.

## System installation

`make install` copies everything outside the source directory. The executable
lives at `/usr/local/bin/open-turkey-bin`. The `open-turkey` wrapper uses
`exec sudo` with the rule in `/etc/sudoers.d/open-turkey`. The installer also
sets up `open-turkey.service` and the database under `/var/lib/open-turkey/`.
The installed program runs independently of the project directory.

## Commands

See [README.md](README.md) for full usage and examples.

- `block create|add-site|add-app|remove-site|remove-app|list|info|remove`
- `start [--lock]`, `stop`, `unlock`, `status`
