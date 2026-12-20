# SyncGoPhant (`sgp`)

> Sync + Go + elePHPant. Sounds like *sycophant*: it does whatever the server tells it to — unless it would overwrite someone's work.

SyncGoPhant keeps a local working copy of (a subtree of) a shared webspace in sync with the server. It detects changes on both sides since the last sync, uploads and downloads them, and refuses to silently overwrite files that changed on both sides — offering *mine*, *theirs* or a 3-way merge instead.

It consists of two parts:

- **`sgp`** — a Go CLI on the developer's machine (Linux).
- **`sgp.php`** — a small PHP helper deployed on the webspace that does listing, hashing and file transfer over HTTPS.

FTP is an optional fallback transport, never required.

---

## 1. Goals and non-goals

### Goals

- Fast status for ~21,000 files (target: well under 5 s for a no-change status).
- Fast transfer of many small files (batched, streamed) and safe transfer of large files (chunked, resumable).
- Correct three-way change detection: never overwrite a remote change unknowingly.
- Conflict handling: mine / theirs / 3-way merge, per file or for all.
- Work on a partial tree of the webspace, and narrow further per command.
- `.sgpignore` with gitignore semantics plus per-path sync modes.
- Dry-run for every mutating command.
- Watch mode: upload local changes live, warn about (or auto-merge) concurrent remote changes.
- Excellent shell completion.
- Prepared for multiple users later (journal, advisory locks).

### Non-goals (for now)

- Windows and macOS support (Linux only; nothing should make a later port impossible).
- Full version control. Use git locally if you want history; `sgp` only keeps a small safety history.
- Syncing outside the configured root.

---

## 2. Naming and files

| What | Name |
|---|---|
| Project | SyncGoPhant |
| Binary | `sgp` (primary), `syncgophant` (symlink) |
| Go module | `syncgophant` |
| Config | `.sgp/config.yaml` |
| Ignore file (local root) | `.sgpignore` |
| Local state dir | `.sgp/` |
| Server helper | `sgp.php` |
| Server data dir | configurable, default `.sgp-data/` next to the helper, ideally outside the docroot |

### Local layout

```
project/
├── .sgpignore          # ignore rules, gitignore syntax
├── .sgp/
│   ├── config.yaml     # config (no secrets), may be a symlink
│   ├── state.json      # last-sync state per file
│   ├── secret          # shared secret (0600), unless using env/keyring
│   ├── base/           # content of text files at last sync (for 3-way merge)
│   ├── history/        # remote versions we overwrote, and local versions we replaced
│   ├── cache/          # cached remote manifest (used by completion and offline status)
│   └── log             # local operation log
└── ... working copy ...
```

`.sgp/` is always ignored for syncing.

### Working copy discovery

Like git: each project directory is one working copy with its own config, so different projects can point to different hosts.

- `sgp` searches from the current directory upwards for a `.sgp/` directory. The first one found is the working copy root.
- Override with `-C <dir>` or `$SGP_DIR`.
- Path arguments are relative to the current directory, not the root. `cd src && sgp push lib/` means `src/lib/`.
- Without path arguments, commands act on the whole working copy (like `git status`). `sgp status .` narrows to the current directory.
- Nested working copies: the nearest `.sgp/` wins. An outer working copy automatically ignores any subdirectory that contains its own `.sgp/`.

---

## 3. Architecture

```
┌──────────────────────── local (Linux) ────────────────────────┐        ┌──────────── webspace ────────────┐
│                                                                │        │                                  │
│  sgp CLI (cobra)                                               │        │  sgp.php (PHP 7.4+)              │
│   ├─ config / ignore / rules                                   │ HTTPS  │   ├─ envelope (AES-256-GCM)      │
│   ├─ local scanner (stat fast-path + sha1)                     │◄──────►│   ├─ info / probe                │
│   ├─ planner  (base × local × remote → plan)                   │        │   ├─ manifest (hash cache, shards)│
│   ├─ executor (batches, parallel workers, confirm, dry-run)    │        │   ├─ get  (tar stream, resume)   │
│   ├─ merge    (git merge-file / external tool)                 │        │   ├─ put  (tar stream, CAS)      │
│   ├─ watcher  (inotify + debounce, remote poll)                │        │   ├─ chunked upload              │
│   └─ transport                                                 │        │   ├─ delete / mkdir / rename     │
│       ├─ helper (HTTP)   ← primary                             │        │   ├─ journal / locks             │
│       └─ ftp             ← optional fallback                   │  FTP   │   └─ self-update                 │
│                                                                │◄ ─ ─ ─►│  (FTP server, optional)          │
└────────────────────────────────────────────────────────────────┘        └──────────────────────────────────┘
```

Transport interface (Go):

```go
type Transport interface {
    Info(ctx) (ServerInfo, error)
    Manifest(ctx, prefix string, shard, shards int) ([]RemoteEntry, error)
    Get(ctx, paths []string, w func(RemoteEntry, io.Reader) error) error
    Put(ctx, files []PutFile) ([]PutResult, error)   // with expected-hash CAS
    Delete(ctx, files []DeleteFile) ([]Result, error)  // with expected-hash CAS
    Mkdir / Rename / ...
}
```

The planner and executor only talk to this interface. That keeps FTP pluggable and makes testing easy with an in-memory or local-directory transport.

---

## 4. Sync model

Every tracked file has three versions:

- **base** — the content at the last successful sync (hash always; full content for text files in `.sgp/base/`)
- **local** — the working copy
- **remote** — the file on the server

