# The server side

`sgp` talks to the webspace through a single PHP file, the helper
(`sgp.php`). This page covers installing, placing, updating and securing it,
working with several users, and troubleshooting.

- [What the helper is](#what-the-helper-is)
- [First install](#first-install)
- [Where to put it: jail and roots](#where-to-put-it-jail-and-roots)
- [The data dir](#the-data-dir)
- [HTTPS](#https)
- [Versions and updates](#versions-and-updates)
- [Keys and multiple users](#keys-and-multiple-users)
- [Server trash and restore](#server-trash-and-restore)
- [Limits, firewalls and request mode](#limits-firewalls-and-request-mode)
- [Symlinks](#symlinks)
- [Security](#security)
- [Troubleshooting](#troubleshooting)

## What the helper is

The helper is one self-contained PHP file. It lists and hashes files, streams
downloads, writes uploads atomically with a compare-and-swap check (a file is
only replaced if it still has the content sgp expects), checks PHP syntax
before replacing files, and keeps a journal, locks and a trash of replaced
files.

Requirements on the server:

| Requirement | Notes |
|---|---|
| PHP 7.4 or 8.x | |
| `ext-openssl` and `hash_hkdf` | Required. Without openssl the helper answers `SGP-NO-OPENSSL` and sgp reports `helper: PHP extension openssl is missing on the server`. |
| zlib | Optional (compression). |
| `token_get_all` with `TOKEN_PARSE` | Optional, enables server-side PHP lint. |
| `symlink()` / `readlink()` | Optional, needed to push symlinks. |
| HTTPS | Required unless `helper.allow_http` is set (testing only). |

`sgp info` shows what the server offers:

```
helper     0.5.0 (protocol 1, local 0.5.0)
php        8.2.12 on Linux, Apache
jail       /var/www/web123/htdocs
data dir   .sgp-data-7f3a9c01
root       shop/app
limits     post_max_size 64.0MB, upload_max_filesize 64.0MB, memory_limit 256.0MB, max_execution_time 30s
features   lint true, zlib true, exec false, set_time_limit true, symlink true
```

## First install

1. Create the working copy. This writes `.sgp/config.yaml`, a fresh secret in
   `.sgp/secret` and the rendered helper `.sgp/sgp.php`:

   ```sh
   sgp init ~/work/shop --url https://example.com/sgp.php --root shop/app
   ```

   Relevant flags: `--url`, `--root` (subtree relative to the jail),
   `--helper-root` (absolute jail, see below), `--key-id` (default `$USER`),
   `--secret-file` / `$SGP_SECRET` (use an existing secret),
   `--allow-http` (testing only), `--force` (overwrite an existing config).

2. Put `.sgp/sgp.php` on the server so that it answers at `remote.url`.
   Either upload it by hand (FTP client, hoster file manager), or add an
   `ftp:` section to the config (see [configuration.md](configuration.md#ftp))
   and run:

   ```sh
   sgp helper install      # password from $SGP_FTP_PASSWORD or prompted
   ```

   `sgp helper install` uploads under a temporary name, renames it into place
   and checks that the helper answers. It is meant for the first install and
   for repairing a missing or broken helper; upgrade a working helper with
   `sgp helper update`.

   You may rename the file (e.g. to something inconspicuous); the URL just has
   to point to it. `sgp helper install` uses the file name from `remote.url`.

3. Check and fetch:

   ```sh
   cd ~/work/shop
   sgp info       # connection, versions, jail, limits
   sgp probe      # optional: firewall/proxy check
   sgp pull
   ```

`.sgp/sgp.php` contains the secret in clear text. Never commit it, share it
or leave copies on the server outside the intended location.

`sgp helper render` writes the helper again from the current config and
secret (`-o file`, or `-o -` for stdout), e.g. after changing `helper.*`
settings when you deploy by hand. It works offline: if `helper.data_dir` is
missing from the config, it takes `SGP_DATA_DIR` from the existing
`.sgp/sgp.php`; without either it fails.

## Where to put it: jail and roots

Two settings decide which files sgp works on:

| Setting | What it is |
|---|---|
| `helper.root` | The **jail**: absolute path on the server the helper may access. Empty (default) = the directory that contains `sgp.php`. Baked into the helper. |
| `remote.root` | The subtree **within the jail** this working copy mirrors, relative. Empty = the whole jail. Only in your config. |

The helper refuses any path outside the jail. `sgp info` prints the jail as
the server sees it (`jail` line, the resolved absolute path) and the
configured `root`; use it to find the absolute paths of your webspace.

Typical case: the helper sits where you want to sync, or above it.

```
/var/www/web123/htdocs/            <- sgp.php here: jail
/var/www/web123/htdocs/shop/app/   <- remote.root: shop/app
```

**Syncing a folder above the document root.** The web server can only reach
files below the document root, but the helper can access more. Say the
document root is `/foo/bar` (sgp.php lives there) and your working copy should
cover `/foo` with `bar` as a subdirectory. Set the jail to the absolute server
path of `foo`:

```yaml
remote:
  url: https://example.com/sgp.php
  root: ""                   # the whole jail
helper:
  root: /var/www/web123/foo  # absolute path of foo, as shown by sgp info
```

or at init time: `sgp init --helper-root /var/www/web123/foo --root ""`.
To find the absolute path, deploy the helper with the default jail first and
look at the `jail` line of `sgp info` (that is the docroot, `.../foo/bar`).
Then set `helper.root` and run `sgp helper update`. The jail must exist and be
accessible to PHP (an `open_basedir` restriction can prevent that).

Notes:

- The helper never lists, reads or writes itself, its backup (`sgp.php.bak`),
  staged updates or its data dir, even if they lie inside the jail.
- Changing `remote.root` later invalidates `.sgp/state.json` (sgp tells you to
  remove it and start over). Changing `helper.root` changes what `remote.root`
  is relative to, so adjust both together.

## The data dir

The helper keeps its own data in a directory named by `helper.data_dir`
(`.sgp-data-<random>`, chosen by `sgp init`), relative to the helper's
directory or absolute. It holds:

| Content | File(s) |
|---|---|
| Keys added with `sgp key add` | `keys.php` |
| Journal (who changed what) | `journal.php` (rotated at 4 MB) |
| Advisory locks | `locks.php` |
| Trash of replaced and deleted files | `trash/` |
| Hash cache (makes listings fast) | `hashcache.php` |
| Chunks of large uploads in progress | `chunks/` (stale ones removed after 24 h) |
| Replay protection, lock files | `salts.php`, `*.lock.php` |

The data dir is assumed to be publicly reachable, and protected accordingly:
every file in it is a `.php` file starting with `<?php exit; ?>`, so
requesting it over HTTP returns nothing (trash copies of PHP files cannot be
executed either). The random name makes it hard to guess; an `index.php` and
an `.htaccess` (`Require all denied`) are added as extra layers. Placing it
outside the document root (absolute path) is even better.

**Keep its name.** The value in `helper.data_dir` is baked into the helper.
A helper with a different value would start with an empty data dir: added
keys would stop working and the journal, locks and trash would no longer be
visible. sgp guards against this:

- `sgp info` shows the server's setting in the `data dir` line (helpers
  before 0.5.0 don't report it).
- `sgp helper update` and `sgp helper rotate-key` refuse if
  `helper.data_dir` differs from the server's value, and name the right
  value. If `helper.data_dir` is missing from the config, they use the
  server's value and print a hint to add it.
- `sgp clone` writes the server's data dir into the new config.

The value is also the `SGP_DATA_DIR` constant near the top of the deployed
`sgp.php` and of `.sgp/sgp.php`.

## HTTPS

The helper answers only over HTTPS. It recognizes HTTPS by the `HTTPS` server
variable, port 443, or `X-Forwarded-Proto: https` from a proxy. Plain HTTP
requests get a 404. `helper.allow_http: true` (`--allow-http`) disables this
check; use it only for local tests.

## Versions and updates

sgp and the helper are released together and must have **exactly the same
version**. `sgp version` shows the local version, `sgp info` both.

Every command except `sgp helper update` (and `sgp info`, which prints the
versions and then fails) refuses to work with a helper of another version and
says which side to update:

| Message | Fix |
|---|---|
| `helper 0.4.0 on the server does not match sgp 0.5.0: run sgp helper update` | The helper is older: run `sgp helper update`. |
| `helper 0.6.0 on the server does not match sgp 0.5.0: update sgp` | The helper is newer: install the newer sgp. |
| `helper: sgp 0.4.0 does not match the helper 0.5.0 on the server: update sgp (version)` | Your sgp is older than the helper (e.g. a colleague updated it). |

After upgrading sgp, run `sgp helper update` once; colleagues then need the
same sgp version.

### sgp helper update

Replaces the server's helper with the one of this sgp version, rendered from
your config and secret:

1. The new helper is staged next to the current one (`sgp.new-<random>.php`).
2. sgp calls the staged file over HTTP and checks its version (self-test).
   If that fails, the staged file is removed and nothing changes.
3. The helper copies itself to `sgp.php.bak`, renames the staged file into
   place and clears the opcache.
4. sgp checks that the new helper answers. If it does not, the previous
   version is still on the server as `sgp.php.bak`.

`.sgp/sgp.php` is updated as well. The update works from any older helper:
the update step has its own protocol version, which changes independently of
the helper version, and sgp keeps speaking all old ones. If there is no
common protocol, sgp says so; then use `sgp helper install` (FTP) or upload
`.sgp/sgp.php` by hand.

Replacing a **newer** helper with an older one is refused (`update sgp
instead`); `sgp helper update --downgrade` forces it.

The update renders the helper from the config of the working copy you run it
in: its `helper.*` settings, and its key (`remote.key_id` with your secret) as
the only key in the helper file. Any user can run it:

- Keys of the old helper file that the new one does not contain are moved
  into the data dir (`keys.php`) when the update is committed, so nobody
  loses access. Afterwards `sgp key list` shows them as `added`.
- Keys added with `sgp key add` live in the data dir and are kept.
- The update refuses if your `helper.data_dir` differs from the server's (see
  [The data dir](#the-data-dir)). Other `helper.*` settings (`root`,
  `allow_ips`, `allow_http`) are taken from your config as they are, so they
  should match what the server is meant to have; a shared config (symlinked
  `config.yaml`) keeps them consistent.

### sgp helper rotate-key

Replaces your secret on the server and locally. The new secret is written to
`.sgp/secret.new` first, so it is not lost if something fails.

- If your key is the one in the helper file, a new helper with the new secret
  is staged, self-tested with the new secret and committed, as in
  `sgp helper update`.
- If your key was added with `sgp key add`, it is replaced in the data dir.

Then `.sgp/secret` (and `.sgp/sgp.php`) are replaced. If you use
`$SGP_SECRET`, update it with the new value from `.sgp/secret`.

## Keys and multiple users

Every user should have their own key. The key id is the name shown in the
journal and on locks, and keys can be revoked individually. All keys have the
same rights.

```sh
sgp key add anna                  # prints anna's secret once
sgp key add anna --secret-file anna.secret
sgp key list                      # "helper file" or "added", (you) marks yours
sgp key remove anna               # revokes immediately
```

The key in the helper file belongs to whoever rendered it last; it can only
be changed with `sgp helper rotate-key` or `sgp helper update`, not with
`sgp key`. Added keys live in the data dir (`keys.php`). When someone else
runs `sgp helper update`, the previous file key moves to the data dir and
becomes an added key.

A colleague joins with the secret and the URL:

```sh
SGP_SECRET=<secret> sgp clone https://example.com/sgp.php ~/shop --root shop/app --key-id anna
```

`sgp clone` creates the working copy (like `sgp init`, same flags), takes the
server's data dir into the new config, and pulls everything (`-y` confirms
deletes). `sgp key add` prints this command line.

### Journal

Every write (upload, delete, mkdir, rmdir, helper update) is recorded with
time, user, path and hashes.

```sh
sgp log                    # last 7 days, at most 200 entries
sgp log templates/ --since 2h -n 50
```

`status`, `pull`, `push` and `sync` annotate remote changes with who made them,
e.g. `(by anna, 5m ago)`.

### Locks

Locks are advisory: they warn others and hold their uploads, but files can
still be changed by other means (FTP, file manager).

```sh
sgp lock templates/ -m "redesign"   # a lock on a directory covers everything in it
sgp locks
sgp unlock templates/
```

Uploads and remote deletes of paths locked by someone else are held with a
message; `push`, `sync` and `apply` accept `--ignore-locks` to override. Only
the holder can unlock; `sgp lock --force` / `sgp unlock --force` take over or
release someone else's lock.

## Server trash and restore

Before the helper replaces or deletes a file, it copies the old version into
the trash in the data dir (`trash/<UTC time>-<random>/`). Trash is pruned
after 30 days. Symlinks are not copied (that would read through them); the
journal records their targets.

```sh
sgp history src/index.php        # local history and server trash
sgp restore src/index.php 20261220-153012-a1b2c3
sgp push src/index.php           # restore only writes locally; push to publish
```

`sgp restore -o file` writes the version to another file instead.

## Limits, firewalls and request mode

PHP limits are not configured, they are read from the server (`sgp info`):
upload batch sizes stay below `post_max_size` (in multipart mode also
`upload_max_filesize`) with a safety margin, and `transfer.batch_bytes` is
only an upper bound. Files larger than one batch are uploaded in chunks
(resumable) and downloaded individually (resumable).

Some limits are invisible to PHP, e.g. a proxy's body size limit. If an upload
fails with HTTP 413 or a dropped connection, sgp splits the batch and retries,
and remembers the learned limit in `.sgp/server.json` for 7 days.

`sgp probe` checks the path between you and the helper and remembers the
result:

```
request mode raw        ok
request mode multipart  ok
upload 64.0KB           ok (2.1MB/s)
upload 1.0MB            ok (5.3MB/s)
upload 4.0MB            failed: HTTP 413 (not from the helper)
download 16.0MB         ok (11.2MB/s)

using raw requests, upload batches up to 921.6KB
```

- **Request mode.** Normally requests are sent as `application/octet-stream`.
  Some firewalls/WAFs block such bodies; if raw fails and multipart works,
  sgp switches to multipart (the request looks like an ordinary file upload).
  Force a mode with `transfer.request_mode: raw|multipart`.
- **Upload limit.** If uploads below PHP's limit fail, something in between
  (proxy, WAF) limits the body size; the largest size that worked is used.
- Responses that do not come from the helper are reported as
  `unexpected response from server (HTTP 403, not from the helper; WAF or proxy?)`
  with the start of the page.

Request and response bodies are encrypted, so a WAF never sees PHP code, SQL
or `../` paths in them.

## Symlinks

Symlinks are synced as symlinks: only the target text is transferred, links
are never followed. Creating links on the server needs PHP's `symlink()` and
`readlink()` (not disabled via `disable_functions`); `sgp info` shows it as
`symlink true` in the `features` line. Without it, pushes of links fail with a
clear message. Prefer relative targets; absolute ones usually differ between
the server and your machine.

## Security

The helper can write files on your webspace; treat it like an admin
interface.

- **Encrypted envelope.** Every request and response body is encrypted and
  authenticated with AES-256-GCM, with fresh keys per request (HKDF-SHA256
  from your secret). Nothing meaningful is in the URL or headers.
- **Unknown requests get a 404.** Anything that does not decrypt with a known
  key (wrong secret, unknown key id, GET requests, plain HTTP, IP not in
  `helper.allow_ips`) gets a plain 404 page, so the helper is not
  identifiable.
- **Replay protection.** Each request carries a timestamp that must be within
  5 minutes of the server's clock, and its random salt is remembered for that
  window; a repeated request is rejected. Keep your clock roughly in sync
  (NTP).
- **Jail.** All paths are relative to the jail; `..`, absolute paths and
  backslashes are rejected.
- **No symlink following.** Writes whose parent path contains a symlink are
  refused; links are replaced or removed, never written through.
- **Atomic writes.** Uploads go to a temporary file, are verified (SHA-1) and
  optionally syntax-checked, then renamed into place; visitors never see a
  half-written PHP file.
- **Secrets.** Keys are never in `config.yaml`. Your secret is in
  `.sgp/secret` (mode 0600) or `$SGP_SECRET`; the helper file contains the
  key of whoever rendered it, the data dir the added keys. Revoke users with
  `sgp key remove`, replace your own key with `sgp helper rotate-key`.
- **Data dir.** Guarded `.php` files, random name, `index.php` and
  `.htaccess` (see [The data dir](#the-data-dir)).

## Troubleshooting

Helper errors are shown as `helper: <message> (<code>)`.

| Error | Cause and fix |
|---|---|
| `helper rejected the request (404): wrong URL, wrong secret, or plain HTTP not allowed` | Check `remote.url` (open it in a browser: a 404 page is expected, a hoster error page means a wrong path). Check that the secret in `.sgp/secret` / `$SGP_SECRET` matches the key in the deployed helper, and that `remote.key_id` exists on the server. Use `https://`. If `helper.allow_ips` is set, check your public IP. If the server sees HTTP behind a proxy without `X-Forwarded-Proto`, HTTPS detection fails. |
| `helper.data_dir is not set in ... (and no .sgp/sgp.php to take it from)` | `sgp helper render` without `helper.data_dir` in the config and without an existing `.sgp/sgp.php`. Add `data_dir:` under `helper:` with the server's value (the `data dir` line of `sgp info`, or `SGP_DATA_DIR` in the deployed `sgp.php`). Do not invent a new name. `sgp helper update` / `rotate-key` don't need this: they take the server's value and print `using the server's data dir ...; add data_dir: ... under helper: in ...`; add it as suggested. |
| `the helper on the server uses data dir "X", but ... says "Y"; set helper.data_dir: "X"` | Your config names another data dir than the deployed helper. Set `helper.data_dir` to the value given and run the command again. |
| `helper X on the server does not match sgp Y: run sgp helper update` | Helper older than sgp. Run `sgp helper update`. |
| `helper X on the server does not match sgp Y: update sgp` / `... the helper ... on the server: update sgp (version)` | Your sgp is older than the helper. Install the matching sgp. |
| `the helper X on the server is newer than this sgp (Y): update sgp instead (or --downgrade)` | `sgp helper update` refuses a downgrade. Update sgp, or use `--downgrade` deliberately. |
| `... speaks update protocol [...], this sgp only [...]` | No common update protocol. Use `sgp helper install` (FTP) or upload `.sgp/sgp.php` by hand. |
| `staged helper failed its self-test, nothing changed` | The new helper did not answer at its staged URL (e.g. rewrite rules or a WAF blocking unknown `.php` files). The old helper is untouched. |
| `helper replaced but not answering (the previous version is kept as sgp.php.bak on the server)` | Restore `sgp.php.bak` to `sgp.php` via FTP/file manager, or repair with `sgp helper install`. |
| `helper: request time outside of allowed window (server time N) (clock)` | Your clock and the server's differ by more than 5 minutes. Sync your clock (NTP); `N` is the server's Unix time. |
| `helper: replayed request (replay)` | The same request arrived twice (e.g. a proxy retried it). Run the command again. |
| `helper: SGP_ROOT does not exist (config)` | `helper.root` points to a path that does not exist or PHP cannot access (`open_basedir`). Fix it and redeploy (`sgp helper install` or manual upload, since the helper cannot answer). |
| `helper: cannot create data dir (config)` | The web server user cannot create the data dir. Create it by hand with write permission for PHP, or choose a writable location. |
| `helper: PHP extension openssl is missing on the server` | Enable `ext-openssl` in the hoster's PHP settings. |
| `unexpected response from server (HTTP 403, not from the helper; WAF or proxy?)` | Something in front of PHP answered. Run `sgp probe`; try `transfer.request_mode: multipart`; ask the hoster to whitelist the helper URL. |
| `HTTP 413` / connection dropped during upload | A body size limit outside PHP. sgp adapts automatically; `sgp probe` measures it up front. |
| `remote.root changed from "a" to "b"; the sync state no longer matches` | `remote.root` was changed. Remove `.sgp/state.json` to start over (then pull or sync). |
| `... locked by anna since 2h ago ... (use --ignore-locks to override)` | Someone else holds a lock. Coordinate, or use `--ignore-locks`. |
| PHP lint failures on upload | The file has a syntax error for the server's PHP version; fix it. `--no-lint` skips the check. |
