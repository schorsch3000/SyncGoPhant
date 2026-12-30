# SyncGoPhant developer reference

This document describes how SyncGoPhant (`sgp`) works internally: architecture, sync model, wire protocol, helper internals, versioning, and how to build, test and release it. For using sgp see [usage.md](usage.md), for `.sgp/config.yaml`, `.sgpignore` and modes see [configuration.md](configuration.md), and for installing and running the PHP helper see [server.md](server.md).

Repository: <https://github.com/schorsch3000/SyncGoPhant>, Go module `github.com/schorsch3000/SyncGoPhant`.

---

## 1. Overview and architecture

SyncGoPhant has two parts:

- **`sgp`**: a Go CLI on the developer's Linux machine. It scans the working copy, fetches the remote manifest, builds a plan, and runs transfers. `syncgophant` is an alias (symlink); the root command and the generated completion scripts are named after the binary they were invoked as.
- **`sgp.php`**: a single-file PHP helper on the webspace. It is developed as its own PHP project in `helper/` and built into `internal/helper/sgp.php`, which the Go binary embeds (section 5). PHP 7.4 compatible and clean on PHP 8.x. Requires `ext-openssl` and `hash_hkdf` (PHP 7.1.2+); uses zlib (`deflate_init`) if available. It lists and hashes files and transfers them over HTTPS.

All syncing goes through the helper. FTP (`internal/ftpx`) is used only to install or repair the helper itself; it can't do hashes or compare-and-swap.

```
local (Linux)                                         webspace
+-------------------------------------+               +------------------------------+
| sgp (cobra CLI, internal/cli)       |               | sgp.php                      |
|  project: config, secret, ignore    |    HTTPS      |  envelope (AES-256-GCM)      |
|  scan:    local tree, sha1          |  POST, one    |  jail + reserved paths       |
|  plan:    base x local x remote     |  envelope per |  manifest + hash cache       |
|  syncer:  execute, transfers, watch |  direction    |  get / read / put / upload   |
|  remote:  helper client             | <-----------> |  delete / mkdir              |
|  envelope                           |               |  trash, journal, locks, keys |
|  ftpx:    helper install (optional) | -- FTP -----> |  self_update                 |
+-------------------------------------+               +------------------------------+
```

### Design principles

- **Never overwrite unknowingly.** Three-way change detection by content hash, compare-and-swap on every remote write, re-verification before every local overwrite.
- **Fast on large trees.** A no-change status for ~21,000 files should take well under 5 seconds: stat fast paths on both sides (local state, server hash cache), parallel sharded manifests.
- **Many small files and some big ones.** Small files travel in batched, streamed tar requests; large files are chunked (upload) or resumable (download).
- **Hostile hosting environments.** Shared hosts with WAFs, proxies with body limits and throttled PHP: every body is an opaque encrypted envelope, limits are read from PHP and learned at runtime, nothing is configured by hand.
- **Linux only** for the CLI; paths are kept `/`-separated internally so a port stays possible. sgp is not a version control system: it keeps only a small safety history.

### Package map

| Package | Responsibility |
|---|---|
| `cmd/sgp` | `main`: calls `cli.Execute` and exits with its code. |
| `internal/cli` | cobra commands, flags, prompts, shell completion (dynamic, with network budget), hidden `__refresh` command, `sgp version`. |
| `internal/syncer` | Ties everything together for one working copy: `Analyze` (scan + manifest + plan + modes + annotations), `Execute`, conflict resolution, pull/push transfers, symlinks, lint, saved plans (`plan`/`apply`), watch mode, probe, helper update and key rotation, `server.json` cache, history. |
| `internal/plan` | Pure planner: compares base state, local tree and remote tree and classifies every path into an action (`Kind`). Also `LinkHash`, scopes, direction filters. |
| `internal/scan` | Walks the local working copy (skipping `.sgp/` and ignored paths), uses the size/mtime fast path from the state and hashes changed files in parallel. `IsText` (binary detection). |
| `internal/state` | `.sgp/state.json`: last-synced state per path, racy-mtime handling, atomic save. |
| `internal/ignore` | `.sgpignore` matching with gitignore semantics (nested files), config `rules` with modes (`sync`, `pull-only`, `push-only`, `ignore`) and `watch: false`, built-in ignores, explanations for `check-ignore`. |
| `internal/project` | Finds and loads a working copy (`.sgp/` upwards, `-C`, `$SGP_DIR`), config struct and defaults, secret (`$SGP_SECRET` or `.sgp/secret`), builds the `remote.Client`, `WriteFileAtomic`, size parsing. |
| `internal/remote` | Helper client: one method per op, request/response envelopes, multipart mode, path mapping between project paths and helper (jail) paths. |
| `internal/remote/remotetest` | Test fixture: renders the helper into a temp docroot and runs it with `php -S`. |
| `internal/envelope` | The encrypted, authenticated framing used for every request and response body. |
| `internal/helper` | Embeds the built `sgp.php`, renders it with a project's configuration, holds `Version` and `UpdateProtocols`. |
| `helper/` (PHP) | Source of the helper: composer project, namespace `SyncGoPhant\Helper`, built into `internal/helper/sgp.php` (section 5). |
| `internal/merge` | 3-way merge via `git merge-file -p` (fallback `diff3 -m`), conflict-marker detection, external merge tools. |
| `internal/ftpx` | Minimal FTP upload (explicit/implicit TLS or plain) for `sgp helper install`. |
| `internal/gitx` | Bare git repositories via the `git` binary: `ls-tree`, a `fast-import` writer (blobs, commits; refs only move fast-forward), push, a non-blocking repository lock, `BlobHash`. |
| `internal/snapshot` | `sgp snapshot`: desired tree from the manifest (with git blob ids), diff against the branch tip, streaming download into fast-import, refetch of files that changed meanwhile, commit message with folder summarization. |

The planner and the executor are separated: `plan.Build` is a pure function over three maps, which makes it easy to test; all side effects live in `syncer`.

### Paths

- Inside sgp, all paths are `/`-separated and relative to the working copy root ("project paths").
- `remote.Root` (`remote.root` in the config) is the project's subtree inside the helper's jail. `remote.Client` maps project paths to jail paths (`full`) and back (`rel`); entries outside the root are dropped.
- `include` in the config and path arguments narrow the scope (`syncer.Scope`). `plan.Scope` is a list of prefixes; an empty scope means everything.

---

## 2. Sync model

### Three versions per path

Every tracked path has three versions:

- **base**: what both sides agreed on at the last successful sync (`state.json`, plus a content copy in `.sgp/base/` for text files);
- **local**: the working copy;
- **remote**: the file on the server (from the manifest).

Change detection compares **content hashes** (hex sha1). Sizes and mtimes are only a fast path for avoiding rehashing; `plan.Build` never looks at them.

### Hashes

| Entry | Hash |
|---|---|
| Regular file | `sha1(content)` (40 hex chars) |
| Symlink | `"l:" + sha1(target)` (`plan.LinkHash`, `Fs::linkHash` in PHP) |
| Directory | none (the state stores `type: "dir"`) |

The `l:` prefix keeps link hashes disjoint from file hashes, so a retarget is an ordinary modification, and a file replaced by a link (or the reverse) is an ordinary content change with the usual compare-and-swap.