Change detection is by **content hash (sha1)**. mtimes and sizes are only used as a fast path ("unchanged since last scan, skip hashing").

### Classification

| local vs base | remote vs base | Action |
|---|---|---|
| unchanged | unchanged | nothing |
| changed | unchanged | **push** |
| unchanged | changed | **pull** |
| changed | changed, same content | update state only |
| changed | changed, different | **conflict** |
| new | absent | push (new) |
| absent | new | pull (new) |
| new | new, same content | update state only |
| new | new, different | conflict |
| deleted | unchanged | delete remote (**confirm**) |
| unchanged | deleted | delete local (**confirm**) |
| deleted | changed | conflict (delete vs modify) |
| changed | deleted | conflict (modify vs delete) |
| deleted | deleted | drop from state |
| file vs directory type clash | | conflict, manual |

Files with no base (first sync of an existing local copy) are treated as "new" on both sides; identical content resolves automatically.

### Directories

Directories are tracked and synced as entries of their own, including empty ones.

- State and manifest list directories with type `dir` and mode. Directory mtimes are ignored, because they change whenever their content changes.
- New directory on one side: created on the other side.
- Deleted directory on one side: deleted on the other side (**confirm**) only if it is empty there after all file operations of the plan. If the other side added files inside it, that is a conflict.
- Execution order: create directories first (top-down), then files, then remove directories (deepest first).
- File vs directory at the same path: conflict, manual.

### State file (`.sgp/state.json`)

```json
{
  "version": 1,
  "remote_root": "shop/app",
  "last_sync": "2026-12-20T15:30:00Z",
  "files": {
    "src/index.php": {
      "hash": "3f786850e387550fdab836ed7e6dc881de23001b",
      "size": 4211,
      "local_mtime": 1766244600123456789,
      "remote_mtime": 1766244601,
      "remote_mode": "0644",
      "base_stored": true
    },
    "public/uploads/2026/": {
      "type": "dir",
      "remote_mode": "0755"
    }
  }
}
```

JSON is fine for ~21k entries (a few MB). Writes are atomic (write temp + rename) and happen periodically during long operations so a crash loses little. Can be swapped for bbolt/SQLite later if needed.

### Base copies

- Text files: full copy in `.sgp/base/` for 3-way merges.
- Binary files (detected by NUL bytes in the first 8 KB, or by extension): hash only. Merging a JPEG makes no sense, and it saves disk.

---

## 5. Configuration (`.sgp/config.yaml`)

```yaml
# SyncGoPhant configuration
remote:
  url: https://example.com/sgp.php       # helper endpoint
  root: shop/app                         # subtree of this working copy, relative to the helper's jail
  key_id: k1
  # secret: from $SGP_SECRET or .sgp/secret (0600)

helper:                                  # baked into sgp.php by `sgp helper render`
  root: ""                               # jail on the server; "" = the helper's own directory
  data_dir: .sgp-data-7f3a9c             # random suffix, chosen by `sgp init`
  allow_http: false                      # testing only
  allow_ips: []

# Optional: only sync these subpaths of root (default: everything)
include:
  - src/
  - templates/
  - public/assets/

ftp:                                     # optional fallback, omit to disable
  host: ftp.example.com
  port: 21
  user: web123
  tls: explicit                          # explicit | implicit | none
  root: /htdocs/shop/app
  # password: from $SGP_FTP_PASSWORD or keyring

transfer:
  workers: 4                             # parallel HTTP requests
  batch_bytes: 50MB                      # max uncompressed bytes per tar batch
  chunk_bytes: 8MB                       # chunk size for large uploads
  large_file: 16MB                       # files above this use chunked upload / resumable download
  compress: auto                         # auto | always | never
  compress_level: 2

manifest:
  shards: auto                           # parallel manifest requests; auto from info / measured speed

rules:                                   # first match wins; default mode is sync
  - path: var/cache/**
    mode: ignore
  - path: public/uploads/**
    mode: pull-only                      # remote is authoritative, never pushed, no conflicts
  - path: data/settings.json
    mode: sync
  - path: var/log/*.log
    mode: pull-only
    watch: false                         # don't poll in watch mode

lint:
  php: auto                              # auto | local | remote | off

merge:
  tool: auto                             # auto | builtin | meld | kdiff3 | vimdiff | code | phpstorm | "<custom cmd {base} {local} {remote} {merged}>"

watch:
  debounce: 500ms
  poll: 30s                              # remote poll interval
  auto_pull: true                        # pull remote-only changes
  auto_merge: true                       # true | false | ask — only if merge is clean and lint passes
  notify: true                           # desktop notification on conflicts

completion:
  timeout: 300ms                         # network budget for completion; 0 = cache only

history:
  keep: 20                               # versions per file
  max_age: 30d
```

The config lives inside `.sgp/` and is not shared by default. To share it, keep it elsewhere (e.g. a shared repo) and symlink `.sgp/config.yaml` to it. It contains no secrets, so that is safe.

`sgp` never rewrites the config file: probe results go to `.sgp/server.json`. Should a write ever be needed, it goes to the symlink target, so a symlink is never replaced by a regular file.

One project directory maps to exactly one host. There are no named remotes.

---

## 6. Ignore rules and modes

### `.sgpignore`

Plain gitignore syntax: `#` comments, `!` negation, trailing `/` for directories only, leading `/` for anchoring, `*`, `?`, `[...]`, `**`.

Nested `.sgpignore` files work like nested `.gitignore` files:

