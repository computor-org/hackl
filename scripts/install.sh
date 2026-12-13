#!/bin/sh
# Installs the newest stable hackl to ~/.local/bin/hackl, where it keeps
# itself up to date.
#   curl -fsSL https://raw.githubusercontent.com/computor-org/hackl/main/scripts/install.sh | sh
set -eu

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "hackl: unsupported system $(uname -s); on Windows use install.ps1" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "hackl: unsupported machine $(uname -m)" >&2; exit 1 ;;
esac

repo=https://github.com/computor-org/hackl
# releases/latest redirects to the newest stable release.
tag=$(curl -fsSIL -o /dev/null -w '%{url_effective}' "$repo/releases/latest")
tag=${tag##*/}
version=${tag#v}
asset="hackl-$version-$os-$arch"

dir="$HOME/.local/bin"
mkdir -p "$dir"
tmp=$(mktemp "$dir/.hackl.XXXXXX")
sums=$(mktemp)
trap 'rm -f "$tmp" "$sums"' EXIT

echo "Downloading hackl $version for $os/$arch"
curl -fsSL -o "$tmp" "$repo/releases/download/$tag/$asset"
curl -fsSL -o "$sums" "$repo/releases/download/$tag/SHA256SUMS"
want=$(awk -v a="$asset" '$2 == a || $2 == "*" a { print $1 }' "$sums")
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp" | awk '{ print $1 }')
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "hackl: checksum mismatch for $asset" >&2
  exit 1
fi
chmod 755 "$tmp"
mv -f "$tmp" "$dir/hackl"
echo "Installed hackl $("$dir/hackl" --version) to $dir/hackl"

case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "Add $dir to PATH, for example: echo 'export PATH=\"\$HOME/.local/bin:\$PATH\"' >> ~/.profile" ;;
esac
