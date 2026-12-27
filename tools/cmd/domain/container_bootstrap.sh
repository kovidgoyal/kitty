# Runs kitten domain bridge in a container, see containers.go. Variables are set
# in front of this. It must be read completely by the shell before anything in it runs.
kitty_domain_main() {
    [ -n "$HOME" ] || HOME=/
    export HOME
    [ -n "$is_instance" ] && enter_home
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
    [ -n "$copy_files" ] && receive_files

    try_kitten own "$own_id"
    try_kitten static "$static_id"
    # there is nothing suitable, for example, because there is no network
    for k in "$(command -v kitten 2> /dev/null)" "$dir/static/kitten" "$dir/own/kitten"; do
        run_bridge "$k"
    done
    die "There is no kitten that works in the container"
}

# The commands run in instances start in the home directory of root, even when
# another user is switched to, and su sets SHELL to the shell it was told to use
enter_home() {
    cd "$HOME" 2> /dev/null || cd /
    s=$(getent passwd "$(id -un)" 2> /dev/null | cut -d: -f7)
    [ -n "$s" ] && [ -x "$s" ] && SHELL="$s" && export SHELL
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
    [ -n "$1" ] && [ -x "$1" ] && "$1" domain bridge --check-kitten "$1" > /dev/null 2>&1 < /dev/null || return 1
    echo "kitty-domain-run-bridge"
    exec "$1" domain bridge "local:$domain_name"
}

receive_files() {
    echo "kitty-domain-check-home"
    IFS= read -r marker || exit 1
    shared="no"
    [ -n "$marker" ] && [ -e "$HOME/$marker" ] && shared="yes"
    echo "kitty-domain-send-files:$shared:$HOME"
    IFS=" " read -r size || exit 1
    [ "$size" = 0 ] && return 0
    t=$(mktemp -d "$dir/files.XXXXXX") || die "Failed to create a directory in $dir"
    # all of it has to be read, as what follows is for something else
    if ! { head -c "$size" > "$t/files.tar.gz" && [ "$(wc -c < "$t/files.tar.gz")" -eq "$size" ]; }; then
        rm -rf "$t"
        die "Failed to receive the files to copy in $dir"
    fi
    errors=$(install_files "$t" 2>&1) && [ -z "$errors" ] || echo "kitty-domain-copy-failed:$(printf '%s' "$errors" | tail -n 1)"
    rm -rf "$t"
}

install_files() (
    command -v tar > /dev/null 2>&1 || die "tar is not available"
    mkdir "$1/x" && tar xzpf "$1/files.tar.gz" -C "$1/x" || exit 1
    . "$1/x/bootstrap-utils.sh"
    if [ -d "$1/x/home" ]; then mv_files_and_dirs "$1/x/home" "$HOME"; fi
    if [ -d "$1/x/root" ]; then mv_files_and_dirs "$1/x/root" ""; fi
)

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
