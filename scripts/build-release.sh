#!/usr/bin/env bash
# Builds the release archives into dist/:
#   sgp_<version>_linux_<arch>.tar.gz  (sgp, syncgophant symlink, completions,
#                                       README.md, LICENSE, doc/)
#   SHA256SUMS
# Usage: scripts/build-release.sh [version]
# The version defaults to the one compiled into sgp (helper.Version); if
# given (e.g. from a tag, with or without "v"), it must match.
set -euo pipefail

cd "$(dirname "$0")/.."
want=$(sed -n 's/^const Version = "\(.*\)"$/\1/p' internal/helper/render.go)
version=${1:-$want}
version=${version#v}
if [[ "$version" != "$want" ]]; then
	echo "version $version does not match helper.Version $want (internal/helper/render.go)" >&2
	exit 1
fi

rm -rf dist
mkdir -p dist

# Completions are generated with a binary for the build machine.
host="dist/host/sgp"
go build -trimpath -o "$host" ./cmd/sgp

for arch in amd64 arm64; do
	name="sgp_${version}_linux_${arch}"
	dir="dist/$name"
	mkdir -p "$dir/completions"
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$dir/sgp" ./cmd/sgp
	ln -s sgp "$dir/syncgophant"
	"$host" completion bash >"$dir/completions/sgp.bash"
	"$host" completion zsh >"$dir/completions/_sgp"
	"$host" completion fish >"$dir/completions/sgp.fish"
	cp README.md LICENSE "$dir/"
	cp -r doc "$dir/"
	tar -C dist -czf "dist/$name.tar.gz" --owner=0 --group=0 "$name"
	rm -rf "$dir"
done
rm -rf dist/host

(cd dist && sha256sum -- *.tar.gz >SHA256SUMS)
ls -l dist