- Patterns in a nested file are relative to that file's directory.
- Deeper files take precedence over higher ones, and later lines over earlier ones.
- As in git, a file cannot be re-included with `!` if one of its parent directories is excluded.
- Ignore rules apply to both sides: the remote manifest is filtered with the local ignore files. A directory that exists only on the remote is judged by the ignore files of its nearest local ancestor.
- Fully ignored directories are sent to the helper as excluded prefixes, so it doesn't even walk or hash them (e.g. a big ignored cache dir).
- `.sgpignore` files are local only and never synced. Uploading them would also make them publicly readable on the webspace.

Built-in ignores (cannot be overridden): `.sgp/`, `.sgpignore`. Default suggestions in a generated `.sgpignore`: `.git/`, `.idea/`, `.vscode/`, `*.swp`, `*~`, `.#*`, `4913` (vim probe file).

### Modes

Rules in `.sgp/config.yaml` assign a mode per path:

| Mode | Push | Pull | Conflicts |
|---|---|---|---|
| `sync` (default) | yes | yes | yes |
| `pull-only` | never | yes | remote wins, local changes are reported, not uploaded |
| `push-only` | yes | never | local wins after confirm |
| `ignore` | — | — | — |

Ignored paths are fully invisible: not listed, not hashed, not transferred, not deleted.

### Hold

Changes that a mode forbids are shown as `hold` in `status` (e.g. `local change not uploaded (pull-only)`) and never transferred. They are informational, not errors. Conflicts in `pull-only` paths are decided for the remote, in `push-only` paths for the local version.

### Inspecting

```
sgp ignored [paths]        # list all ignored paths (local and remote) with the matching rule
sgp check-ignore <path>    # explain: ".sgpignore:12: var/cache/" or "config.yaml rules[0] (mode ignore)"
sgp rules [paths]          # show effective mode per path
```

---

## 7. Server helper (`sgp.php`)

Single file, PHP 7.4 compatible and PHP 8.x clean. Requires `ext-openssl` (for the envelope, available on practically every host) and `hash_hkdf` (PHP 7.1.2+); uses zlib if available.

Generated by `sgp helper render` with the configuration baked in at the top:

```php
const SGP_ROOT     = '/var/www/web123/htdocs/shop/app';   // jail
const SGP_DATA_DIR = '/var/www/web123/htdocs/.sgp-data-7f3a9c';  // hash cache, journal, chunks, trash
const SGP_KEY_ID   = 'k1';
const SGP_KEY      = '...';                                // 32-byte shared secret, base64
```

### Data dir protection

`sgp` assumes the data dir is **inside the docroot** and publicly reachable, and protects it that way regardless of host setup:

- Every file the helper writes there is named `*.php` and starts with a fixed guard:

  ```php
  <?php exit; ?>
  ```

  Requesting it over HTTP executes the guard and returns an empty response, so nothing can be downloaded. That includes trash copies of uploaded PHP files: they can't be executed with their original content either.
- The helper strips the guard (fixed length) when reading. Binary content (chunks, trash copies of images) works the same way, since everything after `?>` is treated as raw bytes.
- The directory name carries a random suffix chosen at `helper render` time, so it can't be guessed.
- Additionally an `index.php` (guard only) and an `.htaccess` with `Require all denied`, as defense in depth where Apache honors it.
- The data dir is never part of the manifest, even if it lies inside `SGP_ROOT`.

### Endpoint

All requests: `POST https://host/sgp.php`, optionally with an opaque random query (`?r=<random>`) against caches. Nothing meaningful is ever in the URL or in custom headers. The helper's filename is configurable, so it can be renamed to something inconspicuous.

### Envelope

Every request and response body is an encrypted, authenticated container. This is always on. It solves three problems at once:

- **WAF / mod_security**: the WAF sees only random bytes. No PHP code, SQL-like strings or `../` paths to match, neither in requests (uploads) nor in responses (PHP source in downloads).
- **Authentication**: only someone with the shared secret can produce a valid frame. No separate signature scheme needed.
- **Defense in depth**: content stays confidential even if TLS is misconfigured or terminated by a proxy.

#### Format

```
request / response body:
  magic      "SGP1"                      4 bytes
  key id     length-prefixed string      (cleartext, selects the secret; later: one per user)
  salt       16 random bytes             (fresh per request)
  frames     repeated:
    flags+len  uint32 big endian         (high bit = final frame, rest = ciphertext length)
    ciphertext AES-256-GCM, plaintext ≤ 1 MB
    tag        16 bytes
```

- Keys: `HKDF-SHA256(secret, salt, "sgp req")` for the request, `HKDF-SHA256(secret, salt, "sgp resp")` for the response. Every request uses fresh keys.
- Nonce per frame: 12 bytes = frame counter. Unique because each key is used for one stream only.
- AAD per frame: magic, key id, salt, frame index, final flag. Frames can't be reordered, dropped or truncated without detection; a missing final frame is an error.
- Frame 0 is a JSON header. Request: `{"op": "put", "time": 1766244600, "params": {...}, "compress": "gzip"}`. Response: `{"status": "ok", ...}` or an error.
- Following frames carry the payload stream (tar for `get`/`put`, data for chunks). Compression (gzip) is applied inside, before encryption, per stream.
- Streaming works in both directions with constant memory: PHP encrypts/decrypts frame by frame with `openssl_encrypt`/`openssl_decrypt` (`aes-256-gcm`, `OPENSSL_RAW_DATA`).

#### Replay protection

- `time` in the header must be within ±300 s of server time.
- The salt is remembered for that window (guarded file in the data dir); a repeated salt is rejected.

#### HTTP level

