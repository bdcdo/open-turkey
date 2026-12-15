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
  `/var/lib/open-turkey/open-turkey.db`. See [Database access](#database-access).
- `add-site`, `remove-site`, `add-app` and `remove-app` normalize their
  arguments (domains with `NormalizeDomain`, process names by trimming spaces
  and lowercasing),
  drop repeats and reject an argument that is empty after normalization, such
  as `https://`, with an error that quotes it. No enforcement layer can block an
  empty value. `add-site` and `add-app` skip values the block already has and
  list them.
- `cmd/fix-domains` normalizes domains saved before `add-site` normalized them.
  It deletes a site whose normalized domain its block already has, and a site
  that names no host, which every layer skips. It warns for each of the latter
  and stops an active block this leaves empty. Every enforcement layer
  normalizes domains again, so active blocks need no refresh and the sites of a
  skipped locked block stay blocked.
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

## Database access

The CLI, the daemon and `fix-domains` open the same file from separate
processes. Keep each item below true, and keep a test for it in
`internal/db/concurrency_test.go` or `internal/db/db_test.go`:

- [x] Program code opens the database only through `db.OpenDB`. Settings go in
  the connection string, never in `conn.Exec("PRAGMA ...")`, because
  `database/sql` keeps a pool and a PRAGMA reaches only one connection.
- [x] Every pooled connection has `foreign_keys` on (for `ON DELETE CASCADE`),
  `busy_timeout` set and WAL mode.
- [x] A writer waits for another process's write lock for up to
  `defaultBusyTimeout` (5 s), then fails with "database is locked".
- [x] Every transaction starts with `BEGIN IMMEDIATE` (`_txlock=immediate`).
  The edits read the lock state before they write, and a deferred transaction
  fails at once with `SQLITE_BUSY` when another process wrote in between.
- [x] `fix-domains` skips each locked block with one warning instead of
  stopping at the first one, normalizes the rest in one transaction, reports
  the counts and closes the database before it exits.
- [x] A block holds each site and app once. The unique indexes
  `idx_sites_block_domain` and `idx_apps_block_process` enforce it for every
  writer and serve the lookups by `block_id`. When one is missing, `OpenDB`
  runs one transaction on older databases. It deletes blank sites and apps
  and repeated rows, keeping the oldest, and saves process names trimmed and
  in lowercase. It then creates both indexes and drops the older
  `idx_sites_block_id` and `idx_apps_block_id`. The process layer compares
  names in lowercase, so a block, locked or not, blocks the same things. The
  migration never changes an activation or its lock.

Known limits:

- The migration lowercases stored process names with SQLite's `lower()`,
  which changes only ASCII letters, while `add-app` lowercases every letter.
  A stored name with a non-ASCII capital keeps it and still blocks the same
  process, but `remove-app` cannot remove it and `add-app` can save it a
  second time in lowercase.

- Reads that span several queries (`GetBlock`, `GetActiveBlocks`,
  `GetActiveEnforcement`) do not use a transaction, so a concurrent edit can
  make one result mix two states. The daemon corrects this on its next pass
  five seconds later.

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