### Local fast path and racy mtimes

`scan.Local` reuses the stored hash if the state entry has the same size and the same local mtime (nanoseconds) and a non-empty hash; otherwise it queues the file for hashing (parallel, `runtime.NumCPU()` workers).

A file modified within the filesystem's timestamp granularity may change again without its mtime changing. Therefore:

- `state.RacyWindow` is 2 seconds. `state.Set` drops (`LocalMtime = 0`) any local mtime younger than that, so the next scan rehashes the file.
- `syncer.refreshMtimes` stores the mtime of unchanged files once it is older than the window, so later scans can skip them again.
- `localUnchanged` (used before overwriting or deleting local files) trusts size+mtime only for non-racy mtimes and otherwise rehashes.
- The helper's hash cache applies the same rule (see section 5).

### Classification

`plan.Build` collects every path from base, local and remote within the scope. Non-directory paths are classified by `fileAction`:

| Local | Remote | Base | Kind | Reason |
|---|---|---|---|---|
| present | present, same hash | none or different | `Record` | identical |
| present | present, same hash | same | (nothing) | |
| present | present, different | none | `Conflict` | added both |
| changed | unchanged | present | `Push` | modified |
| unchanged | changed | present | `Pull` | modified |
| changed | changed (different) | present | `Conflict` | modified both |
| present | absent | none | `Push` | new |
| unchanged | absent | present | `DeleteLocal` | deleted remote |
| changed | absent | present | `Conflict` | modified local, deleted remote |
| absent | present | none | `Pull` | new |
| absent | unchanged | present | `DeleteRemote` | deleted local |
| absent | changed | present | `Conflict` | deleted local, modified remote |
| absent | absent | present | `Forget` | deleted both |
| special file (type `o`) on either side | | | `Skip` | not a regular file |
| remote symlink without target (helper before 0.3.0) | | | `Skip` | helper too old |
| directory on one side, file or symlink on the other | | | `Conflict` | file/symlink vs directory |

"Changed" means the hash differs from the base hash. A first sync of an existing local copy has no base: identical files become `Record`, different ones `added both` conflicts.

All kinds:

| Kind | Direction | Meaning |
|---|---|---|
| `Push` | up | upload the local version |
| `Pull` | down | download the remote version |
| `DeleteRemote` | up | local deleted, delete remote (needs confirmation) |
| `DeleteLocal` | down | remote deleted, delete local (needs confirmation) |
| `MkdirRemote` / `MkdirLocal` | up / down | create a directory on the other side |
| `RmdirRemote` / `RmdirLocal` | up / down | remove an empty directory (needs confirmation) |
| `Conflict` | both | changed on both sides; resolved by strategy or prompt |
| `Record` | both | both sides agree, only update the state |
| `Forget` | both | gone on both sides, drop from the state |
| `Skip` | both | unsupported entry, reported as a problem |
| `Hold` | both | change not transferred because of the path's mode (informational) |

`Kind.IsDelete()` covers the four delete kinds; `Plan.ForDirection` keeps actions of one direction plus direction-neutral ones (used by `pull` and `push`).

### Directories

Directories are entries of their own (including empty ones). Directory mtimes are ignored. They are decided after all files, **deepest first**, so a parent sees the decisions for its children:

| Local | Remote | Base | Kind |
|---|---|---|---|
| present | present | none | `Record` |
| present | present | dir | (nothing) |
| present | absent | none | `MkdirRemote` (new) |
| present | absent | dir | `RmdirLocal`, or `MkdirRemote` if local content remains |
| absent | present | none | `MkdirLocal` (new) |
| absent | present | dir | `RmdirRemote`, or `MkdirLocal` if remote content remains |
| absent | absent | dir | `Forget` |

**Downgraded deletes:** a directory deleted on one side is only removed on the other if nothing below it will still exist there after the plan ran (`remains`). If the other side added or changed content inside it, the delete becomes a mkdir on the deleting side ("deleted remote, but local content remains"), and the content is synced as usual.

### Modes and Hold

After `plan.Build`, `syncer.applyModes` applies the per-path mode from the config rules (see [configuration.md](configuration.md)):

- `pull-only`: actions in the up direction become `Hold` ("local change not uploaded (pull-only)"). Conflicts are decided for the remote: both present → `Pull` with backup of the local version; modified local/deleted remote → `DeleteLocal`; deleted local/modified remote → `Pull`.
- `push-only`: actions in the down direction become `Hold`. Conflicts are decided for the local version: `Push`, or `DeleteRemote` for deleted local/modified remote.
- `ignore`d paths never reach the planner (filtered in the scan and in `toTree`).

`Hold`, `Skip`, `Record` and `Forget` are never saved into a plan file. Watch mode filters `Hold`.

### Symlinks

Symlinks are synced as links; neither side ever follows one.

