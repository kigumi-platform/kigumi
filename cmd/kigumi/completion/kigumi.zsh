#compdef kigumi
# Completes kigumi in zsh. Load it with: source <(kigumi completion zsh)
_kigumi() {
  local program=${(Q)words[1]} out then value about
  local -a found
  out=$("${program/#\~/$HOME}" __complete "${(@Q)words[2,CURRENT-1]}" "+${(Q)PREFIX}" 2>/dev/null) || return 1
  then=${out##*$'\n'}
  while IFS=$'\t' read -r value about; do
    [[ -z $value || $value == :* ]] || found+=("${value//:/\\:}${about:+:$about}")
  done <<<"$out"
  case $then in
    :files) compset -P '*='; _files ;;
    :dirs) compset -P '*='; _files -/ ;;
    :more) _describe -V kigumi found -S '' ;;
    *) _describe -V kigumi found ;;
  esac
}
if [[ $funcstack[1] == _kigumi ]]; then
  _kigumi "$@"
else
  compdef _kigumi kigumi
fi
