#!/bin/sh
# Installs the latest unoops on macOS and Linux:
#   curl -fsSL https://raw.githubusercontent.com/andrewcb22/unoops/main/install.sh | sh
#
# UNOOPS_INSTALL_DIR  where to put it (default: ~/.local/bin)
# UNOOPS_BASE_URL     where to download from (default: the latest GitHub release)
set -eu

main() {
  base=${UNOOPS_BASE_URL:-https://github.com/andrewcb22/unoops/releases/latest/download}
  dir=${UNOOPS_INSTALL_DIR:-$HOME/.local/bin}

  case $(uname -s) in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "unsupported system $(uname -s); on Windows use install.ps1" ;;
  esac
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) fail "unsupported processor $(uname -m)" ;;
  esac
  name=unoops_${os}_${arch}.tar.gz

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 1' HUP INT TERM

  echo "Downloading $name"
  fetch "$base/$name" "$tmp/$name"
  fetch "$base/checksums.txt" "$tmp/checksums.txt"

  want=$(awk -v n="$name" '$2 == n { print $1 }' "$tmp/checksums.txt")
  [ -n "$want" ] || fail "$name is not listed in checksums.txt"
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$tmp/$name" | awk '{ print $1 }')
  elif command -v shasum >/dev/null 2>&1; then
    got=$(shasum -a 256 "$tmp/$name" | awk '{ print $1 }')
  else
    fail "neither sha256sum nor shasum is available to verify the download"
  fi
  [ "$got" = "$want" ] || fail "checksum mismatch, nothing was installed"

  tar -xzf "$tmp/$name" -C "$tmp" unoops
  mkdir -p "$dir"
  # Copy next to the destination and swap, so an update never leaves half a file.
  cp "$tmp/unoops" "$dir/.unoops.new"
  chmod 755 "$dir/.unoops.new"
  mv -f "$dir/.unoops.new" "$dir/unoops"
  "$dir/unoops" version

  case ${SHELL:-} in
    */zsh) sh=zsh rc='~/.zshrc' ;;
    *) sh=bash rc='~/.bashrc' ;;
  esac
  cmd=unoops
  case :$PATH: in
    *":$dir:"*) ;;
    *) cmd=$dir/unoops ;;
  esac
  echo
  echo "Installed in $dir. To turn it on, add this line to $rc and open a new terminal:"
  echo
  echo "  eval \"\$(\"$cmd\" init $sh)\""
  if [ "$cmd" != unoops ]; then
    echo
    echo "$dir is not in your PATH. Add this line too, so you can type unoops:"
    echo
    echo "  export PATH=\"$dir:\$PATH\""
  fi
}

fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$1" -o "$2" || fail "could not download $1"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$2" "$1" || fail "could not download $1"
  else
    fail "curl or wget is required"
  fi
}

fail() {
  echo "unoops: $*" >&2
  exit 1
}

main
