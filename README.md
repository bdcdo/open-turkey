# Open Turkey

A command-line productivity blocker for Linux, backed by a `systemd` service.

Open Turkey is an open-source, Linux-native alternative to [Cold Turkey](https://getcoldturkey.com/): it blocks distracting websites and applications and keeps them blocked, even against your own attempts to undo it on impulse. Where Cold Turkey is paid and centered on Windows/macOS, Open Turkey is free, built in Go, and designed around the way Linux actually enforces policy.

It organizes blocking into **blocks** — named groups of:

- **Sites** (domains, e.g. `youtube.com`)
- **Apps** (process names, e.g. `discord`, `telegram-desktop`)

When you **activate** a block, a daemon continuously ensures the blocking layers stay applied.

## How it works — 4 enforcement layers

Open Turkey doesn't rely on a single, easily-bypassed mechanism. Each active block is enforced on four independent layers, and a `systemd` daemon re-applies them every 5 seconds if anything is tampered with:

1. **`/etc/hosts`** — resolves blocked domains to `0.0.0.0` (affects every program, not just browsers).
2. **Firewall (iptables)** — blocks network connections to the blocked sites.
3. **Browser enterprise policies** — managed `URLBlocklist`/`WebsiteFilter` policies for Firefox, Chromium, Google Chrome and Brave. The user cannot disable these from inside the browser, not even in private/incognito mode.
4. **Process kill** — terminates blocked apps that are running (SIGKILL).

Because the hosts and firewall layers act below the browser, blocking works even for browsers installed via Snap or Flatpak (where the system-wide browser policy file may not be read).

## Installation

Prerequisites:

- Linux with `systemd`
- `iptables` available
- Go (to build), at `/usr/local/go/bin` or otherwise on your `PATH`

Recommended:

```bash
sudo ./install.sh
```

This:

- compiles the binary (`CGO_ENABLED=0`, pure-Go SQLite via `modernc.org/sqlite`)
- installs `open-turkey` (a wrapper) and `open-turkey-bin` (the real binary) into `/usr/local/bin`
- adds a rule in `/etc/sudoers.d/open-turkey` so it runs without a password prompt
- installs and starts the `systemd` service `open-turkey.service`
- creates the database at `/var/lib/open-turkey/open-turkey.db`

The installed program is independent of the source directory — once installed, you can remove the project folder and it keeps working.

## Concepts

- **Block**: a set of sites/apps you want to block together.
- **Active**: a block that is currently in effect (the system is enforcing it).
- **Lock (`--lock`)**: when enabled, prevents deactivation via `stop` and freezes the lists of sites and apps. The only way to deactivate a locked block is `unlock`, which requires completing a typing challenge — deliberate friction to outlast an impulse.

## Commands

### 1) Create and configure a block

```bash
open-turkey block create social-media
open-turkey block add-site social-media instagram.com x.com facebook.com
open-turkey block add-app  social-media discord telegram
```

Show details:

```bash
open-turkey block info social-media
```

List all blocks:

```bash
open-turkey block list
```

### 2) Activate / deactivate

Activate:

```bash
open-turkey start social-media
```

Activate with a lock:

```bash
open-turkey start social-media --lock
```

The unlock challenge has 300 random characters by default. Choose another length from 1 to 4000 with `--lock-chars`:

```bash
open-turkey start social-media --lock --lock-chars 500
```

The maximum keeps the challenge within the 4,095 characters a Linux terminal accepts on one line. If a block was locked by an older version with a length outside this range, `unlock` keeps the block locked and asks for 300 characters instead of a length of zero or less, or 4000 instead of a longer one.

Show status:

```bash
open-turkey status
```

Deactivate (only if not locked):

```bash
open-turkey stop social-media
```

Unlock a locked block (this also **deactivates** it):

```bash
open-turkey unlock social-media
```

A wrong answer keeps the block active and locked and exits with status 1. If another terminal stops and starts the block again while you type, the old challenge no longer deactivates it, and the new activation, with its own lock, stays in effect.

### 3) Editing a block's lists

Remove a domain from a block:

```bash
open-turkey block remove-site social-media instagram.com
```

Notes:

- If the block is **active and unlocked**, Open Turkey re-applies the layers immediately. Removing the last site or app deactivates the empty block.
- If the block is **active and locked**, you **cannot** add or remove sites or apps, even the last entry. Run `open-turkey unlock <block>` first (which deactivates it), make your changes, then activate again.

Remove an app (process) from a block:

```bash
open-turkey block remove-app social-media discord
```

Remove an entire block (must be inactive):

```bash
open-turkey block remove social-media
```

## Firefox policies shared with other tools

Firefox reads a single `/etc/firefox/policies/policies.json`, which system administrators and other tools may also use. Open Turkey adds its patterns to `WebsiteFilter.Block` and records them in `/var/lib/open-turkey/firefox-policy-state.json`. When a block stops, it removes only the entries recorded there and leaves every other policy, `Block` entry and `Exceptions` list in place. If the file is not valid JSON or cannot be read, Open Turkey reports an error and leaves it untouched; the other layers keep working.

Limits:

- An entry that was already in `Block` stays when the block stops, because Open Turkey did not add it. Entries written by versions before this record existed are not removed automatically; delete them by hand.
- If someone else adds an entry identical to one Open Turkey added, without adding a second copy, it is removed when the block stops.
- An `Exceptions` entry written by someone else can allow a blocked site in Firefox. The other layers still apply.
- Rewriting the file normalizes its formatting and key order.

## Service (daemon) and logs

The daemon is managed by `systemd`:

```bash
systemctl status open-turkey
systemctl restart open-turkey
journalctl -u open-turkey -f
```

## Uninstall

```bash
sudo make uninstall
```

## License

MIT — see [LICENSE](LICENSE).
