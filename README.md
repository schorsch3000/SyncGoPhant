# SyncGoPhant (`sgp`)

Keep a local working copy of (a part of) a webspace in sync, when the
webspace only offers FTP and PHP. Several people can work on the same
webspace: `sgp` detects changes on both sides since the last sync and
never overwrites someone else's change unknowingly.

- `sgp` — Go CLI on your machine (Linux)
- `sgp.php` — a small PHP helper (PHP 7.4+) on the webspace; all traffic is
  encrypted and authenticated on top of HTTPS

See [DESIGN.md](DESIGN.md) for the full design.

## Install

```sh
go build -o ~/bin/sgp ./cmd/sgp
sgp completion zsh > "${fpath[1]}/_sgp"     # or: sgp completion bash > /etc/bash_completion.d/sgp
```

## Get started

```sh
sgp init ~/work/shop --url https://example.com/sgp.php --root shop/app
# upload ~/work/shop/.sgp/sgp.php so it answers at that URL
# (or add an ftp: section to .sgp/config.yaml and run: sgp helper install)
cd ~/work/shop
sgp info        # check the connection and the server's limits
sgp probe       # optional: check firewall/proxy behavior
sgp pull        # fetch everything
```

`--root` is the part of the webspace this working copy covers, relative to the
helper's directory.

sgp and the helper on the server must have the same version; everything except
`sgp helper update` refuses to run otherwise and says which side to update.
After upgrading sgp, run `sgp helper update` once (it can replace any older
helper). Colleagues then need the same sgp version.

## Daily use

```sh
sgp status [paths]        # what changed locally / remotely since the last sync
sgp diff [paths]          # local vs remote (--base: local vs last sync)
sgp pull | push | sync    # -n/--dry-run, -y to confirm deletes; shows rate and ETA
sgp watch                 # upload saves immediately, pull remote changes
sgp resolve [paths]       # conflicts: mine / theirs / 3-way merge
sgp history [path]        # saved versions (local history and server trash)
sgp restore <path> <id>
```

Conflicts are prompted interactively (`[m]ine [t]heirs [3]-way merge [d]iff …`)
or decided with `--mine`, `--theirs`, `--merge`. PHP files are syntax-checked
by the server's PHP before they replace anything.

Symlinks are synced as symlinks (the target text, never what they point to)
and never followed. Prefer relative targets: absolute ones usually differ
between the server and your machine.

## Ignore rules and modes

`.sgpignore` files (gitignore syntax, nested files supported) exclude paths.
`sgp ignored` lists what is ignored, `sgp check-ignore <path>` explains why.
`sgp ignore <paths>` adds exact rules for paths (absolute or relative to the
current directory) to the root `.sgpignore` (`--here`: the one in the current
directory, `--ignorefile <dir>`: the one in that directory); `sgp unignore <paths>` removes
exact rules for them from the root or nested `.sgpignore` files, but refuses
paths ignored by wildcard or other hand-written rules.

Per-path modes in `.sgp/config.yaml`:

```yaml
rules:
  - path: public/uploads/
    mode: pull-only     # sync | pull-only | push-only | ignore
  - path: var/log/
    mode: pull-only
    watch: false        # not polled by sgp watch
```

## Working with others

```sh
sgp key add anna            # prints a secret for anna
# anna: SGP_SECRET=<secret> sgp clone https://example.com/sgp.php ~/shop --root shop/app --key-id anna
sgp log --since 1d          # who changed what
sgp lock templates/ -m "redesign"   # others' pushes there are held
sgp locks / sgp unlock templates/
```

## Maintenance

```sh
sgp helper update      # upgrade the server helper (staged, self-tested, old one kept)
sgp helper rotate-key  # new secret
sgp plan / sgp apply   # review a sync, then execute exactly that
```

## Development

```sh
go test ./...          # integration tests run the real helper with `php -S`
SGP_TEST_FTP_PYTHON=/path/to/python-with-pyftpdlib go test ./internal/ftpx/
```
