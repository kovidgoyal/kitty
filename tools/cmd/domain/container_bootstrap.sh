# Runs kitten domain bridge in a container, see containers.go. Variables are set
# in front of this. It must be read completely by the shell before anything in it runs.
kitty_domain_main() {
    [ -n "$HOME" ] || HOME=/
    export HOME
    uid=$(id -u)
    machine="$(uname -s):$(uname -m)"
    dir=""
    # The home directory does not have to exist or be writable
    for d in "$HOME/.local/share/kitty-domain" "/var/tmp/kitty-domain-$uid" "/tmp/kitty-domain-$uid"; do
        if can_run_programs_in "$d"; then
            dir="$d"
            break
        fi
    done
    [ -n "$dir" ] || die "There is no writable directory from which programs can be run in the container, tried: $HOME /var/tmp /tmp"

    if [ -z "$KITTY_CACHE_DIRECTORY" ]; then
        cache="${XDG_CACHE_HOME:-$HOME/.cache}/kitty"
        mkdir -p "$cache" 2> /dev/null
        if [ ! -w "$cache" ] || [ ! -O "$cache" ]; then
            KITTY_CACHE_DIRECTORY="$dir/cache"
            export KITTY_CACHE_DIRECTORY
        fi
    fi
    export KITTY_DOMAIN_CLIENT_VERSION="$client_version"
    [ -n "$login_shell" ] && export KITTY_DOMAIN_LOGIN_SHELL="$login_shell"

    try_kitten own "$own_id"
    try_kitten static "$static_id"
    # there is nothing suitable, for example, because there is no network
    for k in "$(command -v kitten 2> /dev/null)" "$dir/static/kitten" "$dir/own/kitten"; do
        run_bridge "$k"
    done
    die "There is no kitten that works in the container"
}

die() {
    printf '%s\n' "$1" >&2
    exit 1
}

can_run_programs_in() {
    mkdir -p "$1" 2> /dev/null
    # others can create directories in /tmp
    { [ -d "$1" ] && [ ! -L "$1" ] && [ -O "$1" ] && chmod 700 "$1"; } 2> /dev/null || return 1
    t=$(mktemp "$1/test.XXXXXX" 2> /dev/null) || return 1
    { printf '#!/bin/sh\nexit 0\n' > "$t" && chmod 700 "$t" && "$t"; } 2> /dev/null
    rc=$?
    rm -f "$t"
    return $rc
}

run_bridge() {
    [ -n "$1" ] && [ -x "$1" ] && "$1" domain bridge --help > /dev/null 2>&1 < /dev/null || return 1
    echo "kitty-domain-run-bridge"
    exec "$1" domain bridge "local:$domain_name"
}

try_kitten() {
    k="$dir/$1/kitten"
    if [ ! -x "$k" ] || [ "$(cat "$dir/$1/id" 2> /dev/null)" != "$2" ]; then
        receive_kitten "$1" || return 1
    fi
    run_bridge "$k"
}

receive_kitten() {
    echo "kitty-domain-send-kitten:$1:$machine"
    IFS=" " read -r size id || exit 1
    [ "$size" = 0 ] && return 1
    mkdir -p "$dir/$1"
    t=$(mktemp "$dir/$1/new.XXXXXX") || die "Failed to create a file in $dir/$1"
    if head -c "$size" > "$t" && [ "$(wc -c < "$t")" -eq "$size" ] && chmod 700 "$t" && mv -f "$t" "$dir/$1/kitten" && echo "$id" > "$dir/$1/id"; then
        return 0
    fi
    rm -f "$t"
    die "Failed to save kitten in $dir/$1"
}

kitty_domain_main
