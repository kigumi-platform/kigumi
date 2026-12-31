# Completes kigumi in bash. Load it with: source <(kigumi completion bash)
_kigumi() {
  local line cur out then value i
  local -a words
  COMPREPLY=()
  # bash splits words at : and =, which names here have, so split the line.
  line=${COMP_LINE:0:COMP_POINT}
  read -ra words <<<"$line"
  [[ $line == *[[:space:]] ]] && words+=("")
  ((${#words[@]} > 1)) || return
  cur=${words[-1]}
  unset 'words[-1]'
  out=$("${words[0]/#\~/$HOME}" __complete "${words[@]:1}" "+$cur" 2>/dev/null) || return
  then=${out##*$'\n'}
  # bash replaces only what comes after the last : or =.
  local cut=${cur%"${cur##*[:=]}"}
  while IFS=$'\t' read -r value _; do
    [[ $value == :* || -z $value ]] || COMPREPLY+=("${value#"$cut"}")
  done <<<"$out"
  case $then in
    :files) compopt -o filenames; mapfile -t COMPREPLY < <(compgen -f -- "${cur##*=}") ;;
    :dirs) compopt -o filenames; mapfile -t COMPREPLY < <(compgen -d -- "${cur##*=}") ;;
    :more) compopt -o nospace ;;
  esac
}
complete -F _kigumi kigumi