- Requests: `Content-Type: application/octet-stream`, read via `php://input`. If the probe finds that blocked, the CLI switches to `multipart/form-data` with the envelope as a single file field (looks like an ordinary upload). Multipart is subject to `upload_max_filesize` and goes through a temp file, so batches get smaller in that mode.
- Responses: always `200`, `Content-Type: application/octet-stream`, no `Content-Encoding` header, so neither WAF nor proxy tries to decode or inspect them. Errors are reported inside the envelope.
- Requests that don't decrypt get a bare `404`, so the helper isn't identifiable.
- No HTTP Range: resuming is done with an `offset` parameter inside the envelope.

#### Other auth measures

- HTTPS required (helper refuses plain HTTP unless explicitly allowed for testing).
- Optional IP allowlist in the helper constants.
- If `ext-openssl` is missing, the helper answers every request with the fixed plaintext `SGP-NO-OPENSSL`, so `sgp init` can report it clearly.

#### Plain mode (testing only)

`--insecure-plain` sends unencrypted bodies with an HMAC signature header. Only accepted if the helper was rendered with `SGP_ALLOW_PLAIN = true`. Meant for local tests with `php -S` and protocol debugging, never for production.

### Path safety

- All paths are relative to `SGP_ROOT`, normalized, `..` rejected.
- After resolving, `realpath` of the parent must lie inside `SGP_ROOT`.
- Symlinks are synced as symlinks and never followed or written through (see below).
- The helper itself and `SGP_DATA_DIR` are never listed, read or written by file ops.

### Operations

| Op | Purpose |
|---|---|
| `info` | PHP version, limits (`max_execution_time`, `post_max_size`, `upload_max_filesize`, `memory_limit`), features (lint, zlib, exec), helper version, server time |
| `manifest` | list files under one or more prefixes with size, mtime, mode, sha1; sharding, excluded directories |
| `get` | stream a tar of the requested paths |
| `read` | stream one file from an offset (resumable downloads) |
| `put` | accept a tar stream, write atomically with compare-and-swap and optional syntax check |
| `upload` | chunked upload of a large file (offset, final chunk commits with compare-and-swap) |
| `delete` | delete files (compare-and-swap, moved to trash) and empty directories |
| `mkdir` | create directories |
| `echo` | consume a body, send back N bytes (probe) |
| `trash_list` / `trash_get` | list and fetch versions in the server trash |
| `journal` | journal entries: latest per path, or since a time |
| `locks` / `lock` | list, set and release advisory locks |
| `key` | list, add, remove keys |
| `self_update` | stage, commit or abort a new helper |

### Manifest and hash cache

Hashing 21k files on every status is the expensive part, not the transfer of the list. So:

- The helper keeps a hash cache in `SGP_DATA_DIR/hashcache` keyed by `(path, size, mtime, inode)`. Only changed files are rehashed. A no-change manifest is then just a stat walk (~0.2–0.5 s for 21k files).
- **Sharding**: the client requests `shard=i&shards=n`. The helper assigns files by `crc32(path) % n`. Each shard is a full walk but only hashes and returns its own share; the client sends `n` requests in parallel. Keeps every request well below `max_execution_time` even on a cold cache.
- Offset-based pagination is deliberately not used: it needs a stable order and a full walk per page anyway.
- Response is gzipped JSON lines: `{"p":"src/index.php","s":4211,"m":1766244601,"o":"0644","h":"3f78..."}`.
- Optional later: delta mode where the client sends its known `(path, size, mtime)` and gets only differences.

### `get`: tar stream

- The client sends a list of paths, the helper streams a tar inside the envelope, gzipped inside for compressible batches.
- The PHP tar writer supports PAX headers for long paths (>100 chars) and large files (>8 GiB).
- Every entry carries PAX records `SGP.sha1` and `SGP.mode`, so the client verifies integrity per file.
- Output buffering and `zlib.output_compression` are disabled. Files are sent with `fread`/`echo`/`flush` in 1 MB chunks. Memory use stays constant.
- On Linux, `max_execution_time` doesn't count stream I/O, so long downloads mostly work. Proxy/FastCGI timeouts still apply, which is why batches are limited by bytes.
- Large single files: `get` with `offset` → resumable.

### `put`: tar stream with compare-and-swap

- The client streams a tar. Each entry carries PAX records:
  - `SGP.expect` — sha1 the remote file must currently have (empty = must not exist, `*` = force)
  - `SGP.sha1` — hash of the new content
  - `SGP.mode` — file mode
- For each entry the helper:
  1. writes it to a temp file in the target directory (`.name.sgp-tmp-XXXX`)
  2. verifies `SGP.sha1`
  3. optionally lints it (`.php`, if enabled and `exec` available)
  4. checks the current remote hash against `SGP.expect` **immediately before** the rename
  5. moves the old version to `SGP_DATA_DIR/trash/` (server-side safety history)
  6. `rename()`s the temp file into place (atomic, no visitor ever sees a half-written PHP file)
  7. appends to the journal
- The response lists the result per file: `ok`, `conflict` (with the current remote hash), `lint-failed` (with message), `error`.
- `post_max_size` limits raw POST bodies, so batches stay under the limit reported by `info` (adapted on failures, see section 14) and large files use the chunked upload.

### Chunked upload

`upload-begin` (path, size, sha1, expect) → upload id; `upload-chunk` (id, offset, data) appends to `SGP_DATA_DIR/chunks/<id>`; `upload-commit` (id) runs steps 2–7 above. Interrupted uploads resume from the last confirmed offset. Stale chunk files are cleaned after 24 h.

### Self-update

`sgp helper update` (op `self_update`):

