# unoops: snapshots the folder around each command. Add to ~/.zshrc:
#   eval "$(unoops init zsh)"
if [[ -o interactive && -z ${_unoops_on:-} ]]; then
  typeset -g _unoops_on=1 _unoops_op=
  _unoops_before() {
    _unoops_op=$(UNOOPS_CMD=$1 __UNOOPS__ hook-before)
    return 0
  }
  _unoops_after() {
    local ret=$?
    if [[ -n $_unoops_op ]]; then
      __UNOOPS__ hook-after "$_unoops_op"
      _unoops_op=
    fi
    return $ret
  }
  autoload -Uz add-zsh-hook
  add-zsh-hook preexec _unoops_before
  add-zsh-hook precmd _unoops_after
fi
