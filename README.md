# SyncGoPhant (`sgp`)

SyncGoPhant keeps a local working copy in sync with a PHP webspace. You need
nothing on the server except PHP: a single helper file, `sgp.php`, does the
listing, hashing and file transfer over HTTPS. `sgp` sees changes on both
sides since the last sync, transfers them in large batches, and never
overwrites a remote change without telling you. When a file changed on both
sides, you choose mine, theirs or a 3-way merge. Several people can work on
the same webspace, each with their own key. Linux only.

## Features

- Fast `status`, `pull`, `push` and `sync`. The server caches file hashes and
  files travel in compressed, parallel batches. Large files are sent in
  resumable chunks.
- Three-way change detection. Every upload checks the remote file right
  before it is replaced.
- Conflict handling: mine, theirs, 3-way merge, or your own merge tool.
- `--dry-run` for every command that changes files, and deletes always need
  confirmation.
- `.sgpignore` files in gitignore syntax, plus modes per path (`pull-only`,
  `push-only`, `ignore`).
- PHP syntax check before upload, done by the server's own PHP.
- Watch mode: saved files are uploaded right away and remote changes are
  pulled.
- Safety copies: a local history and a server trash, with `restore`.
- Multiple users: separate keys, a journal of who changed what, advisory
  locks.
- Symlinks are synced as links and never followed. Empty directories are
  synced too.
- `sgp snapshot`: commit the remote state into a bare git repository, e.g.
  from cron, without a local copy.
- Shell completion for bash, zsh and fish that knows what changed.
- All traffic is encrypted and authenticated, on top of HTTPS.

## Install

### Release archive

Download the archive for your architecture from the
[releases page](https://github.com/schorsch3000/SyncGoPhant/releases):
`sgp_<version>_linux_amd64.tar.gz` or `sgp_<version>_linux_arm64.tar.gz`.

```sh
sha256sum -c --ignore-missing SHA256SUMS
tar xzf sgp_<version>_linux_amd64.tar.gz
install -m 755 sgp ~/.local/bin/sgp
ln -sf sgp ~/.local/bin/syncgophant   # optional second name
```

Each archive contains `sgp`, a `syncgophant` symlink, shell completions in
`completions/` (bash, zsh, fish), `README.md`, `LICENSE` and `doc/`.

### With Go

```sh
go install github.com/schorsch3000/SyncGoPhant/cmd/sgp@latest
```

### Shell completion

You can use the files from `completions/` in the archive, or generate them:

```sh
# bash
sgp completion bash > ~/.local/share/bash-completion/completions/sgp
# zsh (any directory in $fpath)
sgp completion zsh > "${fpath[1]}/_sgp"
# fish
sgp completion fish > ~/.config/fish/completions/sgp.fish
```

If you call the program as `syncgophant`, generate the scripts with
`syncgophant completion ...` so they register under that name.

### Versions

`sgp` and the helper on the server must have exactly the same version.
`sgp version` shows your version, and `sgp info` shows both. After you
upgrade `sgp`, run `sgp helper update` once. Colleagues working on the same
webspace then need the same `sgp` version. See
[doc/server.md](doc/server.md).

## Quick start

```sh
# 1. Create a working copy. --root is the part of the webspace to sync,
#    relative to the helper's directory.
sgp init ~/work/shop --url https://example.com/sgp.php --root shop/app

# 2. Upload ~/work/shop/.sgp/sgp.php so that it answers at that URL
#    (FTP client, the hoster's file manager, ...). It contains your secret.
#    With an ftp: section in .sgp/config.yaml, sgp can upload it for you:
#    sgp helper install

# 3. Check the connection and the server's limits.
cd ~/work/shop
sgp info

# 4. Fetch everything.
sgp pull
```

If someone else already deployed the helper and gave you a key, use
`sgp clone` instead (see [doc/server.md](doc/server.md)).

## Daily use

```sh
sgp status                # what changed locally and remotely since the last sync
sgp diff src/             # local vs remote; --base: local vs last sync (offline)
sgp pull                  # download remote changes
sgp push                  # upload local changes
sgp sync -n               # both directions; -n shows the plan without doing it
sgp watch                 # upload saves immediately, pull remote changes periodically
sgp resolve               # handle conflicts: mine / theirs / 3-way merge
sgp history index.php     # saved versions (local history and server trash)
sgp restore index.php L20261220-143000
sgp ignore var/cache/     # stop syncing a path
sgp unignore var/cache/   # sync it again
sgp snapshot              # commit the remote state into a bare git repository
```

Path arguments narrow a command to part of the tree and are relative to the
current directory. Deletes are confirmed one by one (`[y]es [n]o [a]ll
[q]uit`), or all at once with `-y`.

## Documentation

- [doc/usage.md](doc/usage.md): the user guide for daily work, covering
  status, sync, conflicts, ignore rules, modes, watch mode, history and
  completion.
- [doc/configuration.md](doc/configuration.md): `.sgp/config.yaml`, include
  lists, mode rules, lint, merge tool and watch settings.
- [doc/server.md](doc/server.md): the helper, how to install and update it,
  keys, multiple users, FTP and security.
- [doc/development.md](doc/development.md): building, testing and releasing.

## License

MIT, see [LICENSE](LICENSE).
