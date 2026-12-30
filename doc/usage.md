# Using sgp

This guide covers daily work with a working copy. For setup and the helper on
the server see [server.md](server.md). For `.sgp/config.yaml` see
[configuration.md](configuration.md).

- [The working copy](#the-working-copy)
- [Status and diff](#status-and-diff)
- [Pull, push and sync](#pull-push-and-sync)
- [Conflicts](#conflicts)
- [PHP syntax check](#php-syntax-check)
- [Ignore rules](#ignore-rules)
- [Modes](#modes)
- [Symlinks and directories](#symlinks-and-directories)
- [Watch mode](#watch-mode)
- [History and restore](#history-and-restore)
- [Progress](#progress)
- [Shell completion](#shell-completion)
- [Working with others](#working-with-others)

## The working copy

A working copy is a directory with a `.sgp/` directory in it. `.sgp/` holds
the config, your secret, the state of the last sync and the local history.
It is never synced.

### Finding the working copy

Like git, `sgp` searches upward from the current directory for a `.sgp/`
directory. The first one it finds is the working copy root. Two ways to
override this:

```sh
sgp -C ~/work/shop status          # run as if started in ~/work/shop
SGP_DIR=~/work/shop sgp status     # $SGP_DIR names the working copy root directly
```

If a directory inside a working copy has its own `.sgp/`, it is a separate
working copy. The outer one ignores it automatically.

### Partial trees

A working copy covers only the remote subtree set with `--root` at
`sgp init`. You can narrow it further in two ways:

- **Path arguments.** Most commands accept paths. They are relative to the
  current directory, not to the working copy root. Without paths, a command
  acts on the whole working copy.

  ```sh
  cd src
  sgp push lib/            # pushes src/lib/
  sgp status .             # only the current directory
  ```

- **`include` in the config.** This limits the working copy to some
  subpaths, and path arguments then narrow within those. See
  [configuration.md](configuration.md).

## Status and diff

```sh
sgp status [paths...]
```

`status` lists every change since the last sync, on both sides, together
with the action that `sync` would take:

```
push          src/index.php            4.1KB  modified
pull          templates/home.twig      2.0KB  modified (by anna, 5m ago)
delete remote src/old.php                     deleted local
CONFLICT      templates/cart.twig      3.2KB  modified both
hold          public/uploads/a.jpg    80.0KB  local change not uploaded (pull-only)
─ 1 push (4.1KB), 1 pull (2.0KB), 1 delete remote, 1 conflict, 1 held by mode
```

Remote changes show who made them when the server journal knows. Paths that
someone else has locked show `(locked by ...)`. Files that still contain
conflict markers are flagged. With `-v` you also see entries where only the
sync state is updated.

```sh
sgp diff [paths...]          # unified diff, remote vs local, for every pending change
sgp diff --base [paths...]   # local vs the last synced version, offline
```

`--base` needs no network. For binary or very large files no base copy is
kept, so it only reports that they changed. Symlinks are shown by their
target.

## Pull, push and sync

```sh
sgp pull [paths...]    # download remote changes, never writes remotely
sgp push [paths...]    # upload local changes, never downloads
sgp sync [paths...]    # both in one run
```

When done, every handled path is listed with what happened to it, followed
by a summary:

```
push          b.txt
delete remote hello.txt
mkdir remote  newdir/
push          newdir/a.txt
pull          remote.txt
done: 2 push, 1 pull, 1 delete remote, 1 mkdir remote
```

With `-q` (`--quiet`) only the summary line is printed.

Every upload is a compare-and-swap. The server replaces a file only if it
still has the content `sgp` saw when it made the plan. If someone changed it
in the meantime, the upload is refused and reported, and the next run shows
it as a conflict.

Before any file is replaced, the old version is saved: local files go to
`.sgp/history/`, remote files go to the server trash (see
[History and restore](#history-and-restore)). Files are written under a
temporary name and renamed into place, so no visitor of the website and no
local editor ever sees a half-written file.

### Dry run

`-n` / `--dry-run` prints the plan and stops:

```sh
sgp sync -n
sgp push -n src/
```

### Deletes

A delete is never implied. Each one is asked for separately:

```
delete remote src/old.php? [y]es [n]o [a]ll [q]uit:
```

- `y` deletes this one, `n` keeps it.
- `a` deletes this one and all remaining deletes of this run.
- `q` keeps this one and all remaining ones.

Conflicts are asked first, then deletes, and the transfers start only after
that, so you are not interrupted halfway through a transfer.

`-y` / `--yes` confirms all deletes, for scripts. Without a terminal and
without `-y`, deletes are skipped and reported, and the command exits with
an error.

A deleted directory is removed on the other side only if nothing remains in
it after the other actions of the run. If the other side added files to it,
the directory is kept.

### Plan and apply

To review a sync and then execute exactly what you reviewed:

```sh
sgp plan [paths...]      # print the plan and save it to .sgp/plan.json (-o for another file)
sgp apply [plan-file]    # execute it
```

`apply` skips and reports any action whose files changed since the plan was
made. It accepts `-y`, `--ignore-locks`, `--mine`, `--theirs`, `--merge`,
`--force-markers` and `--no-lint`, like `sync`. When the plan has run
completely, the plan file is removed.

## Conflicts

A conflict means a file changed on both sides since the last sync, or was
changed on one side and deleted on the other. `sgp` never decides a
conflict silently. If both sides made exactly the same change, it is not a
conflict, and `sgp` just records the new state.

### Interactive prompt

On a terminal, `pull`, `push`, `sync` and `resolve` ask for each conflict:

```
CONFLICT templates/cart.twig (modified both)
  [m]ine [t]heirs [3]-way merge [e]xternal tool [d]iff [s]kip [M]ine for all [T]heirs for all [q]uit:
```

| Key | Effect |
|---|---|
| `m` | Keep the local version and upload it. For a file deleted locally, delete it remotely. |
| `t` | Take the remote version. The local version goes to the history. For a file deleted remotely, delete it locally. |
| `3` | 3-way merge of local, last synced and remote version (see below). |
| `e` | Open the configured external merge tool directly. |
| `d` | Show the diff remote vs local, then ask again. |
| `s` / Enter | Skip this conflict. |
| `M` / `T` | Mine or theirs for this and all remaining conflicts of this run. |
| `q` | Skip this and all remaining conflicts. |

`3` and `e` are offered only if the file exists on both sides and neither
side is a symlink. `e` appears only if a merge tool is configured.

Without a terminal, conflicts are skipped and the command exits with an
error.

### Conflict flags

To decide every conflict of a run without being asked:

```sh
sgp sync --mine
sgp sync --theirs
sgp sync --merge       # unclean merges are written with conflict markers
```

`sgp resolve [paths...]` handles only the conflicts and ignores all other
changes. It asks interactively, or takes the same flags. Without a terminal
it requires one of them.

### Direction rules

`pull` never writes to the server and `push` never downloads. So:

- On `pull`, *mine* means "keep mine": the local file stays as it is, the
  remote version becomes the new base, and the file shows up as a normal
  local change for the next `push`. The prompt says
  `[m]ine (keep, upload with next push)`.
- On `push`, *theirs* is not offered, and there is no `--theirs` flag. Use
  `pull`, `sync` or `resolve` for that.
- A clean merge during `pull` is written locally and uploaded with the next
  `push`.
- `sync`, `resolve` and `apply` offer everything.

### 3-way merge

The merge uses `git merge-file`, or `diff3` if git is not installed. The
base is the copy of the file from the last sync. If a file was added on both
sides, there is no base, and every differing part conflicts.

- **Clean merge:** the result is written locally and uploaded right away,
  if the command may write remotely.
- **Merge with conflicts:** the result is written locally with conflict
  markers (`<<<<<<< local`, `>>>>>>> remote`). Edit the file, then `push`.

In both cases the local version from before the merge is kept in the
history.

### External merge tool

If `merge.tool` is set in the config (for example `meld`, `kdiff3`,
`vimdiff`, `nvimdiff`, `code`, `phpstorm`, `idea`, `auto` or your own
command), `sgp` starts the tool when the built-in merge leaves conflicts. The
merged file opens pre-filled with the built-in result. Press `e` at the
prompt to open the tool directly. See [configuration.md](configuration.md).

### Conflict marker guard

`push`, `sync` and `apply` refuse to upload a file that contains conflict
markers. They report it and continue with the other files. To upload it
anyway:

```sh
sgp push --force-markers path/to/file
```

### Binary files

Binary files can't be merged. Choose mine or theirs. If you pick the merge,
`sgp` says so and asks again.

### Symlinks

Symlinks can't be merged either: only mine or theirs. A symlink against a
directory, or a file against a directory, has to be resolved by hand. `sgp`
reports such cases as `resolve manually`.

### Automatic merges

`sgp` merges without asking only in [watch mode](#watch-mode), and only
when the merge is clean and passes the PHP syntax check. In all other
commands a conflict is merged only when you choose it (`3`, `--merge`).

## PHP syntax check

Before a PHP file (`.php`, `.phtml`) replaces anything on the server, its
syntax is checked:

- **On the server**, if the helper supports it (`sgp info` shows
  `lint true`). This uses the server's own PHP version and parser.
- **Locally** with `php -l`, if the server can't check and `php` is
  installed. Your local PHP version may differ from the server's.
- Otherwise there is no check.

A file that fails is not uploaded and is reported with the parser message.
The other files continue. Only syntax errors are caught; errors such as a
function declared twice are not.

To skip the check for one run:

```sh
sgp push --no-lint
```

The mode and the file extensions can be set in the config (`lint:`).

## Ignore rules

### .sgpignore

`.sgpignore` files use gitignore syntax: `#` comments, `!` to re-include,
`/` at the end for directories only, `/` at the start to anchor, and `*`,
`?`, `[...]`, `**`.

```
# .sgpignore
.git/
*.swp
/var/cache/
/var/log/*.log
!/var/log/keep.log
```

- You can put `.sgpignore` files in subdirectories. Their patterns are
  relative to their own directory. A deeper file wins over a higher one,
  and a later line wins over an earlier one.
- As in git, `!` can't re-include a file whose parent directory is ignored.
- The rules apply to both sides. Remote paths are filtered with your local
  ignore files.
- Ignored paths are left alone on both sides: not listed, not transferred,
  not deleted. Ignored directories are not even scanned on the server.
- `.sgpignore` files are local only and never uploaded.
- `.sgp/`, `.sgpignore` and nested working copies are always ignored.

`sgp init` creates a root `.sgpignore` with common editor and VCS entries
(`.git/`, `.idea/`, `.vscode/`, swap files and similar).

### Inspecting

```sh
sgp ignored [paths...]          # list ignored paths and the rule for each
sgp ignored -r                  # include paths that exist only remotely
sgp check-ignore var/cache/x    # explain why a path is or isn't ignored
```

```
$ sgp check-ignore var/cache/x var/log/keep.log
var/cache/x: ignored, because var/cache/ is ignored by .sgpignore:4  /var/cache/
var/log/keep.log: not ignored (re-included by .sgpignore:6  !/var/log/keep.log)
```

### Adding rules: sgp ignore

```sh
sgp ignore <paths...>
```

This adds exact, anchored rules for the given paths. Paths can be absolute
or relative to the current directory. A trailing `/` or an existing
directory produces a directory rule, and glob characters in names are
escaped. Paths that are already ignored are reported and skipped. Nothing is
deleted on either side; the paths just stop being synced.

By default the rule goes to the root `.sgpignore`. To use another file:

```sh
cd lib
sgp ignore cache/                 # root .sgpignore gets:  /lib/cache/
sgp ignore --here cache/          # ./.sgpignore gets:     /cache/
sgp ignore --ignorefile .. foo    # ../.sgpignore gets:    /lib/foo
```

`--ignorefile` takes a directory or a `.sgpignore` file. The paths must be
below that file's directory. If a later `!` rule would still re-include the
path, `sgp ignore` refuses and changes nothing.

### Removing rules: sgp unignore

```sh
sgp unignore <paths...>
```

This removes the exact, anchored rules for these paths, the kind that
`sgp ignore` writes, from the root or any nested `.sgpignore`. If several
such rules match, all are removed. A nested `.sgpignore` left empty is
deleted; the root one is kept. Completion offers the paths that have exact
rules.

`unignore` refuses, and changes nothing, if the path is ignored by:

- a wildcard rule (`*.log`) or a rule that matches at any depth (`cache/`
  without a leading `/`),
- a mode rule in `.sgp/config.yaml`,
- a built-in rule (`.sgp/`, `.sgpignore`),
- an ignored parent directory. Unignore the parent instead.

In those cases, edit the rule by hand.

## Modes

Rules in `.sgp/config.yaml` give paths a mode:

| Mode | Upload | Download | Conflicts |
|---|---|---|---|
| `sync` (default) | yes | yes | asked |
| `pull-only` | never | yes | the remote version wins |
| `push-only` | yes | never | the local version wins |
| `ignore` | no | no | none; the path is invisible |

A change that the mode forbids is shown as `hold` in `status`, for example
`local change not uploaded (pull-only)`, and is never transferred. A hold is
information, not an error.

```sh
sgp rules                    # list the mode rules
sgp rules public/uploads/x   # effective mode of a path and the rule that sets it
```

For the rule syntax see [configuration.md](configuration.md).

## Symlinks and directories

**Symlinks** are synced as symlinks. Only the link target is compared and
transferred, never the file it points to. Neither side ever follows a link:
`sgp` doesn't descend into linked directories and refuses to write through a
link. Targets are copied as they are, so absolute targets usually point to
the wrong place on the other machine. Use relative targets inside the tree.
Creating links on the server needs a current helper with `symlink()` enabled
(`sgp info` shows `symlink true`).

**Directories** are synced as entries of their own, so empty directories are
created and removed like files. A directory is removed on the other side
only if it is empty there after the run.

## Watch mode

```sh
sgp watch [paths...]
```

Watch mode syncs continuously until you press Ctrl-C:

1. It starts with a full sync of the watched paths.
2. Local changes are picked up through inotify and uploaded once nothing
   has changed for the debounce time (default 500ms).
3. The server is checked for changes every poll interval (default 30s).
   Remote changes are downloaded.
4. If a file changed on both sides, it is merged automatically, but only if
   the merge is clean and the result passes the local PHP syntax check (when
   `php` is installed). The merged result is written locally and uploaded,
   and the server checks the syntax again. Otherwise nothing is written or
   uploaded and you get a warning. Symlink and binary conflicts are never
   merged automatically.
5. Deletes are asked for on the terminal, or applied with `-y`. Without a
   terminal and without `-y`, they are only reported.

Every action is printed as one line with a timestamp. Problems are also sent
as desktop notifications via `notify-send`. The same problem is reported at
most once every 10 minutes.

| Flag | Effect |
|---|---|
| `--poll 1m` | Remote poll interval; `off` disables polling. |
| `--debounce 1s` | Wait this long after the last local change. |
| `--auto-merge true\|false\|ask` | Conflicts: merge if clean (default), only warn, or ask as in `sync`. |
| `--no-pull` | Report remote changes, don't download them. |
| `--no-notify` | No desktop notifications. |
| `-y` | Apply deletes without asking. |

The defaults come from the `watch:` section of the config. Paths whose mode
rule has `watch: false` are skipped by the remote poll. A merge applied
automatically goes live without review, but the previous remote version is
always in the server trash.

If you watch a very large tree, `sgp` warns when the number of directories
gets close to the inotify limit (`fs.inotify.max_user_watches`).

## History and restore

Whenever `sgp` replaces or deletes a file, it saves the old version first:

- **local history** (`.sgp/history/`): local versions replaced or deleted
  by `sgp`. Pruned after 30 days by default (`history.max_age`).
- **server trash**: remote versions replaced or deleted by `sgp`. Pruned
  after 30 days.

```sh
sgp history [paths...]           # list saved versions, newest first
sgp history --local [paths...]   # only the local history, no network
```

```
local   2026-12-20 14:30:00     4.1KB  L20261220-143000          src/index.php
remote  2026-12-20 14:02:11     4.0KB  R20261220-130211-8f2a...  src/index.php
```

IDs starting with `L` are from the local history, IDs starting with `R` are
from the server trash. To get a version back:

```sh
sgp restore src/index.php L20261220-143000            # into the working copy
sgp restore src/index.php R20261220-130211-... -o /tmp/old.php   # into another file
sgp push src/index.php                                # publish it
```

`restore` writes into the working copy only. The version it replaces goes
to the local history. Push afterwards to publish the restored file. A symlink
saved in the local history is restored as a symlink.

## Progress

On a terminal, `sgp` shows what it is doing: scanning, fetching the remote
file list, and during transfers the number of files and bytes done, the
transfer rate and the estimated time left. The estimate counts a per-file
overhead too, so many small files and a few big ones give comparable times.
Without a terminal, or in watch mode, no progress is shown.

## Snapshots into git

`sgp snapshot` commits the current remote state into a bare git repository,
for example every 15 minutes from cron. It builds a history of the webspace
without a local copy of the files:

```sh
sgp snapshot --git /srv/git/site.git --init   # first run: create the repository
sgp snapshot -n                               # show what the next commit would contain
```

```
*/15 * * * * sgp -C /srv/sgp/site snapshot -q
```

- **Only the remote side is read.** Local files, the sync state and the
  history of the working copy are not touched, so it can run from your normal
  working copy or from a directory with nothing but `.sgp/` (config and
  secret). Ignore rules, modes and `include` apply as for pull. A separate key
  (`sgp key add snapshot`) keeps it apart from people in `sgp log`.
- **Incremental and streaming.** The helper reports git blob ids for this
  (only when asked, so normal syncs don't pay for it), so unchanged files are
  recognized without downloading them. Changed files stream from the helper
  straight into git; nothing is written to disk except the repository.
- **A commit only when something changed.** Otherwise it prints `no changes`
  (nothing at all with `-q`). Symlinks are committed as symlinks, the
  executable bit is kept.
- **Empty directories** get a `.gitkeep` placeholder (see
  [configuration](configuration.md#snapshot)), which is removed again when the
  directory gets content or disappears.
- **Files that change while being downloaded** are fetched once more after a
  few seconds. If they still don't match, their previous version stays in the
  commit and a warning is printed; the next run picks them up.
- **The repository must exist** (`--init` creates it), and only one snapshot
  runs at a time per repository. With `snapshot.push` the branch is pushed
  after every commit.

The commit message has the time and the counts as subject and one aligned
line per path:

```
remote update 2026-12-30 14:05:00: 3 added, 1 changed, 2 deleted

added     cache/
deleted   old.php
changed   index.php
added     keep/.gitkeep (FROM THE REMOTE, not a placeholder)
summarize vendor/lib/ (812 added, 4 deleted)
```

Above `snapshot.max_lines` (1000) lines, the folder with the most lines is
folded into one `summarize` line, repeatedly, until the body fits.

The snapshot sees the remote as it is at each run: several changes between two
runs end up in one commit.

## Shell completion

Completion knows the state of the working copy:

| Command | Completes |
|---|---|
| `sgp push` | locally changed files and conflicts |
| `sgp pull` | remotely changed files and conflicts |
| `sgp resolve` | conflicted files |
| `sgp diff` | all changed files |
| `sgp restore` | files with saved versions, then their version IDs |
| `sgp unignore` | paths with exact rules in an `.sgpignore` |
| `sgp check-ignore` | any file, including ignored ones |
| other path arguments | local and remote paths, ignored ones hidden |

zsh and fish show a description next to each changed file, for example
`templates/cart.twig  CONFLICT: modified both`. Paths are offered relative
to the current directory. Big trees complete one directory level at a time.

Completion never waits long for the network. It tries the server for 300ms
(`completion.timeout`; `0` means cache only). If that runs out, it uses the
file list cached by the last command and refreshes the cache in the
background for the next TAB.

For installing the completion scripts see the [README](../README.md#shell-completion).

## Working with others

Several people can work on the same webspace, each with their own key. The
key id is your name in the journal and on locks. To add keys and let
colleagues join, see [server.md](server.md). Everyone needs the same `sgp`
version as the helper.

### Who changed what

```sh
sgp log                      # server journal of the last 7 days
sgp log src/ --since 2h      # for a path, since a time (2h, 7d, ...)
sgp log -n 50                # at most 50 entries
```

`status`, `pull`, `push` and `sync` also show who made a remote change,
when the journal knows it.

### Locks

Locks are advisory. They tell others that you are working on something:

```sh
sgp lock templates/ -m "redesign"   # lock a directory (covers its content) or files
sgp locks                           # list all locks
sgp unlock templates/
```

Others see `(locked by <your key id>)` in `status`. Their uploads and
remote deletes of locked paths are held with a message, unless they pass
`--ignore-locks` (available on `push`, `sync` and `apply`). Only the holder
can unlock. Anyone else needs `--force` to release or take over a lock. The
helper itself doesn't enforce locks, and changes made through FTP or the
hoster's file manager bypass them. `sgp` still detects those changes, because
it always compares the actual files.
