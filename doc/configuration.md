# Configuration reference

Every working copy has a `.sgp/` directory at its root. Its `config.yaml`
holds all settings; secrets never go into it.

- [The .sgp/ directory](#the-sgp-directory)
- [Environment variables](#environment-variables)
- [config.yaml](#configyaml)
  - [remote](#remote) - [include](#include) - [rules](#rules) - [lint](#lint) -
    [helper](#helper) - [transfer](#transfer) - [manifest](#manifest) -
    [merge](#merge) - [watch](#watch) - [completion](#completion) -
    [history](#history) - [snapshot](#snapshot) - [ftp](#ftp)
- [Full example](#full-example)

## The .sgp/ directory

`sgp` finds the working copy by searching upwards from the current directory
for a `.sgp/` directory (like git). `-C <dir>` runs as if started in `<dir>`;
`$SGP_DIR` names the working copy root directly and skips the search.

```
project/
├── .sgpignore            ignore rules (gitignore syntax), local only
├── .sgp/
│   ├── config.yaml       configuration; may be a symlink
│   ├── secret            your secret, base64, mode 0600
│   ├── sgp.php           rendered helper (contains the secret)
│   ├── state.json        state of every path at the last sync
│   ├── server.json       cached server info and learned limits
│   ├── base/             content of text files at the last sync (3-way merge)
│   ├── history/          local versions sgp replaced or deleted
│   ├── cache/            cached remote manifest (completion, quick status)
│   ├── tmp/              downloads in progress (resumable)
│   └── plan.json         plan saved by `sgp plan` (until `sgp apply`)
└── ... working copy ...
```

| Path | Purpose |
|---|---|
| `config.yaml` | The configuration described below. It contains no secrets, so it may be a symlink to a shared file (e.g. in a repository). `sgp` writes it only on `sgp init`; a write goes to the symlink target, the symlink is kept. |
| `secret` | Your shared secret with the helper (base64, at least 16 bytes), created by `sgp init` with mode `0600`. `$SGP_SECRET` takes precedence over this file. Never commit or share it. |
| `secret.new` | Only exists if `sgp helper rotate-key` failed halfway; holds the new secret so it is not lost. |
| `sgp.php` | The helper rendered with your config and secret (by `sgp init`, `sgp helper render`, `sgp helper update`, `sgp helper rotate-key`). It contains the secret in clear text: never commit or share it, only upload it to the server. Mode `0600`. |
| `state.json` | Last-sync state per path (hash, size, mtimes, mode). It also records `remote.root`; if that setting changes, sgp refuses to run until you remove `state.json` and start over. |
| `server.json` | Cache of the helper's `info` (10 minutes), the request mode found by `sgp probe`, and an upload size limit learned from failures (kept 7 days). Safe to delete. |
| `base/` | Copies of text files as of the last sync, used as the common ancestor for 3-way merges and by `sgp diff --base`. |
| `history/<YYYYMMDD-HHMMSS>/` | Local versions replaced or deleted by sgp, one directory per run. Pruned after `history.max_age`. See `sgp history` / `sgp restore`. |
| `cache/` | The remote manifest of the last full status/sync (`manifest.json`), used by shell completion and as a fallback when the network budget runs out. Safe to delete. |
| `tmp/` | Downloads are written here, verified, then renamed into place. Partial large downloads are resumed from here. |
| `plan.json` | Default file of `sgp plan` / `sgp apply`; removed after a successful apply. |

`.sgp/` and `.sgpignore` files are never synced. A subdirectory that contains
its own `.sgp/` (a nested working copy) is ignored by the outer one.

## Environment variables

| Variable | Meaning |
|---|---|
| `SGP_DIR` | Working copy root to use, instead of searching upwards from the current directory. |
| `SGP_SECRET` | The secret (base64). Overrides `.sgp/secret`. `sgp init` and `sgp clone` also take it as the secret to store in `.sgp/secret` (`sgp clone` requires it or `--secret-file`). |
| `SGP_FTP_PASSWORD` | FTP password for `sgp helper install`. If unset, sgp asks on the terminal. |
| `USER` | Default `--key-id` for `sgp init` / `sgp clone` (falls back to `k1`). |
| `NO_COLOR` | If set (any value), disables colored output, like `--no-color`. |

## config.yaml

Durations use Go syntax (`300ms`, `30s`, `10m`, `1h30m`). Sizes accept a
plain number of bytes or a binary unit suffix: `B`, `K`/`KB`, `M`/`MB`,
`G`/`GB` (`64KB` = 65536 bytes; decimals like `1.5MB` work). Invalid
durations in `transfer`, `watch`, `completion` and `history` are ignored and
the default is used.

### remote

Where the helper is and which part of the server this working copy covers.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `remote.url` | string | none (required) | URL of the helper, e.g. `https://example.com/sgp.php`. Must be HTTPS unless the helper allows HTTP (`helper.allow_http`). |
| `remote.root` | path | `""` | Subtree of the server that this working copy mirrors, relative to the helper's jail (see `helper.root`). `""` means the whole jail. Leading and trailing slashes are removed. Changing it invalidates `.sgp/state.json`. |
| `remote.key_id` | string | `k1` (`sgp init` writes `$USER`) | Which key to authenticate with. It is also your name in the server journal (`sgp log`) and on locks. Allowed characters: `A-Z a-z 0-9 _ . @ -`, at most 64. |

The secret itself is never in the config: it comes from `$SGP_SECRET` or
`.sgp/secret`.

### include

Optional list of paths (relative to the working copy root) to restrict the
working copy to. Without it, everything under `remote.root` is synced.

```yaml
include:
  - src
  - templates
  - public/assets
```

- Every command works only inside these paths. Path arguments narrow further;
  a path argument outside all include paths is an error.
- Slashes at the start or end are ignored (`src/` = `src`).

### rules

Per-path sync modes. Each rule has:

| Key | Type | Default | Meaning |
|---|---|---|---|
| `path` | pattern | required | gitignore-style pattern, relative to the working copy root. |
| `mode` | string | `sync` | `sync`, `pull-only`, `push-only` or `ignore`. |
| `watch` | bool | `true` | `false`: `sgp watch` does not poll these paths for remote changes. |

| Mode | Upload | Download | Conflicts |
|---|---|---|---|
| `sync` | yes | yes | prompted (mine / theirs / merge) |
| `pull-only` | never | yes | remote wins |
| `push-only` | yes | never | local wins |
| `ignore` | - | - | path is invisible, like an `.sgpignore` entry |

Changes a mode forbids show up as `hold` in `sgp status` (e.g. `local change
not uploaded (pull-only)`); they are informational, not errors.

Matching:

- **First match wins.** Rules are checked in order; the first rule that matches
  decides. Paths no rule matches use `sync`.
- **Ancestors match too.** A rule that matches a directory applies to
  everything below it: `public/uploads/` covers `public/uploads/2026/a.jpg`.
  For each rule, the path itself and then each of its parent directories are
  tested.
- Pattern syntax as in `.sgpignore`: `*`, `?`, `[...]`, `**`; a trailing `/`
  matches directories only; a pattern containing a `/` (other than a trailing
  one) is anchored at the working copy root, a pattern without one matches at
  any depth (`*.log` matches `a/b/x.log`). A leading `/` anchors a pattern
  as well (`/config.php` matches only at the root). Negation (`!`) is not
  allowed.

```yaml
rules:
  - path: var/cache/
    mode: ignore
  - path: public/uploads/
    mode: pull-only        # the live site owns uploads
  - path: var/log/
    mode: pull-only
    watch: false           # not polled by sgp watch
  - path: "*.local.php"
    mode: push-only
```

Inspect rules with `sgp rules [paths]` (effective mode and deciding rule) and
`sgp check-ignore <path>`.

### lint

PHP syntax check before files are uploaded. A file that fails is not uploaded;
other files continue.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `lint.php` | string | `auto` | `remote`: the helper parses the uploaded file with the server's own PHP (`token_get_all(..., TOKEN_PARSE)`) before it replaces anything. `local`: `php -n -l` on your machine (your PHP version may differ from the server's). `auto`: remote if the server supports it (`sgp info`, `features lint`), else local if `php` is installed, else off. `off`: no check. |
| `lint.extensions` | list | `[.php, .phtml]` | File extensions to check, with leading dot, case-insensitive. |

If `remote` or `local` is configured but not available, sgp uploads without
the check and prints a note. `--no-lint` disables the check for one command.

### helper

Settings baked into `sgp.php` when sgp renders it (`sgp init`,
`sgp helper render`, `sgp helper update`, `sgp helper rotate-key`). Changing
them has no effect on the server until the helper is rendered and deployed
again (normally `sgp helper update`). See [server.md](server.md).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `helper.root` | absolute path | `""` | The jail: the directory on the server the helper may access. `""` = the directory that contains `sgp.php`. Set it to an absolute server path when the tree you want to sync lies above or beside the helper's directory. `remote.root` is relative to this. |
| `helper.data_dir` | path | `sgp init`: `.sgp-data-<random>`; `sgp clone`: the server's value | The helper's data directory (keys, journal, locks, trash, hash cache, upload chunks). Relative to the helper's directory, or absolute. Must match the deployed helper (`sgp info`, `data dir` line); a different value would leave added keys, journal, locks and trash behind. `sgp helper update` / `rotate-key` refuse on a mismatch and use the server's value if the key is missing; `sgp helper render` falls back to `SGP_DATA_DIR` in `.sgp/sgp.php`. |
| `helper.allow_http` | bool | `false` | Let the helper accept plain HTTP. For local tests only. |
| `helper.allow_ips` | list | `[]` | If not empty, the helper answers only requests whose `REMOTE_ADDR` is in this list (exact match; behind a proxy or CDN that is the proxy's address). Others get a 404. |

### transfer

| Key | Type | Default | Meaning |
|---|---|---|---|
| `transfer.workers` | int | `4` | Parallel HTTP requests for transfers (manifest requests use `max(workers, manifest.shards)`). |
| `transfer.batch_bytes` | size | `32MB` | Upper bound for one batch (uncompressed). Uploads are also limited by the server's PHP limits (`post_max_size`, in multipart mode `upload_max_filesize`, each with a safety margin) and by a learned limit; downloads by this value only. A batch holds at most 1000 files. Files larger than the limit are transferred on their own: downloads resumable, uploads in chunks. |
| `transfer.compress` | string | `auto` | `auto`: gzip batches except already-compressed formats (images, video, audio, archives, PDF, fonts, Office files), which go in uncompressed batches. `always`: compress everything. `never`: compress nothing. |
| `transfer.timeout` | duration | `10m` | Timeout of a single HTTP request. |
| `transfer.request_mode` | string | `auto` | How requests are sent. `raw`: `application/octet-stream` body. `multipart`: a form upload (for firewalls/WAFs that block octet-stream bodies; subject to `upload_max_filesize`). `auto`: the mode `sgp probe` found working (raw if never probed). |

### manifest

| Key | Type | Default | Meaning |
|---|---|---|---|
| `manifest.shards` | int | `4` | Number of parallel requests the remote file listing is split into. Each helper request walks the tree but hashes only its share, which keeps requests short on a cold hash cache. |

### merge

| Key | Type | Default | Meaning |
|---|---|---|---|
| `merge.tool` | string | `""` (built-in only) | External merge tool, started when the built-in 3-way merge leaves conflicts (or via the conflict prompt). |

Values:

| Value | Meaning |
|---|---|
| `""`, `builtin`, `none` | Only the built-in merge (`git merge-file`, or `diff3 -m` if git is missing). |
| `auto` | The first installed of: `meld`, `kdiff3`, `code`, `phpstorm`, `nvimdiff`, `vimdiff`. |
| `meld` | `meld --auto-merge {local} {base} {remote} --output {merged}` |
| `kdiff3` | `kdiff3 {base} {local} {remote} -o {merged}` |
| `vimdiff` | `vim -d {merged} {local} {remote}` |
| `nvimdiff` | `nvim -d {merged} {local} {remote}` |
| `code` | `code --wait --merge {local} {remote} {base} {merged}` |
| `phpstorm` | `phpstorm merge {local} {remote} {base} {merged}` |
| `idea` | `idea merge {local} {remote} {base} {merged}` |
| anything else | A command template with the placeholders `{base}`, `{local}`, `{remote}`, `{merged}`. Split on whitespace, no shell. |

`{merged}` is pre-filled with the built-in merge result (with conflict
markers); sgp reads it back after the tool exits successfully.

### watch

Defaults for `sgp watch`; the command-line flags override them.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `watch.debounce` | duration | `500ms` | Wait this long after the last local change before syncing. |
| `watch.poll` | duration | `30s` | Interval of the remote poll. `0` disables polling. |
| `watch.auto_pull` | bool | `true` | Download remote changes. `false`: only report them (once per version). |
| `watch.auto_merge` | string | `true` | Conflicts: `true` merges automatically if the merge is clean and passes the PHP syntax check, otherwise warns; `false` only warns; `ask` prompts interactively. |
| `watch.notify` | bool | `true` | Desktop notifications (via `notify-send`) for problems, each at most once per 10 minutes. |

### completion

| Key | Type | Default | Meaning |
|---|---|---|---|
| `completion.timeout` | duration | `300ms` | Network budget for shell completion. If the remote listing takes longer, the cached manifest is used and refreshed in the background. `0` = cache only, no network. |

### history

| Key | Type | Default | Meaning |
|---|---|---|---|
| `history.max_age` | duration or days | `30d` | Runs in `.sgp/history/` older than this are deleted. Accepts `Nd` (days) or a Go duration (`72h`). The server trash has its own fixed retention of 30 days. |

### snapshot

Settings for `sgp snapshot`, which commits the remote state into a bare git
repository (see [usage.md](usage.md#snapshots-into-git)). Every key can be
overridden with the flag of the same name.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `snapshot.repo` | path | none | The bare repository (`--git`). Relative paths are relative to the working copy. It must exist; `sgp snapshot --init` creates it. |
| `snapshot.branch` | string | `main` | Branch the commits go to. |
| `snapshot.author` | string | `sgp snapshot <sgp@HOSTNAME>` | Author and committer, as `Name <email>`. |
| `snapshot.empty_dirs` | bool | `true` | Keep empty directories by putting a placeholder file into them. The placeholder is removed as soon as the directory gets content, and goes away with the directory. |
| `snapshot.placeholder` | file name | `.gitkeep` | Name of the placeholder file. A real remote file of that name is committed as a normal file and marked in the commit message. |
| `snapshot.push` | remote name | none | Push the branch to this remote of the bare repository after each commit. |
| `snapshot.max_lines` | int | `1000` | Limit for the commit message body; above it, the folders with the most lines are summarized one by one. |
| `snapshot.retry_delay` | duration | `5s` | Files that change while being downloaded are fetched again after this delay. |

### ftp

Optional. Used only by `sgp helper install`, which uploads the rendered helper
over FTP for a first install or a repair. Syncing never uses FTP.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `ftp.host` | string | required | FTP server host name. |
| `ftp.port` | int | `21` (`990` for `implicit`) | FTP port. |
| `ftp.user` | string | required | FTP user. The password comes from `$SGP_FTP_PASSWORD` or a prompt, never from the config. |
| `ftp.tls` | string | `explicit` | `explicit` (FTPS via AUTH TLS), `implicit` (FTPS on a TLS port), `none` (plain FTP, password in clear text). |
| `ftp.dir` | string | login directory | Directory on the FTP server where the helper goes. The file name is taken from `remote.url` (`sgp.php` if the URL ends in `/`). |
| `ftp.insecure_skip_verify` | bool | `false` | Do not verify the FTP server's TLS certificate. |

The file is uploaded under a temporary name and then renamed, so the web
server never sees a half-written helper.

## Full example

```yaml
# SyncGoPhant configuration. See doc/configuration.md for all options.
# This file may be a symlink to a shared config.

remote:
  url: https://example.com/sgp.php  # the helper
  root: shop/app                    # subtree, relative to the helper's jail
  key_id: anna                      # your key; your name in journal and locks

# Only sync these paths (default: everything under remote.root)
include:
  - src
  - templates
  - public

rules:                              # first match wins, default mode sync
  - path: var/cache/
    mode: ignore
  - path: public/uploads/
    mode: pull-only
  - path: var/log/
    mode: pull-only
    watch: false                    # not polled by sgp watch

lint:
  php: auto                         # auto | remote | local | off
  extensions: [.php, .phtml]

helper:                             # baked into sgp.php when it is rendered
  root: ""                          # jail; "" = the helper's directory
  data_dir: .sgp-data-7f3a9c01      # chosen by sgp init; keep it
  allow_http: false                 # testing only
  allow_ips: []                     # empty = any client

transfer:
  workers: 4
  batch_bytes: 32MB                 # upper bound; server limits apply too
  compress: auto                    # auto | always | never
  timeout: 10m                      # per request
  request_mode: auto                # auto | raw | multipart

manifest:
  shards: 4

merge:
  tool: meld                        # builtin | auto | meld | kdiff3 | vimdiff |
                                    # nvimdiff | code | phpstorm | idea | template

watch:
  debounce: 500ms
  poll: 30s                         # 0 = no remote polling
  auto_pull: true
  auto_merge: "true"                # true | false | ask
  notify: true

completion:
  timeout: 300ms                    # 0 = cache only

history:
  max_age: 30d

snapshot:                           # sgp snapshot
  repo: /srv/git/site.git
  branch: main
  author: sgp snapshot <sgp@example.com>
  empty_dirs: true
  placeholder: .gitkeep
  push: origin                      # optional
  max_lines: 1000

ftp:                                # only for sgp helper install
  host: ftp.example.com
  user: web123
  tls: explicit                     # explicit | implicit | none
  dir: /htdocs
```
