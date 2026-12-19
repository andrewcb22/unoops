#!/usr/bin/env bash
# Drives real interactive shells through the hooks, in a throwaway folder.
# Usage: test/hooks.sh <path to unoops> <bash|zsh>
set -euo pipefail
exe=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
sh=$2
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export UNOOPS_HOME=$tmp/data HOME=$tmp/home
mkdir -p "$tmp/home" "$tmp/proj/photos"
for i in 1 2 3; do echo "img$i" >"$tmp/proj/photos/$i.jpg"; done
echo SECRET=1 >"$tmp/proj/.env"

cat >"$tmp/rc" <<EOF
PS1='> '
HISTCONTROL=ignorespace
PATH="$(dirname "$exe"):\$PATH"
eval "\$('$exe' init $sh)"
cd "$tmp/proj"
EOF
cat >"$tmp/in" <<EOF
ls
rm -rf photos .env
test ! -e photos && echo "check: deleted"
"$exe" -y
cat photos/3.jpg .env
 rm .env
"$exe" -y
test -e .env && echo "check: hidden command undone"
ls
 ls; rm photos/2.jpg
"$exe" -y
test -e photos/2.jpg && echo "check: harmless-looking start undone"
false
echo "check: status=\$?"
echo hi > new.txt; mkdir k && mv photos k/
"$exe" -y
test ! -e new.txt && test -e photos/1.jpg && echo "check: compound undone"
"$exe" redo -y
test -e k/photos/1.jpg && echo "check: redone"
"$exe" log
exit
EOF

if [[ $sh == zsh ]]; then
  cp "$tmp/rc" "$tmp/home/.zshrc"
  out=$(ZDOTDIR=$tmp/home zsh -i <"$tmp/in" 2>&1) || true
else
  out=$(bash --rcfile "$tmp/rc" -i <"$tmp/in" 2>&1) || true
fi
echo "$out"
for want in "deleted" "hidden command undone" "harmless-looking start undone" "status=1" "compound undone" "redone"; do
  grep -q "^check: $want\|> check: $want" <<<"$out" || { echo "FAILED in $sh: $want"; exit 1; }
done
if grep -qE '#[0-9]+ .*(rm \.env|rm photos/2)' <<<"$out"; then echo "FAILED in $sh: hidden text was logged"; exit 1; fi
grep -qE "^(> )?img3" <<<"$out" && grep -qE "^(> )?SECRET=1" <<<"$out" || { echo "FAILED in $sh: contents"; exit 1; }
echo "$sh: all good"
