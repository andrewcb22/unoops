# unoops: snapshots the folder around each command. Add to ~/.bashrc:
#   eval "$(unoops init bash)"
if [[ $- == *i* && -z ${_unoops_on:-} ]]; then
  if [[ -n $(trap -p DEBUG) && -z ${bash_preexec_imported:-} ]]; then
    echo "unoops: another tool already uses bash's DEBUG trap; protection is off in this shell" >&2
  else
    _unoops_on=1 _unoops_op= _unoops_ready=
    _unoops_before() { # $1: command line, $2: 1 when the text may be incomplete
      _unoops_op=$(UNOOPS_CMD=$1 UNOOPS_PARTIAL=${2:-} __UNOOPS__ hook-before)
    }
    _unoops_after() {
      local status=$?
      if [[ -n $_unoops_op ]]; then
        __UNOOPS__ hook-after "$_unoops_op"
        _unoops_op=
      fi
      return $status
    }
    if [[ -n ${bash_preexec_imported:-} ]]; then
      preexec_functions+=(_unoops_before)
      precmd_functions+=(_unoops_after)
    else
      _unoops_debug() {
        [[ -n $_unoops_ready && -z ${COMP_LINE:-} && $BASH_COMMAND != _unoops_* ]] || return 0
        _unoops_ready=
        local line
        line=$(HISTTIMEFORMAT= builtin history 1)
        line=${line#"${line%%[![:space:]]*}"}
        line=${line#*[[:space:]]}
        line=${line#"${line%%[![:space:]]*}"}
        # History can lag (ignorespace, aliases): then trust bash instead.
        if [[ -n $line && $line == *"$BASH_COMMAND"* ]]; then
          _unoops_before "$line"
        else
          _unoops_before "$BASH_COMMAND" 1
        fi
        return 0
      }
      _unoops_arm() { local status=$?; _unoops_ready=1; return $status; }
      if [[ $(declare -p PROMPT_COMMAND 2>/dev/null) == "declare -a"* ]]; then
        PROMPT_COMMAND=(_unoops_after "${PROMPT_COMMAND[@]}" _unoops_arm)
      else
        PROMPT_COMMAND="_unoops_after${PROMPT_COMMAND:+
$PROMPT_COMMAND}
_unoops_arm"
      fi
      trap '_unoops_debug' DEBUG
    fi
  fi
fi
