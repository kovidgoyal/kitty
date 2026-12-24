function __ksi_completions
    set --local ct (commandline --current-token)
    # A quoted or escaped ~ is not expanded by the shell, so leave such words as typed
    if not string match --quiet --regex -- '^[\'"\\\\]~(/|$)' "$ct"
        set ct (string unescape -- "$ct")
    end
    set --local tokens (commandline --tokenize --cut-at-cursor --current-process)
    printf "%s\n" $tokens "$ct" | command kitten __complete__ fish | source -
end

complete -f -c clone-in-kitty -a "(__ksi_completions)"
