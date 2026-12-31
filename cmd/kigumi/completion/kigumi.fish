# Completes kigumi in fish. Save it with:
#   kigumi completion fish > ~/.config/fish/completions/kigumi.fish
function __kigumi_complete
    set -l words (commandline -opc)
    set -l cur (commandline -ct)
    set -l out (command $words[1] __complete $words[2..] "+$cur" 2>/dev/null)
    or return
    set -l files (string replace -r '^-[^=]*=' '' -- $cur)
    set -l before (string sub -l (math (string length -- "$cur") - (string length -- "$files")) -- "$cur")
    switch $out[-1]
        case :files
            printf '%s\n' $before(__fish_complete_path "$files")
        case :dirs
            printf '%s\n' $before(__fish_complete_directories "$files" "")
        case '*'
            printf '%s\n' $out[1..-2]
    end
end
complete -c kigumi -f -k -a '(__kigumi_complete)'
