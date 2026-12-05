package cli

// ZshInitScript is the self-contained zsh integration and completion script
// emitted by `ztui init zsh` and loaded via `eval "$(ztui init zsh)"`.
const ZshInitScript = `# zfs-tui (ztui) zsh integration
# Load via: eval "$(ztui init zsh)"

# Interactive TUI wrapper that cds into the selected snapshot/live directory on exit.
zt() {
  local tmp target rc
  tmp="$(mktemp -t ztui-cwd.XXXXXX)" || return 1
  command ztui --cwd-file "$tmp" "$@"
  rc=$?
  if [[ -s "$tmp" ]]; then
    target="$(<"$tmp")"
    if [[ -n "$target" && -d "$target" ]]; then
      builtin cd -- "$target" || rc=$?
    fi
  fi
  rm -f -- "$tmp"
  return $rc
}

# Time Machine mode: tmux split with live snapshot Timeline (left) + native Yazi (right).
alias ztm='command ztui time-machine'

# Jump to <mountpoint>/.zfs/snapshot (or print with -p).
zsnap() {
  local print_only=0
  local -a args=()
  while (( $# > 0 )); do
    case "$1" in
      -p|--print) print_only=1 ;;
      --) shift; args+=("$@"); break ;;
      *) args+=("$1") ;;
    esac
    shift
  done

  local target
  target="$(command ztui path --snap-root "${args[@]}")" || return $?
  if (( print_only )); then
    print -r -- "$target"
  else
    builtin cd -- "$target"
  fi
}

# Jump to the current path inside a snapshot (default HEAD), or print with -p.
zwd() {
  local print_only=0
  local -a args=()
  while (( $# > 0 )); do
    case "$1" in
      -p|--print) print_only=1 ;;
      --) shift; args+=("$@"); break ;;
      *) args+=("$1") ;;
    esac
    shift
  done

  local target
  target="$(command ztui path "${args[@]}")" || return $?
  if (( print_only )); then
    print -r -- "$target"
  else
    builtin cd -- "$target"
  fi
}
alias zs='zwd'

# Jump from inside .zfs/snapshot/<snap>/... back to the corresponding live path (or print with -p).
zl() {
  local print_only=0
  local -a args=()
  while (( $# > 0 )); do
    case "$1" in
      -p|--print) print_only=1 ;;
      --) shift; args+=("$@"); break ;;
      *) args+=("$1") ;;
    esac
    shift
  done

  local target
  target="$(command ztui path --live "${args[@]}")" || return $?
  if (( print_only )); then
    print -r -- "$target"
  else
    builtin cd -- "$target"
  fi
}

# Convenient CLI wrappers delegating to ztui subcommands.
zlog()     { command ztui log "$@"; }
zdiff()    { command ztui diff "$@"; }
zhistory() { command ztui history "$@"; }
zr()       { command ztui restore "$@"; }
zcommit()  { command ztui commit "$@"; }
zdrop()    { command ztui drop "$@"; }

alias zrestore='zr'
alias zreset='zr'
alias zcheckout='zr'

# Zsh completion functions powered by ztui complete-snaps.
_ztui_complete_snapshots() {
  local -a lines head_items snap_items
  local line label snap
  lines=("${(@f)$(command ztui complete-snaps 2>/dev/null)}")
  (( ${#lines[@]} == 0 )) && return 1

  for line in "${lines[@]}"; do
    [[ -z "$line" ]] && continue
    label="${line%%$'\t'*}"
    snap="${line#*$'\t'}"
    [[ -z "$label" || -z "$snap" ]] && continue
    head_items+=("${label}:${snap}")
    snap_items+=("${snap}:${label}")
  done

  local ret=1
  if (( ${#head_items[@]} > 0 )); then
    _describe -V -t head-refs 'snapshot refs' head_items -Q && ret=0
  fi
  if (( ${#snap_items[@]} > 0 )); then
    _describe -V -t snapshots 'snapshot names' snap_items -Q && ret=0
  fi
  return $ret
}

_comp_ztui_snap() {
  local curcontext="$curcontext" state
  case "$service" in
    zwd|zs)
      _arguments -s \
        '-p[Print resolved path without cd]' \
        '-s[Snapshot reference]:snapshot:_ztui_complete_snapshots' \
        '1:snapshot or path:->first' \
        '2:path:_files'
      if [[ "$state" == first ]]; then
        _alternative \
          'snapshots:snapshot:_ztui_complete_snapshots' \
          'files:path:_files'
      fi
      ;;
    zdiff)
      _arguments -s \
        '-s[Snapshot reference]:snapshot:_ztui_complete_snapshots' \
        '*:path:_files'
      ;;
    zdrop)
      _arguments -s \
        '-m[Snapshot name or ref]:snapshot:_ztui_complete_snapshots' \
        '1:snapshot:_ztui_complete_snapshots' \
        '2:path:_files'
      ;;
    *)
      _ztui_complete_snapshots
      ;;
  esac
}

_comp_ztui_zr() {
  local has_sep=0 i
  for (( i = 2; i < CURRENT; i++ )); do
    if [[ "${words[i]}" == "--" ]]; then
      has_sep=1
      break
    fi
  done

  if (( has_sep )); then
    _files
    return
  fi

  if [[ "${words[CURRENT-1]}" == "-s" || "${words[CURRENT-1]}" == "--snap" ]]; then
    _ztui_complete_snapshots
    return
  fi

  _arguments -s \
    '(--hard --soft --mixed)--hard[Hard restore (rsync --delete)]' \
    '(--hard --soft --mixed)--soft[Soft restore (keep extra live files)]' \
    '(--hard --soft --mixed)--mixed[Alias for --soft]' \
    '-s[Snapshot reference]:snapshot:_ztui_complete_snapshots' \
    '(-n --dry --dry-run)'{-n,--dry,--dry-run}'[Preview restore with rsync --dry-run]' \
    '(-p --print)'{-p,--print}'[Print resolved snap and live paths only]' \
    '--no-snap[Skip automatic pre-restore safety snapshot]' \
    '--sudo[Run rsync with sudo]' \
    '*:snapshot or path:->pos'

  if [[ "$state" == pos ]]; then
    _alternative \
      'snapshots:snapshot:_ztui_complete_snapshots' \
      'files:path:_files'
  fi
}

# Preserve chronological snapshot ordering in fzf-tab.
zstyle ':fzf-tab:complete:(zwd|zs|zdiff|zr|zrestore|zreset|zcheckout|zdrop):*' fzf-flags --no-sort

if (( $+functions[compdef] )); then
  compdef _comp_ztui_snap zwd zs zdiff zdrop
  compdef _comp_ztui_zr zr zrestore zreset zcheckout
fi
`
