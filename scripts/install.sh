#!/bin/sh
# Install the latest qshare release into ~/.local/bin (or $INSTALL_DIR).
#   curl -fsSL https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.sh | sh
set -eu
REPO=Shanki200801/qshare-cli
DIR=${INSTALL_DIR:-$HOME/.local/bin}
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "unsupported CPU: $(uname -m)" >&2; exit 1 ;;
esac
case $os in linux|darwin) ;; *) echo "unsupported OS: $os (Windows: download the zip from GitHub Releases)" >&2; exit 1 ;; esac
asset="qshare_${os}_${arch}.tar.gz"
base="https://github.com/$REPO/releases/latest/download"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
echo "Downloading $asset ..."
curl -fsSL -o "$tmp/$asset" "$base/$asset"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"
(cd "$tmp" && grep " $asset\$" checksums.txt | sha256sum -c - >/dev/null 2>&1 || grep " $asset\$" checksums.txt | shasum -a 256 -c - >/dev/null) || { echo "checksum mismatch" >&2; exit 1; }
tar -xzf "$tmp/$asset" -C "$tmp" qshare
mkdir -p "$DIR"
install -m 755 "$tmp/qshare" "$DIR/qshare"
echo "Installed $DIR/qshare"
case ":$PATH:" in *":$DIR:"*) ;; *) echo "Add $DIR to your PATH to run 'qshare'." ;; esac
