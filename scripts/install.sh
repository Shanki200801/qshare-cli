#!/bin/sh
# Install the latest qshare release (Linux / macOS).
#   curl -fsSL https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.sh | sh
# Installs to the first of these that's already on your PATH and writable:
#   $INSTALL_DIR, ~/.local/bin, /usr/local/bin, /opt/homebrew/bin
# otherwise to ~/.local/bin, and adds it to your shell's PATH.
set -eu
REPO=Shanki200801/qshare-cli

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "Sorry, unsupported CPU: $(uname -m)" >&2; exit 1 ;;
esac
case $os in
  linux|darwin) ;;
  *) echo "Sorry, unsupported OS: $os. On Windows use PowerShell:" >&2
     echo "  irm https://raw.githubusercontent.com/$REPO/main/scripts/install.ps1 | iex" >&2; exit 1 ;;
esac

on_path() { case ":$PATH:" in *":$1:"*) return 0 ;; esac; return 1; }
pick_dir() {
  if [ -n "${INSTALL_DIR:-}" ]; then echo "$INSTALL_DIR"; return; fi
  for d in "$HOME/.local/bin" /usr/local/bin /opt/homebrew/bin; do
    if on_path "$d" && [ -d "$d" ] && [ -w "$d" ]; then echo "$d"; return; fi
  done
  echo "$HOME/.local/bin"
}
DIR=$(pick_dir)

asset="qshare_${os}_${arch}.tar.gz"
base="https://github.com/$REPO/releases/latest/download"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
echo "Downloading qshare for $os/$arch ..."
curl -fsSL -o "$tmp/$asset" "$base/$asset"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"
want=$(grep " $asset\$" "$tmp/checksums.txt" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/$asset" | cut -d' ' -f1)
else got=$(shasum -a 256 "$tmp/$asset" | cut -d' ' -f1); fi
[ -n "$want" ] && [ "$want" = "$got" ] || { echo "Checksum mismatch, aborting." >&2; exit 1; }
tar -xzf "$tmp/$asset" -C "$tmp" qshare
mkdir -p "$DIR"
install -m 755 "$tmp/qshare" "$DIR/qshare"
echo "Installed $DIR/qshare"

if [ -z "${INSTALL_DIR:-}" ] && ! on_path "$DIR"; then
  case ${SHELL:-} in
    */zsh)  rc="$HOME/.zshrc" ;;
    */bash) if [ "$os" = darwin ]; then rc="$HOME/.bash_profile"; else rc="$HOME/.bashrc"; fi ;;
    */fish) rc="" ; fish -c "fish_add_path $DIR" >/dev/null 2>&1 || true ;;
    *)      rc="$HOME/.profile" ;;
  esac
  if [ -n "$rc" ] && ! grep -qs "$DIR" "$rc"; then
    printf '\n# added by qshare installer\nexport PATH="%s:$PATH"\n' "$DIR" >> "$rc"
    echo "Added $DIR to your PATH in $rc."
  fi
  echo
  echo "Open a new terminal, then run:  qshare --help"
  echo "(or right now:  $DIR/qshare --help)"
else
  echo
  echo "Done! Try:  qshare --help"
fi