- The scan and the manifest report links with their target and the link hash; neither descends into linked directories.
- **Pull:** no download; the target comes from the manifest. The link is created under a temporary name (`.name.sgp-tmp-<pid>-<n>`) and renamed into place.
- **Push:** a tar entry of type symlink (Go's tar writer adds a `linkpath` PAX record for long targets) with `SGP.expect` and `SGP.sha1` = link hash. Requires `features.symlink` from `info`.
- **Never through a link:** the helper refuses writes whose parent path contains a symlink (`Paths::safe`, `Paths::mkdirs`); only the final component may be a link, which `rename`/`unlink` replace or remove without following. Locally, `checkLocalParents` refuses writes below a symlinked directory.
- No chmod on links, no trash copy of a replaced or deleted link on the server (that would read through it); the journal records old and new target (`ok`, `nk`).
- Link conflicts can't be merged: only mine or theirs; auto-merge leaves them alone. A link versus a directory is a manual conflict.
- A replaced local link is kept in `.sgp/history` as a link.

### File modes

Modes are recorded, not propagated:

- The manifest reports `o` = `%04o` of `mode & 07777`; it is stored as `remote_mode`.
- On push, the tar header carries mode 0644, which the helper ignores. A replaced remote file keeps the permissions of the file it replaces (`chmod` of the temp file before rename); a new file gets the server's default.
- On pull, a replaced local file keeps its permissions; a new file gets 0644.

### State file

`.sgp/state.json` (`internal/state`):

| Field | Meaning |
|---|---|
| `version` | format version, currently 1 |
| `remote_root` | `remote.root` the state belongs to; `syncer.Open` refuses to run if the config changed it |
| `last_sync` | UTC time of the last `Execute` |
| `files` | map of project path to entry |

Entry fields (`state.File`, all `omitempty`):

| Field | Meaning |
|---|---|
| `type` | `""` = file or symlink, `"dir"` = directory |
| `hash` | agreed content hash (file sha1 or link hash) |
| `size` | size at the last sync |
| `local_mtime` | local mtime in ns, fast path for the scan; 0 if racy |
| `remote_mtime` | remote mtime in s |
| `remote_mode` | remote mode, e.g. `"0644"` |
| `base_stored` | a content copy exists in `.sgp/base/` |

Writes are atomic (temp file + rename via `project.WriteFileAtomic`) and happen after each phase of `Execute`, so a crash loses little.

### Base copies

`.sgp/base/<path>` holds the content at the last sync for 3-way merges. Only text files up to 8 MiB (`maxBaseSize`) are kept; a file is binary if its first 8000 bytes contain a NUL byte (`scan.IsText`). Symlinks never get a base copy. Copies are removed when the path is forgotten or deleted, together with empty parent directories inside `base/`.

### History

- **Local:** `.sgp/history/<YYYYMMDD-HHMMSS>/<path>` (one directory per `Execute` run, local time). It receives local versions replaced by a pull with `Backup` (theirs, pull-only conflicts) and local files removed by `DeleteLocal` (moved, not copied). Runs older than `history.max_age` (default 30 days, Go duration or `<n>d`) are pruned at the start of each `Execute`.
- **Server:** the helper's trash (section 5). `sgp history` and `sgp restore` combine both.

### Other local files

| File | Purpose |
|---|---|
| `.sgp/config.yaml` | configuration ([configuration.md](configuration.md)); written only by `init` and `clone` (which also stores the server's data dir), probe results go to `server.json` |
| `.sgp/secret` | base64 shared secret (0600), unless `$SGP_SECRET` is set |
| `.sgp/secret.new` | pending secret during `sgp helper rotate-key` |
| `.sgp/sgp.php` | the last rendered helper (0600) |
| `.sgp/server.json` | cached server info and learned limits (section 7) |
| `.sgp/cache/manifest.json` | remote manifest of the last full (unscoped) run |
| `.sgp/cache/refresh.stamp` | rate limit for background refreshes |
| `.sgp/tmp/` | download temp files and resumable `partial-*` files |
| `.sgp/plan.json` | default file for `sgp plan` / `sgp apply` |

---

## 3. Execution

### Order in `syncer.Execute`

With `--dry-run` the plan is only printed. Otherwise:

1. Prune old history runs.
2. **Ask first, so the user isn't interrupted mid-transfer:** resolve conflicts (`resolveConflicts`, which may prompt, merge, or fetch the remote version), then confirm deletes (`[y]es [n]o [a]ll [q]uit`; without a TTY and without `--yes` they are reported as not deleted). Deletes produced by an explicit conflict decision are not asked again.
3. `Record` and `Forget` update the state.
4. Lock enforcement: pushes and remote deletes of paths locked by another user are dropped and reported (unless `--ignore-locks`).
5. `MkdirLocal` (sorted), `MkdirRemote` (one `mkdir` request). Save state.
6. Pull (links, then large files, then batches). Save state.
7. Push (links, then batches, then large files). Save state.
8. `DeleteLocal`, `DeleteRemote`, `RmdirLocal`, `RmdirRemote` (directory removals deepest first).
9. `Skip` actions are reported as problems; `last_sync` is set; state is saved (deferred).

The `Report` collects counts, entries (used by watch mode output), notes and problems; any problem makes the command exit non-zero.

### Conflict strategies

`Strategy`: `Ask` (prompt if interactive, else skip), `Skip`, `Mine`, `Theirs`, `Merge` (unclean results are written with markers), `AutoMerge` (only clean merges that pass the local lint, used by watch mode). The direction limits what is possible: with direction down (`pull`), mine means "keep mine" (rebase to the remote version so the local file becomes a pending push); with direction up (`push`), theirs is refused. File-vs-directory conflicts are always manual. User-facing behavior is in [usage.md](usage.md).

### Compare-and-swap

No remote write is blind:

- **Put / upload:** each file carries `expect`: the remote hash the plan saw, `-` if the file must not exist (`remote.ExpectAbsent`), or `*` to overwrite whatever file or link is there (`remote.ExpectAny`; never a directory). The helper checks the current hash under the commit lock immediately before the rename and answers `conflict` (with `current`) on mismatch. sgp then reports "changed remotely since the scan".
- **Delete:** files need `expect` as above; directories are only removed if empty (`not-empty` otherwise).
- **Local side:** before a pull overwrites, or a delete removes, a local file, `localUnchanged` verifies it still has the scanned hash (or still doesn't exist). Downloads are verified against the manifest hash ("changed remotely during transfer, run again" on mismatch). For pushes, the file is stat'ed before and after reading; if it changed meanwhile, the stored local mtime is 0 so the next scan rehashes.

### Saved plans (`sgp plan` / `sgp apply`)

`sgp plan` writes `SavedPlan` (`version`, `created`, `remote_root`, `actions`) to `.sgp/plan.json` or `-o file`. Each `SavedAction` has `kind`, `path`, `dir`, `local` and `remote` (content hash, `"dir"`, or empty if absent) and `reason`. Record/Forget/Hold/Skip are omitted.

`sgp apply` refuses a plan for another `remote_root`, re-analyzes only the plan's paths, and keeps only actions whose kind and both hashes are unchanged (`SavedPlan.Match`). Others are **stale**: they are skipped and reported ("changed since the plan was made") and make the command fail. The plan file is removed only after a fully successful apply.

---

## 4. Wire protocol

### HTTP level

- Every request is `POST <helper URL>` with an envelope as the body. Nothing meaningful is in the URL or in headers.
- Raw mode: `Content-Type: application/octet-stream`, read from `php://input`.
- Multipart mode (for firewalls that block octet-stream bodies): `multipart/form-data` with the envelope as the file field `f` (filename `data.bin`). The helper reads `$_FILES['f']`. Subject to `upload_max_filesize`.
- The client builds the request body in memory, then sends it with a fixed `Content-Length`. Responses are streamed.
- Successful responses: HTTP 200, `Content-Type: application/octet-stream`, `Cache-Control: no-store`, `X-Accel-Buffering: no`, no `Content-Encoding`. Output buffering and `zlib.output_compression` are disabled; `set_time_limit(0)` is attempted.
- The helper answers with a bare HTML **404** for: non-POST requests, plain HTTP without `SGP_ALLOW_HTTP`, a client IP not in `SGP_ALLOW_IPS`, a wrong magic, an unknown key id, a frame-0 that doesn't decrypt or isn't a JSON object, or a final frame 0. The helper thus isn't identifiable without the secret.
- If `ext-openssl` or `hash_hkdf` is missing, every request gets the plaintext `SGP-NO-OPENSSL`.
- Client error mapping: `SGP-NO-OPENSSL` → clear message; 404 → "wrong URL, wrong secret, or plain HTTP not allowed"; any other status or a body not starting with `SGP1` → `remote.StatusError` (status + snippet; "WAF or proxy?"). 413 and dropped connections drive the adaptive upload limit (section 7). The response preamble must echo the request's key id and salt.

### Envelope (`internal/envelope`)

```
preamble: "SGP1" | u8 len(keyID) | keyID (1..255 bytes) | salt[16]
frames:   u32 big endian (bit 31 = final, bits 0..30 = len(ciphertext + tag)) | ciphertext | tag[16]
```

- **Keys:** `HKDF-SHA256(secret, salt, info, 32 bytes)` with info `"sgp req"` for the request and `"sgp resp"` for the response. The salt is fresh per request and reused by the response, so each key encrypts exactly one stream.
- **Cipher:** AES-256-GCM, plaintext at most 1 MiB per frame (`MaxFrame`), 16-byte tag.
- **Nonce:** 12 bytes, 4 zero bytes followed by the frame index as u64 big endian.
- **AAD:** preamble bytes, frame index (u64 BE), final flag (one byte 0/1). Frames can't be reordered, dropped, moved between streams, or truncated; a missing final frame is an error (`ErrTruncated`).
- **Frame 0** is the JSON header and is never final. The payload stream follows in frames 1..n; the last frame is final and may be empty.
- Payload compression (gzip, level 2) is applied inside the stream, before encryption.
- If the helper fails after it sent the response header, it exits without a final frame; the client sees a truncated stream.

### Request header (frame 0)

```json
{"op": "put", "time": 1766244600, "params": {...}, "v": "0.4.0", "gzip": true}
```

| Field | Meaning |
|---|---|
| `op` | operation name |
| `time` | client unix time; must be within ±300 s of server time (`SGP_CLOCK_SKEW`), else error `clock` |
| `params` | op parameters (object) |
| `v` | client version (`helper.Version`); checked for all ops except `info` and `self_update` |
| `gzip` | the request payload is gzip-compressed (used for compressible `put` batches) |

### Replay protection

After frame 0 authenticated, the helper checks `time` and stores the salt (hex) with its arrival time in `salts.php` in the data dir under the `salts` lock. A repeated salt fails with `replay`. Entries older than 2 × 300 s are pruned on each request.

### Response header

Frame 0 of the response is `{"ok": true, ...}` or `{"ok": false, "code": "...", "error": "..."}`. The client turns `ok: false` into `remote.Error{Code, Message}`.

Error codes: `auth`, `truncated`, `protocol`, `config`, `clock`, `replay`, `op` (unknown op), `version`, `path`, `conflict`, `io`, `integrity`, `missing`, `offset`, `unsupported`, `key`, `lint`, `internal` (any other PHP `Throwable`).

### Per-path results

`put`, `upload` (final), `delete`, `mkdir` and `lock` report results per path:

| Field | Meaning |
|---|---|
| `path` | jail path (the client maps it back to a project path) |
| `status` | `ok`, `conflict`, `missing`, `exists`, `not-empty`, `lint`, `locked`, `error` |
| `current` | current remote hash on `conflict` (`-`, `dir`, `other`, a sha1 or link hash) |
| `hash`, `size`, `mtime`, `mode` | the committed file (put/upload), `mode`/`mtime` for mkdir |
| `code`, `error` | error code and message |

### Operations

All paths in params are jail-relative (`remote.Client` prepends `remote.root`). Paths must not be absolute, end in `/`, contain `\`, NUL, empty, `.` or `..` components; `""` is the jail root.

| Op | Params | Request payload | Response |
|---|---|---|---|
| `info` | none | none | header only, see below |
| `manifest` | `prefix` or `prefixes`, `exclude`, `shard`, `shards`, `gzip` | none | JSON lines (gzipped if `gzip`) |
| `get` | `paths`, `gzip` | none | tar stream (gzipped if `gzip`) |
| `read` | `path`, `offset` | none | header `size`, `mtime`; raw bytes from `offset` |
| `put` | none | tar stream (gzipped if header `gzip`) | header `results` |
| `upload` | `id`, `path`, `offset`, `final`, `sha1`, `expect`, `lint` | chunk bytes | header `offset`, or `result` on the final chunk |
| `delete` | `items: [{path, type: f\|d, expect}]` | none | header `results` |
| `mkdir` | `paths` | none | header `results` |
| `echo` | `back` | arbitrary bytes | header `received`, `sha1`; then `back` random bytes (max 256 MiB) |
| `trash_list` | `prefix` | none | JSON lines `{id, p, s}` |
| `trash_get` | `id`, `path` | none | raw content |
| `journal` | `paths`, or `since`, `prefix`, `limit` | none | JSON lines |
| `locks` | none | none | header `locks`, `user` |
| `lock` | `paths`, `unlock`, `force`, `message` | none | header `results` |
| `key` | `action` (`list`\|`add`\|`remove`), `id`, `secret`, `replace` | none | header `builtin`, `added`, `user` |
| `self_update` | `update_protocol`, `version`, `action` (`stage`\|`commit`\|`abort`), `sha1`, `downgrade`, `name` | helper source (stage) | header `name` (stage) |

#### `info`

Header fields: `ok`, `helper_version`, `protocol` (1), `update_protocols` (array, since 0.4.0), `php_version`, `os`, `server` (`SERVER_SOFTWARE`), `time`, `root` (resolved jail), `data_dir` (the rendered `SGP_DATA_DIR` setting as written, since 0.5.0), `limits` (`post_max_size`, `upload_max_filesize`, `memory_limit` in bytes; `max_execution_time`, `max_input_time` in seconds) and `features` (`exec`, `zlib`, `set_time_limit`, `lint`, `symlink`). `info` is frozen; see section 6.

#### `manifest`

- `prefixes` (watch mode sends the changed paths) overrides `prefix`; default is the whole jail. A prefix may name a file.
- `exclude`: directories that are not walked at all (the client sends fully ignored local directories inside the requested prefixes).
- **Sharding:** an entry belongs to shard `crc32(path) % shards` (unsigned, jail path). Every shard request performs the full stat walk but only hashes and emits its own share. The client sends `manifest.shards` requests in parallel (default 4; watch-mode event cycles use 1).
- Skipped: reserved paths (section 5), excluded directories, names containing `.sgp-tmp-`. Symlinked directories are not descended (`lstat`).
- One JSON object per line:

| Key | Meaning |
|---|---|
| `p` | jail path |
| `t` | type: `f` file, `d` directory, `l` symlink, `o` other, `e` unreadable (file or link the helper could not read) |
| `m` | mtime (unix seconds) |
| `o` | mode, `%04o` of `mode & 07777` |
| `s` | size (files), target length (links) |
| `h` | sha1 (files), link hash (links) |
| `k` | symlink target (links; helpers before 0.3.0 omit it) |
| `g` | git blob id, `sha1("blob <size>\0" + content)` (files; only with `githash: true`, helpers from 0.6.0) |

With `githash: true` (sent by `sgp snapshot` only) files also get `g`; it is computed in the same pass as the sha1 and cached, so normal manifests never pay for it. The client warns about `e` entries and keeps them as type "other", so they are skipped instead of looking deleted. After a full, unscoped manifest the result is stored in `.sgp/cache/manifest.json`.

#### `get`

Streams a ustar tar of the requested regular files (others and missing ones are silently omitted, the client reports them as vanished), followed by two zero blocks. Long names (> 100 bytes) and sizes ≥ 8 GiB use PAX `path`/`size` records. Files are read in 1 MiB chunks; a file that shrinks while reading is padded with zeros so the tar stays valid, and the client detects the hash mismatch. There are no SGP PAX records in `get`; the client verifies every file against the manifest hash.

#### `read`

Streams one regular file from `offset` (resumable downloads). The header carries the current `size` and `mtime`; `offset` beyond the end fails with `offset`, a missing or non-regular file with `missing`.

#### `put`

The request payload is a tar stream. Per entry, PAX records:

| Record | Meaning |
|---|---|
| `SGP.expect` | required: expected current hash, `-` (must not exist) or `*` (any file or link) |
| `SGP.sha1` | required: sha1 of the content, or the link hash for symlink entries |
| `SGP.lint` | `1`: check PHP syntax before committing |

Regular entries (type `0`): the helper validates the path (`safe`), creates parent directories, writes to a temp file `.name.sgp-tmp-<hex>` in the target directory while hashing, verifies `SGP.sha1` (`integrity` on mismatch, `io` if writing failed), optionally lints (`lint` result), and commits with compare-and-swap (see "Commit" in section 5). Symlink entries (type `2`) are created with `symlink()` under a temporary name after verifying that the link hash of the target equals `SGP.sha1`. Other entry types are skipped. The response header lists one result per entry; the whole request body is drained first.

#### `upload` (chunked upload)

- `id`: 16–64 lowercase hex characters, chosen by the client (32 random hex per upload attempt).
- Chunks are appended to `chunks/<id>.php` in the data dir (guarded). `offset` must equal the bytes the helper already has, else `{ok: false, code: "offset", offset: <have>}`; `offset` 0 restarts the upload.
- Non-final chunks answer `{ok: true, offset}`. The client checks it against its own count.
- With `final`, `sha1` and `expect` are required: the helper copies the assembled data into a temp file next to the target, verifies the sha1 (`integrity`), optionally lints (`lint`), commits with compare-and-swap, and answers `{ok: true, result}`. If the size is an exact multiple of the chunk size, the final chunk is empty.
- Chunk files older than 24 h are removed on every `upload` call.

#### `delete`

Items with `type: "d"` are removed only if they are empty directories (`missing`, `conflict` if not a directory or a link, `not-empty`, `ok`). File items need `expect`; under the commit lock the helper compares the current hash (`missing`, `conflict` for directories, specials or mismatches) and then copies the file to the trash, unlinks it and journals the delete.

#### `mkdir`

Creates directories including parents (never through a symlink); `exists` for existing ones, `conflict` if a component is not a directory. Results include `mode` and `mtime`.

#### `trash_list` / `trash_get`

`trash_list` walks `trash/<id>/` and emits `{id, p, s}` per entry under `prefix` (`s` without the guard). `trash_get` returns one entry's content without the guard; `id` must match `YYYYMMDD-HHMMSS-xxxxxx`.

#### `journal`

With `paths`: the latest entry per given path. Otherwise: entries with `t >= since` under `prefix`, the newest `limit` (default 1000), oldest first. Entries are JSON lines (section 5).

#### `locks` / `lock`

Advisory locks are stored in `locks.php` as `{path: {u, t, m}}`. `locks` returns all locks and the caller's key id (`user`). `lock` sets or (`unlock`) releases locks for `paths`; a lock held by another user answers `locked` unless `force`. The helper never enforces locks; sgp does (`enforceLocks`), and a lock on a directory covers its content.

#### `key`

Keys from the helper file (`SGP_KEYS`) are `builtin` and can't be changed through this op. Added keys live in `keys.php` (`{id: base64 secret}`). `add` needs an id matching `[A-Za-z0-9_.@-]{1,64}` and a base64 secret of at least 16 bytes; an existing id needs `replace`, except when replacing your own key. `remove` revokes immediately. All keys have the same rights.

#### `self_update`

- `update_protocol` must be one of `Sgp::UPDATE_PROTOCOLS`, else `version`.
- `stage`: refused with `version` if `version` is empty or older than `Sgp::VERSION`, unless `downgrade`. The payload is the new helper source; it must start with `<?php` and match `sha1`. It is written next to the helper as `<name>.new-<12 hex>.php` (for `sgp.php`: `sgp.new-....php`) with the current file's permissions; the response returns its `name`.
- `commit`: first moves the keys of the current helper file into the data dir's `keys.php` (merged with the keys already there, which win), so users whose key was only in the old file keep access even though the new file was rendered with just the updating user's key. Then it copies the current helper to `<helper>.bak`, renames the staged file over the helper, calls `opcache_invalidate`, and journals `helper-update`.
- `abort`: removes the staged file.
- Staged files older than one hour are removed on every `self_update` call.

The client side (`syncer.UpdateHelper` / `RotateKey` → `installHelper`): fresh `info`; data dir check (`checkHelperConfig`: if the server reports a `data_dir` that differs from `helper.data_dir` in the config, sgp refuses, because added keys, journal, locks, trash and hash cache would be left behind; a missing config value is filled in from the server for this run, with a hint to add it); client-side downgrade check; pick the newest common update protocol; stage; call `info` on the staged file's URL (`StagedURL`) with the secret the new helper will use and check its version; commit (abort on any failure); call `info` on the normal URL again. If the final check fails, the old helper is still on the server as `.bak`.

### Security model

The helper can write files, so it is treated like an admin interface:

- **Always-on envelope.** It authenticates every request (only holders of a key can produce a valid frame, no separate signature scheme), keeps content confidential even if TLS is terminated by a proxy, and defeats WAF/mod_security pattern matching: request and response bodies are random bytes, so uploaded PHP code, SQL-like strings or paths can't trigger rules, and downloaded PHP source isn't inspected.
- **Unidentifiable.** Anything that doesn't authenticate gets a generic 404; the helper's file name can be changed to something inconspicuous.
- **HTTPS only** (`HTTPS`, port 443 or `X-Forwarded-Proto: https`), unless `SGP_ALLOW_HTTP` is rendered in for tests. Optional IP allowlist.
- **Strict jail** to `SGP_ROOT`, no symlink following, never touches itself, its backup, staged updates or the data dir.
- **Data dir assumed public** and protected accordingly (section 5).
- **Keys.** One key per user, the key id is the user's name; all keys have the same rights. Locally the secret comes from `$SGP_SECRET` or `.sgp/secret` (0600), never from the config, so the config can be shared (e.g. by symlinking `.sgp/config.yaml`).
- **FTP** uses explicit TLS by default; plain FTP must be configured explicitly.

### Key rotation

`sgp helper rotate-key` writes a new secret to `.sgp/secret.new` first. If the client's key id is built into the helper file, the helper is re-rendered with the new secret and installed as above (the staged helper is tested with the new secret). For keys added with `sgp key add`, the key in `keys.php` is replaced via `key add` with `replace` and tested with an `info` call. Only then is `.sgp/secret` replaced; on failure the new secret stays in `secret.new`.

### Bootstrap

`sgp init` creates `.sgp/` with config (including a random `helper.data_dir` suffix) and key, and renders the helper to `.sgp/sgp.php` for a one-time manual upload. With an `ftp:` section, `sgp helper install` uploads it (temp name + rename) and checks that it answers; that is also the repair path for a broken helper. `sgp clone` adopts the server's `data_dir` from `info` into the new config, so a later helper update from that copy keeps the server's data. `RenderHelper` takes the data dir from `helper.data_dir`, falling back to `SGP_DATA_DIR` of the previously rendered `.sgp/sgp.php`, and refuses if neither exists.

---

## 5. Helper internals

### Project layout and build

The helper is a composer project in `helper/` (`composer.json`: `php >=7.4`, `ext-json`, `ext-openssl`, `ext-zlib`; platform pinned to PHP 7.4.33; dev dependencies phpunit ^9.6, phpstan ^2.1, rector ^2). Sources use PSR-4 namespace `SyncGoPhant\Helper` in `helper/src/`, one class per file:

| Class | Role |
|---|---|
| `App` | request handling: pre-auth checks, envelope authentication, replay and version checks, op dispatch, error responses |
| `Config` | the rendered configuration (`Config::fromConstants(__FILE__)`), `dataPath()` |
| `Context` | per-request bundle passed to ops: config, paths, user (key id), journal, trash, store |
| `Paths` | jail, data dir, reserved paths, path validation, `mkdirs` |
| `Envelope`, `Opener`, `Sealer`, `Input`, `ByteSource` | envelope framing, decryption, encryption, gzip-decoded payload input |
| `Tar` | tar reader and writer (ustar + PAX) |
| `Fs` | file type, current hash (`Fs::current`), link hash, temp files and links, function availability |
| `Store` | compare-and-swap commit, symlink puts |
| `Trash`, `Journal`, `HashCache`, `Keys`, `Locks` | data dir stores |
| `GuardedFile`, `FileLock` | guarded data dir files, `flock` locks |
| `ReplayGuard` | clock window and salt store |
| `Linter` | `token_get_all` syntax check |
| `Env`, `Json`, `Params` | server/ini access and 404, JSON helpers, typed parameter access |
| `Sgp` | release constants: `VERSION`, `PROTOCOL` (1), `UPDATE_PROTOCOLS`, `MAX_FRAME` (1 MiB), `GUARD`, `CLOCK_SKEW` (300), `TRASH_DAYS` (30), `TRASH_ID` |
| `HelperError` | exception with an error code (`codeName`) |
| `Operation` + `*Op` | one class per op (`InfoOp`, `ManifestOp`, `GetOp`, `PutOp`, `UploadOp`, `DeleteOp`, `MkdirOp`, `ReadOp`, `EchoOp`, `TrashListOp`, `TrashGetOp`, `JournalOp`, `LocksOp`, `LockOp`, `KeyOp`, `SelfUpdateOp`) |

`helper/bootstrap.php` holds the rendered configuration block and calls `App::run(Config::fromConstants(__FILE__))`.

`helper/build.php` (`composer build`) merges everything into **`internal/helper/sgp.php`**:

```
<?php + header comment
declare(strict_types=1);
namespace SyncGoPhant\Helper { use statements; all classes, parents and interfaces first }
namespace { bootstrap: config block, App::run(...) }
```

It checks that every file is in the namespace and declares a class named like the file, orders classes so parents and interfaces come first, and fails on dependency cycles. `internal/helper/sgp.php` is generated but committed (Go embeds it); never edit it by hand. CI fails if it differs from a fresh build.

Composer scripts (run in `helper/`):

| Script | Runs |
|---|---|
| `composer build` | `php build.php` |
| `composer test` | phpunit (`phpunit.xml.dist`, tests in `helper/tests/`) |
| `composer stan` | phpstan (`phpstan.neon.dist`: level max, `phpVersion: 70400`, config constants stubbed in `tests/stubs/config-constants.php`) |
| `composer rector` | `rector process --dry-run` (`rector.php`: PHP 7.4 level; `TypedPropertyFromAssignsRector` is skipped for `Input` and `Sealer` because zlib contexts are resources on PHP 7.4) |
| `composer check` | stan, rector, test, build |

The PHP 7.4 constraint is enforced three ways: the composer platform, phpstan's `phpVersion`, and rector's PHP level. Don't use newer syntax or functions in `helper/src/`.

### Rendered configuration

`helper.Render` / `RenderFrom` replace everything between `//SGP_CONFIG_BEGIN` and `//SGP_CONFIG_END` (in the bootstrap, at the end of the built file) with:

| Constant | Meaning |
|---|---|
| `SGP_KEYS` | `array(id => base64 secret)` built into the file |
| `SGP_ROOT` | jail; `''` = directory of the helper |
| `SGP_DATA_DIR` | data dir, relative to the helper's directory or absolute |
| `SGP_ALLOW_HTTP` | accept plain HTTP (testing only) |
| `SGP_ALLOW_IPS` | allowed client IPs; empty = any |

`RenderFrom` works on any helper source with these markers; tests use it to run released helpers.

### Paths, jail and reserved paths

`Paths` resolves `root` (realpath of the jail), `data` (created if missing), `self` (realpath of the helper) and the staging prefix. `check` validates relative paths; `safe` additionally refuses the root, reserved paths, and any existing symlink among the parent components. Reserved (never listed, read or written by file ops):

- the data dir and everything in it;
- the helper file itself and `<helper>.bak`;
- staged updates (`<helper without .php>.new-*`).

### Data dir guard

The data dir is assumed to be publicly reachable. Every file the helper writes there is named `*.php` and starts with `<?php exit; ?>\n` (`Sgp::GUARD`), so requesting it executes the guard and returns nothing; that includes trash copies of uploaded PHP files and binary chunks. `GuardedFile::read` checks and strips the fixed-length guard; `GuardedFile::write` writes temp + rename. Additionally the helper creates `index.php` (guard only) and an `.htaccess` that denies access on Apache. The directory name gets a random suffix at `sgp init`.

Data dir contents:

| File | Purpose |
|---|---|
| `index.php`, `.htaccess` | defense in depth |
| `salts.php` | replay protection |
| `hashcache.php` | manifest hash cache |
| `journal.php`, `journal.1.php` | journal and its rotated predecessor |
| `locks.php` | advisory locks |
| `keys.php` | keys added with `sgp key add` (kept across helper updates) |
| `trash/<YYYYMMDD-HHMMSS>-<6 hex>/<path>.php` | server trash |
| `trash-pruned.php` | marker for hourly trash pruning |
| `chunks/<id>.php` | chunked uploads in progress |
| `<name>.lock.php` | `flock` files: `commit`, `journal`, `hashcache`, `salts`, `locks` |

### Hash cache

`HashCache` maps a path to `[size, mtime, ctime, inode, sha1]`, plus the git blob id as a sixth element once a `githash` manifest computed it (a cached entry without it is rehashed, reading the file once for both hashes). A file is rehashed only if one of the four keys changed. Hashes of files whose mtime or ctime is less than 2 seconds old are returned but not cached (same racy rule as locally). After the walk, `save` merges under the `hashcache` lock: entries this walk was responsible for (inside the prefixes, not excluded, in its shard) and didn't see are removed, other shards' and prefixes' entries are kept. The file is rewritten only if something changed. A no-change manifest is therefore a stat walk.

### Commit

`Store::commit` (used by `put`, symlink puts and the final `upload`) runs under the global `commit` lock:

1. Compute the current hash (`-`, `dir`, `other`, link hash or sha1). With `expect = *`, anything but a directory or special file matches; otherwise it must equal `expect`, else `conflict` with `current`.
2. If something exists: copy it to the trash (not for links; their target goes into the journal as `ok`) and carry its permissions over to the temp file (files only).
3. `rename()` the temp file or link into place (atomic; no visitor ever sees a half-written PHP file).

After the lock: journal `put` with old and new hash (plus `nk` for a new link) and return `ok` with size, mtime and mode.

### Trash

`Trash::store` copies a replaced or deleted file to `trash/<batch>/<path>.php` (with guard). One batch directory per request (UTC time plus random suffix). Batches older than 30 days are pruned, at most once per hour (marker file).

### Journal

Every write appends one JSON line to `journal.php` under the `journal` lock: `t` (time), `u` (key id), `op` (`put`, `delete`, `mkdir`, `rmdir`, `helper-update`), `p` (path), `o` (old hash, `-` or `dir`), `n` (new hash), optionally `ok`/`nk` (old/new link target). When the file exceeds 4 MiB (`Journal::MAX_SIZE`) it is renamed to `journal.1.php` (one old file kept). sgp uses it for `sgp log --remote` and to annotate remote changes in plans ("by anna, 5m ago"), but only if the latest entry matches the current remote content; the full manifest stays the source of truth because others may bypass the helper.

### Lint

With `SGP.lint` (put) or `lint` (upload), the helper parses the temp file with `token_get_all($code, TOKEN_PARSE)` (the server's own parser and PHP version, no `exec` needed). A `ParseError` yields status `lint` with "PHP <version> syntax error on line N: ..."; the file is not committed. Reported as `features.lint` in `info`. Parse errors are caught, compile-time errors are not.

Client side (`syncer.lintMode`): `lint.php` = `remote`, `local` (`php -n -l` on the content), `auto` (remote if `features.lint`, else local if `php` is in `PATH`, else off) or `off`; `--no-lint` disables it. Only files with `lint.extensions` (default `.php`, `.phtml`) are checked.

---

## 6. Versioning

- **One version.** sgp and the helper are released together and share one version: `helper.Version` in `internal/helper/render.go` and `Sgp::VERSION` in `helper/src/Sgp.php` (built into `internal/helper/sgp.php`). `TestVersionMatchesSource` (`internal/helper/render_test.go`) fails if the embedded helper carries another version, e.g. because `composer build` was not run. `sgp version` prints the version, the VCS commit (from Go build info, with `-dirty` for uncommitted changes), the update protocols and the Go version; `sgp --version` prints `<version> (<commit>)`.
- **Exact match required.** For every op except `info` and `self_update`:
  - *client check:* `remote.Client.Check` = `syncer.checkVersion` compares `info.helper_version` (cached 10 minutes in `server.json`; a mismatch is confirmed with a fresh `info`) with `helper.Version` and returns a `VersionError` ("run sgp helper update" if the helper is older, "update sgp" if newer). This also covers helpers before 0.4.0, which don't check.
  - *helper check:* `App::checkVersion` refuses with code `version` unless `v` equals `Sgp::VERSION`, telling an older or unversioned client to update sgp and a newer one to run `sgp helper update`. This stops colleagues with an outdated sgp.
  - If the manifest fails with `version` despite a cached match, `RemoteTree` re-fetches `info` and reports one `VersionError` instead of one per shard.
- **`info` is frozen forever.** It is the one op every sgp and every helper understand, so versions can always be compared. Never change its request or remove fields from its response.
- **Update protocols.** `self_update` has its own version, independent of the release version: `helper.UpdateProtocols` (Go), `Sgp::UPDATE_PROTOCOLS` (PHP), and `Client.selfParams`, which builds the parameters for each protocol. Helpers before 0.4.0 don't report `update_protocols` and speak 1. sgp uses the newest protocol both sides know (`updateProtocol`); if none is shared it points to `sgp helper install` (FTP) or a manual upload. **Keep every protocol a released sgp ever spoke** in all three places, so any older helper can still be replaced. Add a new protocol only when the update procedure itself changes.
- **No silent downgrade.** `sgp helper update` refuses to replace a newer helper (client check in `installHelper`), and the helper refuses to stage from an older or unversioned sgp; `--downgrade` overrides both.
- **Released helpers in tests.** `internal/syncer/testdata/sgp-<version>.php` are released helpers (0.3.0, 0.4.0, 0.5.0); `TestUpdateFromReleasedHelper` renders each with `helper.RenderFrom` and checks that the current sgp refuses to sync with it but can update it. When releasing, consider adding the previous release's helper there (with a matching test) so updates from it stay covered.

---

## 7. Transfers

### Batching and compression

- `syncer.batches` groups actions into batches of at most `limit` bytes and 1000 files, separately for compressible and raw content. Actions larger than `limit` are handled individually ("large").
- Compressible: everything except known compressed extensions (`rawExt`: images, audio/video, archives, pdf, fonts, office formats) with `transfer.compress: auto`; `always` / `never` override. Compressible `put` batches send a gzipped tar (header `gzip`), compressible `get` batches request a gzipped response (param `gzip`). Level 2 on both sides. The manifest is always gzipped.
- Batches run with `transfer.workers` parallel requests (default 4). Per-request HTTP timeout: `transfer.timeout` (default 10 minutes).

### Pull

- Limit: `transfer.batch_bytes` (default 32 MiB).
- Batches: `get`, each file streamed into `.sgp/tmp/pull-*` while hashing, verified against the manifest hash, then moved into place (`finishPull`: parent check, `localUnchanged`, optional backup, keep mode, rename, base copy, state).
- **Resumable downloads:** files above the limit are fetched with `read` into `.sgp/tmp/partial-<sha1(path NUL hash)[:10]>`. An interrupted download resumes from the partial file's size, within the run (up to 5 attempts while progress is made) and in later runs. If the remote size changed, the partial file is discarded. Partial files older than 7 days are removed.

### Push and the adaptive upload limit

`uploadLimit` is the minimum of:

- `transfer.batch_bytes`;
- 80 % of `post_max_size` minus 64 KiB;
- in multipart mode, 80 % of `upload_max_filesize` minus 64 KiB;
- 90 % of a learned limit (see below);

but at least 128 KiB (`minUpload`).

Batches are uploaded with `put`; files above the limit use chunked `upload` with chunks of `limit` bytes, sequentially after the batches. Before uploading, files with conflict markers are refused (unless `--force-markers`), and local lint runs if selected.

**413 splitting:** if a `put` fails with HTTP 413 or a dropped connection (`sizeError`: network errors, unexpected EOF, closed connection; never a helper error), sgp records the failure (`learnFailure(size)`: learned limit = size / 2, kept if lower than the current one) and splits the batch in half, recursively; a single file that is still too large goes up in chunks of half its size. A failing chunk restarts that file's upload with half the chunk size.

### `.sgp/server.json`

| Field | Meaning |
|---|---|
| `info`, `fetched` | cached `info` response; valid for 10 minutes (`infoTTL`) |
| `upload_limit`, `learned_at` | largest request body known to work below PHP's limits; valid for 7 days (`learnedTTL`) |
| `request_mode`, `probed_at` | `raw` or `multipart`, set by `sgp probe` |

`transfer.request_mode` (`raw` / `multipart`) in the config overrides the probed mode. `sgp probe` tries `info` in both modes, uploads increasing `echo` payloads (64 KiB to 128 MiB, up to 90 % of the PHP limit) to find a limit below PHP's, measures a 16 MiB download, and stores the result. After a helper update the cached info is dropped.

### Progress and ETA

On a terminal, transfers show `files/total, bytes/total, rate, ETA`, redrawn at most every 200 ms. The ETA counts every file as 16 KiB (`fileCost`) on top of its size, so many small files and a few large ones get comparable estimates; rate and ETA appear after 2 seconds. The manifest fetch shows entries received against the count from the cached manifest.

---

## 8. Watch mode and completion

### Watch mode (`syncer.Watch`)

- fsnotify, one watch per non-ignored directory (`.sgp/` excluded). Directories created later are added immediately and their contents queued. A warning appears above 80 % of `fs.inotify.max_user_watches`.
- Start: one full cycle over the watch scope.
- Events (except chmod) for in-scope, non-ignored paths are collected; after `debounce` (default 500 ms) without events, a cycle runs for exactly those paths with one manifest request (`Shards = 1`, `prefixes`).
- Every `poll` interval (default 30 s, 0 = off) a full cycle runs, unless events are pending. Paths under rules with `watch: false` are skipped in full cycles (`Matcher.Polled`).
- A cycle is `Analyze` + filter + `Execute` with direction both. `Hold` is dropped; with `auto_pull` off, down-direction actions are reported once per remote version instead. Conflict strategy from `auto_merge`: `true` → `AutoMerge`, `false` → `Skip`, `ask` → `Ask`.
- Output: one timestamped line per completed entry (conflicts as `merged`). Identical problems are shown at most once per 10 minutes and, with `notify`, sent via `notify-send`.

### Completion

- Built on cobra's dynamic completion. `loadCompletion` opens the syncer with output discarded and runs `AnalyzeQuick` with a network budget of `completion.timeout` (default 300 ms; 0 = cache only).
- If the manifest doesn't arrive in time, the plan is built from `.sgp/cache/manifest.json`, and a detached `sgp -C <root> __refresh` (new session, `Setsid`) is started to update the cache for the next TAB, at most every 30 seconds (`cache/refresh.stamp`). `__refresh` fetches the full manifest with a 2 minute timeout.
- Candidates are offered relative to the current directory; lists over 100 entries (or tree completions) collapse to the next path segment; changed-file completions include parent directories and carry `kind: reason` descriptions for zsh/fish.

---

### Snapshots (`sgp snapshot`)

`internal/snapshot` never reads or writes local files or the sync state. One run:

1. Open the bare repository (`--init` creates it with `HEAD` on the branch), take the non-blocking lock `sgp-snapshot.lock` in it, read the branch tip and its tree (`git ls-tree -r -z`).
2. Fetch the manifest with `githash` (`Syncer.GitHash`), scoped and filtered like a pull.
3. Desired tree: files (`100644`/`100755` from the remote mode's x bits, blob id from `g`), symlinks (`120000`, blob id computed from the target), a placeholder (empty blob) in every directory without entries if `empty_dirs` is on, and the current version for remote entries that can't be read. The diff against the tip gives added, changed and deleted paths; nothing to do means no commit.
4. Changed files are downloaded with `get` in batches (parallel workers) and written into one `git fast-import` process as blobs; files up to 8 MiB are buffered first, larger ones stream while holding the importer. Each blob's id is computed while writing and compared with the manifest.
5. Mismatches and vanished files are collected; after `retry_delay` they are looked up again with a fresh manifest and downloaded once more. Files that still don't match keep their current version (new ones are left out) and are reported.
6. One commit with an explicit parent (fast-import refuses non-fast-forward ref updates, so a concurrent writer makes the run fail instead of losing commits), deletions before additions, then the optional push.

The message (`snapshot.Message`) has a subject with time and counts and one line per path, labels padded to the same width. Above `max_lines`, the folder with the most lines directly in it (ties: the deeper one) is replaced by a `summarize <dir>/ (counts)` line, repeatedly, up to the root. Placeholders show as their directory (`added dir/`, `deleted dir/`, `changed dir/ (placeholder)`); a remote file named like the placeholder is marked `(FROM THE REMOTE, not a placeholder)`.

## 9. Building and testing

### Build

- Go version: see the `go` directive in `go.mod`.
- `go build ./cmd/sgp` builds the binary. It embeds `internal/helper/sgp.php` via `go:embed`.
- After changing anything in `helper/`, run `composer build` in `helper/` (or `php build.php`) to regenerate `internal/helper/sgp.php`, and commit both. A one-time `composer install` in `helper/` provides the dev tools.

### Go tests

```
go test ./...
```

- Most syncer and remote tests are integration tests: `remotetest.Start` renders the real helper (with `SGP_ALLOW_HTTP` and a fixed test key) into a temp docroot and runs `php -d post_max_size=64M -S 127.0.0.1:<port>` with `PHP_CLI_SERVER_WORKERS=4`. They need a `php` binary in `PATH` (with openssl and zlib) and are skipped without one.
- `internal/syncer/version_test.go` covers version mismatches in both directions, the helper-side checks for old and unversioned clients, forced downgrades, and updating the released helpers from `testdata/`.
- The FTP test (`internal/ftpx`) runs only if `SGP_TEST_FTP_PYTHON` names a Python interpreter with `pyftpdlib` installed, e.g. `SGP_TEST_FTP_PYTHON=/path/to/venv/bin/python`.
- Merge tests need `git` or `diff3`.

### Helper tests

In `helper/`: `composer test` (phpunit), `composer stan`, `composer rector`, or `composer check` for all of them plus the build. `BuildTest` builds the helper into a temp file, lints it with `php -l`, and checks the layout (classes before the bootstrap, interfaces before their implementations, config block present).

### CI

`.github/workflows/ci.yml` runs on pushes to `main`, pull requests, and as a reusable workflow from the release:

| Job | PHP | Steps |
|---|---|---|
| `test` | 7.4, 8.4 | `gofmt -l` (must be empty), `go vet ./...`, `php -l internal/helper/sgp.php`, `go test -count=1 ./...` |
| `helper` | 7.4, 8.4 | `composer install`, phpunit; on 8.4 also phpstan, `rector --dry-run`, and the check that `php build.php` leaves `internal/helper/sgp.php` unchanged |
| `build` | | `scripts/build-release.sh`, uploads `dist/` as the `sgp-snapshot` artifact (7 days) |

### Releases

1. Bump `helper.Version` (`internal/helper/render.go`) and `Sgp::VERSION` (`helper/src/Sgp.php`) together. If the update procedure changed, add a new update protocol (section 6) without removing old ones. Consider adding the previous release's built helper to `internal/syncer/testdata/` with a test like `TestUpdateFromReleasedHelper`.
2. Run `composer build` in `helper/`.
3. Commit.
4. Tag `vX.Y.Z`; the tag must equal the version constant.
5. Push the tag.

`.github/workflows/release.yml` runs on `v*` tags: it checks that the tag (without `v`) equals `helper.Version`, runs the CI workflow, then runs `scripts/build-release.sh "$GITHUB_REF_NAME"` (which checks the version again) and publishes everything in `dist/` with `gh release create --generate-notes --verify-tag`. The script builds:

- `sgp_<version>_linux_amd64.tar.gz` and `sgp_<version>_linux_arm64.tar.gz` (static, `CGO_ENABLED=0`, `-trimpath -ldflags "-s -w"`), each containing `sgp`, the `syncgophant` symlink, `completions/` (`sgp.bash`, `_sgp`, `sgp.fish`, generated with a host build), `README.md`, `LICENSE` and `doc/`;
- `SHA256SUMS`.

The script can also be run locally without arguments to build the current version.