1. **stage**: the new helper is written next to the current one as `sgp.new-<random>.php` (a reserved name: never listed or written by file ops; stale ones are removed after an hour).
2. The client calls `info` on the staged file's URL and checks the version (see Versions below).
3. **commit** (on the old helper): copy `sgp.php` → `sgp.php.bak` (not executable as PHP), rename the staged file to `sgp.php`, invalidate the opcache.
4. The client calls `info` on the normal URL again.

If the self-test fails, the staged file is removed (**abort**) and the old helper stays active. Important because without FTP a broken helper could not be repaired by the tool.

### Versions

`sgp` and the helper are released together and must match exactly. Every request carries the client version (`v` in the request header).

- **Helper side.** All ops except `info` and `self_update` are refused with code `version` unless `v` equals `SGP_VERSION`. The message says which side to update: an older (or unversioned, before 0.4.0) sgp is told to update sgp, a newer one to run `sgp helper update`. This also stops colleagues with an outdated sgp.
- **Client side.** Before any op except `info` and `self_update`, the client compares the helper version from `info` (cached for 10 minutes; a mismatch is confirmed with a fresh `info`) and refuses with the same advice. This covers helpers before 0.4.0, which don't check. `sgp info` prints the versions and then fails on a mismatch.
- **`info` never changes.** It is the one op every sgp and every helper understand, so versions can always be compared.
- **Update protocol.** `self_update` has its own version, independent of the helper version: the helper lists the ones it accepts in `info.update_protocols` (helpers before 0.4.0 don't report it and speak 1). sgp keeps every update protocol it ever spoke (`helper.UpdateProtocols`) and uses the newest one both sides know, so any older helper can be replaced. If there is none in common, sgp says so and points to `sgp helper install` (FTP) or a manual upload.
- **No silent downgrade.** `sgp helper update` refuses to replace a newer helper (client check, plus the helper refuses to stage from an older or unversioned sgp); `--downgrade` overrides both.

`sgp helper rotate-key` replaces the client's secret. For the key in the helper file, the new secret is written to `.sgp/secret.new` first, the helper re-rendered with it and installed as above (the staged helper is tested with the new secret), and only then `.sgp/secret` replaced. For keys added with `sgp key add`, the key in the data dir is replaced the same way.

### Bootstrap

Without FTP, the helper is uploaded manually once (hoster file manager, etc.). `sgp init` renders it with a fresh key to `.sgp/sgp.php` and tells the user where to put it. With an `ftp:` section, `sgp helper install` uploads it (temp name + rename) and checks that it answers; that is also the repair path for a broken helper.

---

## 8. Transfer strategy

- **Batching**: files are grouped into tar batches up to `batch_bytes` (uncompressed), sent over `workers` parallel connections.
- **Compression**: per batch. Text-like files (php, js, css, html, json, xml, svg, sql, txt, md, …) go into compressed batches at a low gzip level. Already-compressed formats (jpg, png, gif, webp, avif, mp4, webm, zip, gz, pdf, woff2, …) go into raw batches. Unknown extensions: quick compressibility check on the first 64 KB. Saves CPU on throttled shared hosts.
- **Large files** (> `large_file`): downloaded individually with offset/resume, uploaded with chunked upload.
- **Integrity**: every file is verified by sha1 after transfer, on both sides.
- **Local writes**: download into `.sgp/tmp/`, verify, then rename into place. Local files never end up half-written either.

---

## 9. Commands

Global flags: `-C <dir>` (working copy, default: search upwards for `.sgp/`), `--dry-run`, `-y/--yes`, `-v/--verbose`, `-q/--quiet`, `--json`, `--transport helper|ftp`, `--no-color`.

All path arguments are relative to the current directory and narrow the operation further within the configured subtree.

| Command | Description |
|---|---|
| `sgp init [url]` | create `.sgp/` with config and key, render helper, check server |
| `sgp clone <url> [dir]` | init + full pull |
| `sgp probe` | run WAF / proxy detection and show the server's capabilities |
| `sgp status [paths]` | show changes since last sync, both sides |
| `sgp diff [paths]` | unified diff local ↔ remote; `--base` local ↔ last sync; `--remote-base` remote ↔ last sync |
| `sgp pull [paths]` | download remote changes |
| `sgp push [paths]` | upload local changes (remote state re-checked via CAS) |
| `sgp sync [paths]` | pull + push in one plan |
| `sgp resolve <paths> --mine\|--theirs\|--merge` | resolve conflicts |
| `sgp watch [paths]` | watch mode |
| `sgp ignored [paths]` | list ignored paths with matching rule |
| `sgp check-ignore <paths>` | explain why a path is (not) ignored |
| `sgp ignore <paths>` | add exact, anchored rules (`/path`, `/dir/`, glob characters escaped) to the root `.sgpignore`, or with `--here` to the one in the cwd, or with `--ignorefile <dir or file>` to the one in that directory (paths must lie below it; rules are relative to it); paths are absolute or relative to the cwd; already ignored paths are reported and skipped |
| `sgp unignore <paths>` | remove the exact rules for paths from the root or nested `.sgpignore` files (all of them, if several match); refuses (and changes nothing) if the path is ignored by a wildcard or any-depth rule, a config rule, a built-in, or an ignored parent. A nested file left empty is removed, the root file is kept |
| `sgp rules [paths]` | show effective modes |
| `sgp history <path>` | list saved versions; `sgp restore <path> <version>` |
| `sgp log` | local operation log; `--remote` shows the server journal |
| `sgp helper render\|install\|update\|rotate-key` | manage the helper |
| `sgp completion bash\|zsh\|fish` | shell completion |

### Plan / apply

Every mutating command first builds a plan, then executes it.

- `--dry-run` prints the plan and exits:

  ```
  push    src/index.php              4.1 KB
  push    src/lib/Cart.php (new)     12.3 KB
  pull    templates/home.twig        2.0 KB   changed remote 14:02
  delete  remote: src/old.php                 (local deleted)
  CONFLICT templates/cart.twig                changed local + remote
  ─ 2 push (16.4 KB), 1 pull (2.0 KB), 1 delete, 1 conflict
  ```

- `--json` gives the same plan machine-readable.
- Later: `sgp plan -o plan.json` + `sgp apply plan.json`.

### Confirmation

- Deletes always need confirmation: `[y]es [n]o [a]ll [q]uit`. "All" applies to the remaining deletes of this run only.
- Deletes are listed in their own section and are never confirmed implicitly by a conflict "all".
- `--yes` confirms everything (for scripts).

---

## 10. Conflicts and merging

Interactive prompt per conflict:

```
CONFLICT templates/cart.twig (changed local + remote, remote changed 14:02)
  [m]ine  [t]heirs  [3]-way merge  [d]iff  [s]kip  [M]ine for all  [T]heirs for all  [q]uit
```

- **mine**: push the local version (CAS against the remote hash we just saw). The overwritten remote version goes to the server trash. For delete-vs-modify conflicts, mine means "delete remote" or "upload as new".
- **theirs**: pull the remote version. The local version goes to `.sgp/history/`. For modify-vs-delete, theirs means "delete local" (also kept in the history).
- **3-way merge**:
  - builtin: `git merge-file -p local base remote` (works without a git repo; `diff3 -m` as fallback). Base is the stored copy from the last sync; without one (added on both sides), everything that differs conflicts.
  - external tool: `merge.tool` (`auto`, a known name, or a template with `{base} {local} {remote} {merged}`; `{merged}` is pre-filled with the builtin result). Known: meld, kdiff3, vimdiff, nvimdiff, VS Code, PhpStorm, IDEA. Started automatically when the builtin merge has conflicts, or directly with `[e]`.
  - After merging, base is set to the remote version. A clean result is pushed right away (if the command may write remotely); a result with markers stays local as a normal local change.
- Binary files: only mine / theirs / skip.
- **Direction rules**: `pull` never writes remotely, `push` never downloads.
  - `pull`: mine means *keep mine*: base is set to the remote version, so the local file shows up as a pending push.
  - `push`: theirs is not offered.
  - `sync` and `resolve`: everything.
- **Conflict-marker guard**: `push` refuses files containing conflict markers (override with `--force-markers`). `status` flags them.
- Non-interactive: `--mine`, `--theirs`, `--merge` (unclean merges are written with markers), default skip with a non-zero exit code.
- Conflicts are computed on every run, not stored. `sgp resolve [paths]` handles only conflicts.

### History and restore

- `.sgp/history/<time>/<path>`: local versions replaced or deleted by sgp, pruned after `history.max_age` (default 30d).
- Server trash (`SGP_DATA_DIR/trash/<utc time>-<rand>/<path>.php`, guarded): remote versions replaced or deleted by sgp, pruned after 30 days (at most once per hour).
- `sgp history [paths]` lists both (`--local` for offline); `sgp restore <path> <id> [-o file]` writes a version into the working copy (the current one goes to the history). Push afterwards to publish it.

### Racy timestamps

A file changed within the filesystem's timestamp granularity may keep its mtime and size. Like git, sgp never trusts an mtime younger than 2 seconds for its fast path: such entries are rehashed and their mtime is stored once it is old enough.

---

## 11. Lint

Syntax check before uploading PHP files (`lint.extensions`, default `.php`, `.phtml`):

- `remote`: the helper parses the uploaded temp file with `token_get_all($code, TOKEN_PARSE)` before the rename. That is the server's own parser and PHP version, and needs no `exec`. Reported as `features.lint` by `info`.
- `local`: `php -n -l` on the content. The local PHP version may differ from the server's.
- `auto` (default): remote if available, else local if `php` exists, else off.
- `off`, or `--no-lint` per command.

A failing file is not uploaded and is reported with the parser's message and line; other files continue. Parse errors are caught; compile-time errors (e.g. redeclared functions) are not.

---

## 12. Watch mode

```
sgp watch [paths] [--poll 30s|off] [--debounce 500ms] [--auto-merge true|false|ask] [--no-pull] [--no-notify] [-y]
```

Defaults come from the `watch:` section of the config.

- **Start**: one full sync of the watch scope with the watch rules below, so watching starts from a consistent state.
- **Local side**: inotify via fsnotify, one watch per directory (21k files are no problem). Ignored directories and `.sgp/` are not watched. New directories get watched immediately and their content is queued. A warning appears if the directory count gets close to `fs.inotify.max_user_watches`.
- **Debounce**: events are collected until nothing happened for `debounce`; then exactly the changed paths are synced (one manifest request for all of them, no sharding).
- **Remote side**: every `poll` interval a full sync of the watch scope runs (cheap thanks to the server's hash cache). It also catches anything the local events missed. Rules with `watch: false` are skipped by the poller.
- **Remote changes**: pulled if `auto_pull` (default), otherwise reported once per version.
- **Conflicts** (`auto_merge`):
  - `true` (default): 3-way merge, applied only if it is clean and the result passes the local PHP syntax check (if `php` is installed). Then it is written locally and uploaded (the server checks syntax again). Otherwise nothing is written or uploaded and a warning appears.
  - `ask`: interactive prompt, as in `sync`.
  - `false`: only warn.
- **Deletes**: confirmed interactively, or propagated with `-y`. Without a terminal and without `-y` they are only reported.
- **Output**: one timestamped line per action (`push`, `pull`, `merged`, …). Problems are shown, and sent as desktop notifications via `notify-send`, at most once per 10 minutes each.
- Pulls and merges never overwrite a file that changed after it was scanned; the change is picked up by the next cycle.
- Auto-merge puts a merged result live without review. The previous remote version is always in the server trash (`sgp history` / `sgp restore`).

---

## 13. Shell completion

Built on cobra's dynamic completion (`ValidArgsFunction`, flag completion functions). Generated for bash, zsh and fish, registered for both `sgp` and `syncgophant`.

Context-aware suggestions:

| Context | Suggestions |
|---|---|
| `sgp push <TAB>` | locally changed files |
| `sgp pull <TAB>` | remotely changed files |
| `sgp resolve <TAB>` | conflicted files |
| `sgp diff <TAB>` | all changed files, any direction |
| `sgp check-ignore <TAB>` | all paths, including ignored |
| `sgp history <TAB>` | files with saved versions |
| other path args | tree paths within the subtree, ignored hidden, directory-by-directory |
| `--merge-tool` | installed merge tools |
| `--transport` | `helper`, `ftp` (if configured) |

zsh and fish show descriptions, e.g. `templates/cart.twig -- conflict (local+remote)`.

Data source:

- The local tree is scanned (stat fast path; only changed files are hashed).
- The remote manifest is fetched within `completion.timeout` (default 300ms, `0` = cache only). If that runs out, the manifest cached by the last full status/sync (`.sgp/cache/manifest.json`) is used, and a detached `sgp __refresh` updates the cache for the next TAB (at most every 30 s).
- Long candidate lists are collapsed to the next path segment, so big trees complete directory by directory. Changed-file completions include their parent directories.
- Paths are offered relative to the current directory. The root command is named after the invoked binary, so `syncgophant completion zsh` registers for `syncgophant`.

---

## 14. Server capabilities and limits

### Dynamic limits

PHP limits are not configured, they are read live. The CLI calls `op=info` at the start of every run (cached for a few minutes in `.sgp/server.json`, so completion and watch don't call it constantly) and derives:

- `post_max_size`, `upload_max_filesize` → batch and chunk size for uploads (with safety margin)
- `max_execution_time` → how much work one request may do (manifest shards, hashing on cold cache)
- `memory_limit` → upper bound for anything the helper buffers
- `exec` / `disable_functions` → remote lint available?
- zlib, openssl → compression, encrypted envelope
- PHP and helper version → compatibility checks

The CLI manages all of it. `transfer.*` values in the config are only optional upper bounds.

Some limits are invisible to PHP: proxy or web server body limits (nginx `client_max_body_size`, CDN limits), FastCGI timeouts, rate limiting. So the CLI also adapts at runtime:

- HTTP 413 or connection reset on upload → halve the batch/chunk size, retry, remember the learned limit in `.sgp/server.json`.
- Timeout / 504 on manifest or download → more shards, smaller batches.
- 429 / 503 → reduce parallel workers, exponential backoff.
- Learned limits expire after a while and are probed upwards again, in case the host changed something.

### Learned limits and request mode

- `.sgp/server.json` caches `info` for 10 minutes and stores what was learned: the request mode (`raw` or `multipart`) and an upload limit if something below PHP's limit rejected requests.
- On HTTP 413 or a dropped connection while uploading, the batch is split in half and retried; a single file that is too big goes up in chunks of half the size. The failing size is remembered for 7 days.
- `transfer.request_mode: auto | raw | multipart` overrides the probed mode.

### WAF detection

`sgp probe` (also run automatically by `init` and after suspicious failures) checks whether something between client and helper interferes:

- request bodies containing PHP code, SQL-like strings, `../` paths
- binary bodies, `application/octet-stream` vs `multipart/form-data`
- responses containing PHP source
- large bodies, streaming
- if `application/octet-stream` is blocked, whether `multipart/form-data` works → switch request mode
- HTTP basic auth in front of the helper (credentials configurable)

Typical signatures: 403 with a hoster error page, 406, 501, a reset connection, or a response that isn't from the helper (missing signature header).

---

## 15. Security

- The helper can write files, so it is security-relevant. It must be treated like an admin interface.
- HTTPS only, plus the always-on encrypted envelope (AES-256-GCM, per-request keys via HKDF, replay protection).
- Strict jail to `SGP_ROOT`, no symlink following, never touches itself or its data dir.
- `SGP_DATA_DIR` is assumed to be publicly reachable. Every file in it is a `.php` file with an `<?php exit; ?>` guard, the directory name is random, plus `index.php` and `.htaccess` as extra layers (section 7).
- `sgp helper rotate-key` replaces the key (via the helper itself).
- Local secrets: `$SGP_SECRET`, keyring (Secret Service, when available), or `.sgp/secret` with mode 0600. Never in the config.
- FTP: TLS (`explicit`) by default; plain FTP needs `tls: none` explicitly and prints a warning, since it sends the password in cleartext.

---

## 16. Multiple users

- **Keys**: one key per user. The key id is the user's name (`sgp init` defaults to `$USER`). The key in the helper file is the admin's; more are added with `sgp key add <id>` (stored guarded in the data dir as `keys.php`, so helper updates keep them). `sgp key list`, `sgp key remove <id>` (revokes immediately). All keys have the same rights.
- **Journal**: every write (put, delete, mkdir, rmdir, helper update) is appended to `SGP_DATA_DIR/journal.php` with time, user, path, old and new hash; rotated at 4 MB (one old file kept).
  - `sgp log [path] [--since 7d]` shows it.
  - `status`, `pull`, `push` and `sync` annotate remote changes: `pull hello.txt modified (by anna, 5m ago)` — only if the journal's last entry matches the remote content.
- **Advisory locks**: `sgp lock <paths> [-m why]`, `sgp unlock`, `sgp locks`. A lock on a directory covers its content. Others see `(locked by …)` in status; their pushes and remote deletes of locked paths are held with a message unless `--ignore-locks`. Only the holder can unlock, others need `--force`. Locks are not enforced by the helper itself.
- The full manifest scan stays the source of truth, because someone may edit through plain FTP or the hoster's file manager and bypass the journal.

---

## 17. FTP

Optional, only active when the `ftp:` section is configured:

```yaml
ftp:
  host: ftp.example.com
  port: 21                # default 21 (990 for implicit TLS)
  user: web123
  tls: explicit           # explicit (default) | implicit | none
  dir: /htdocs            # directory of the helper on the FTP server
  insecure_skip_verify: false
```

- Used for `sgp helper install`: first install and repair of the helper. Password from `$SGP_FTP_PASSWORD` or prompted.
- Not implemented: syncing over FTP. All syncing goes through the helper; with a working helper there is no need for it, and FTP can't do hashes or compare-and-swap.

---

## 18. Implementation notes

- Go, Linux only for now. Keep paths as `/`-separated relative strings internally anyway.
- Dependencies (planned): `spf13/cobra` (CLI + completion), `go.yaml.in/yaml/v3` (config), `fsnotify/fsnotify` (watch), `jlaffaye/ftp` (fallback). Everything else from the standard library (`archive/tar`, `compress/gzip`, `crypto/aes`, `crypto/cipher`, `crypto/hkdf`, `crypto/sha1`, `net/http`).
- gitignore matcher: own implementation (small, fully tested) or a small library — decide during milestone 1.
- Merge: shell out to `git merge-file` if present; else a builtin diff3 (`diff3 -m` exists on most systems as a fallback).
- Testing:
  - transport-level tests against a local-directory transport
  - integration tests run `sgp.php` with `php -S` locally (PHP is installed) — real protocol, real tar streams, no server needed
  - PHP helper tested against PHP 7.4 (docker image) and current 8.x
- Release: goreleaser for linux/amd64 and linux/arm64, `sgp` + `syncgophant` symlink, completion files included.

---

## 19. Milestones

1. **Foundation** (done)
   helper: envelope, `info`, `manifest` (hash cache, shards), `get` (tar stream), `put` (tar stream + CAS), `delete`
   CLI: `init`, `clone`, `status`, `diff`, `pull`, `push`, `sync`, `.sgpignore`, `ignored`, `check-ignore`, `--dry-run`, confirm with all
2. **Conflicts** (done)
   mine / theirs / 3-way merge (builtin + external), `resolve`, conflict-marker guard, history, server trash, `history`/`restore`
3. **Comfort** (done)
   completion (dynamic, network budget with cache fallback and background refresh), rules/modes with `hold`, `rules` command, `probe` with multipart fallback, adaptive upload limits (split on 413), resumable downloads, server-side lint
4. **Watch** (done)
   inotify + debounce, remote poll, auto-pull, auto-merge, notifications
5. **Extras** (done)
   helper self-update and key rotation, per-user keys, journal with annotations, advisory locks, `plan`/`apply`, FTP install/repair of the helper (no FTP sync transport)

---

## 20. Open questions

None at the moment.

## 21. Symlinks

Symlinks are synced as links. Only the target text is compared and transferred; neither side ever follows a link.

- **Hash.** A link's content hash is `l:` + sha1 of its target. The prefix keeps it distinct from any file hash, so the planner treats links like files: a retarget is a modification, and a file replaced by a link (or the reverse) is a normal content change with the usual compare-and-swap.
- **Manifest.** The helper reports links as type `l` with `k` (target), `s` (target length) and `h` (link hash). A helper before 0.3.0 sends no target; such links are skipped with a hint to run `sgp helper update`.
- **Pull.** No download: the target comes from the manifest. The link is created under a temporary name and renamed into place.
- **Push.** A tar entry of type symlink (`linkpath` PAX record for long targets) with `SGP.expect` and `SGP.sha1` = link hash. The helper creates the link under a temporary name with `symlink()` and commits it like a file. `op=info` reports `features.symlink`; without it, pushes of links fail with a clear message.
- **Never through a link.** The helper refuses writes whose parent path contains a symlink; only the final component may be a link, which `rename`/`unlink` replace or remove without following. Locally, writes below a symlinked directory are refused the same way. The manifest doesn't descend into linked directories, and the local scan doesn't either.
- **No chmod, no trash copy.** Modes are not carried over to or from links (chmod follows links). Replaced or deleted links are not copied to the trash (that would read through them); the journal records the old and new target (`ok`, `nk`).
- **Conflicts.** Links can't be merged: mine or theirs only; automatic merge in watch mode leaves link conflicts alone. A link vs a directory is a manual conflict.
- **History.** A replaced local link is kept in `.sgp/history` as a link; `sgp restore` recreates it.
- **Targets are verbatim.** Absolute targets mean the same path on both machines, which usually differs between the server and the working copy. Relative targets inside the tree are the portable choice.

