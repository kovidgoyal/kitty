// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package ssh

import (
	"errors"
	"fmt"
	net_url "net/url"
	"os"
	"strings"

	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Used to connect to the daemon of a domain on another computer
type DomainCommand struct {
	Argv []string
	// Must be sent to the STDIN of the command, anything after it goes to the daemon
	Input string
}

const (
	// The version of kitty being connected from. The daemon and the bridge can be older or newer
	// than it. A bridge that needs to behave differently for some versions must use this, as it
	// is sent before the bridge starts and bridges that do not know about it ignore it.
	DomainClientVersionEnvVar = "KITTY_DOMAIN_CLIENT_VERSION"
	// ssh.conf can have a shell and shell integration settings for the host, these tell the daemon about them
	DomainShellEnvVar            = "KITTY_DOMAIN_SHELL"
	DomainShellIntegrationEnvVar = "KITTY_DOMAIN_SHELL_INTEGRATION"
	// Whether shells are run as login shells, which is the default, unless this is set to no
	DomainLoginShellEnvVar = "KITTY_DOMAIN_LOGIN_SHELL"
)

// The version of kitten to install for domains when there is none that supports them on the
// other computer: latest or nightly. TODO: Change to latest once there is a release that has domains.
const DomainKittenVersion = "nightly"

// Runs a kitten that has support for domains, the name of the domain is $0. The version of kitty on the
// computer being connected from is in the environment. A kitten installed by the ssh kitten that is older
// is updated, at most once a day for a version, continuing with the old one if that fails. The kitten in
// PATH is used, unless it is older and the one installed by the ssh kitten is newer than it. A kitten
// not installed by the ssh kitten is never changed and nothing is ever downgraded on purpose. There
// must not be any single quotes, exclamation marks, backslashes or newlines in it, for the sake of login shells.
const domain_bridge_script = `n="$0"; k="$SSH_KITTEN_KITTY_DIR/kitten"; m="${k%/bin/kitten}/install-tool/kitten"; ` +
	`v="$` + DomainClientVersionEnvVar + `"; f=` + DomainKittenVersion + `; [ $f = latest ] && f="$v"; ` +
	`ver() { "$1" --version 2>/dev/null </dev/null | cut -d" " -f2; }; ` +
	`older() { ( IFS=.; set -- $1 $2; [ $# = 6 ] && { [ $1 -lt $4 ] || { [ $1 -eq $4 ] && ` +
	`{ [ $2 -lt $5 ] || { [ $2 -eq $5 ] && [ $3 -lt $6 ]; }; }; }; } ) 2>/dev/null; }; ` +
	`has() { command -v "$1" >/dev/null 2>&1 || return 1; ` +
	`e=$(KITTEN_DOWNLOAD_VERSION=` + DomainKittenVersion + ` "$1" domain bridge --help 2>&1 >/dev/null </dev/null); }; ` +
	`upd() { t=""; command -v timeout >/dev/null 2>&1 && t="timeout 120"; u=$($t "$k" update-self --fetch-version $f 2>&1 >/dev/null </dev/null); }; ` +
	`s="$m.update-attempt"; [ -x "$m" ] && older "$(ver "$m")" "$v" && ` +
	`{ [ "$(cat "$s" 2>/dev/null)" = "$v" ] && [ -n "$(find "$s" -mtime -1 2>/dev/null)" ] || { echo "$v" > "$s"; upd; }; }; ` +
	`c=""; p=$(command -v kitten 2>/dev/null); has "$p" && c="$p"; ` +
	`[ -n "$c" ] && [ -x "$m" ] && o=$(ver "$c") && older "$o" "$v" && older "$o" "$(ver "$m")" && has "$m" && c="$m"; ` +
	`[ -z "$c" ] && { has "$k" || { upd && has "$k"; }; } && c="$k"; ` +
	`[ -n "$c" ] && exec "$c" domain bridge "local:$n"; ` +
	`printf "%s" "$e" "$u" >&2; echo >&2; ` +
	`echo "There is no kitten that supports domains on the remote computer, install a recent version of kitty or kitten on it" >&2; exit 1`

// The files to copy when connecting to a domain
type DomainFiles struct {
	// Whether to copy at all, which is only when the user wants to connect
	Enabled bool
	// In addition to those from ssh.conf
	Extra []*CopyInstruction
	// Called for what cannot be copied, which does not prevent connecting
	OnError func(error)
}

// The ssh command to connect to the domain with the specified name. The settings
// for the host in ssh.conf are used, where they make sense. When use_askpass is
// true ssh asks for passwords and the like via kitty, using its controlling terminal.
func CommandForDomain(host, user, port string, options []string, name string, use_askpass bool, files DomainFiles) (*DomainCommand, error) {
	on_error := files.OnError
	if on_error == nil {
		on_error = func(err error) { fmt.Fprintln(os.Stderr, err) }
	}
	ssh_args, server_args, passthrough, found_extra_args, err := ParseSSHArgs(append(append([]string{}, options...), "--", host), "--kitten")
	if err != nil {
		return nil, fmt.Errorf("Invalid ssh options: %s with error: %w", strings.Join(options, " "), err)
	}
	if passthrough || len(server_args) != 1 {
		return nil, fmt.Errorf("These ssh options cannot be used with domains: %s", strings.Join(options, " "))
	}
	// Of the kitty that runs this process, if any. They have no meaning for the programs in the domain.
	for _, x := range []string{"KITTY_PID", "KITTY_WINDOW_ID", "KITTY_PUBLIC_KEY", "KITTY_LISTEN_ON", "KITTY_DOMAIN_WINDOW", "WINDOWID"} {
		if err = os.Unsetenv(x); err != nil {
			return nil, err
		}
	}
	uname, hostname := get_destination(host)
	if user != "" {
		uname = user
	}
	overrides, literal_env, err := parse_kitten_args(found_extra_args, uname, hostname)
	if err != nil {
		return nil, err
	}
	host_opts, bad_lines, err := load_config(hostname, uname, overrides)
	if err != nil {
		return nil, err
	}
	for _, x := range bad_lines {
		on_error(fmt.Errorf("Ignoring bad config line: %s:%d with error: %s", x.Src_file, x.Line_number, x.Err))
	}
	if err = resolve_secrets(host_opts, true); err != nil {
		return nil, err
	}
	if host_opts.Delegate != "" {
		return nil, errors.New("ssh.conf uses delegate for this host, so it cannot be used for domains")
	}
	if host_opts.Remote_kitty == Remote_kitty_no {
		host_opts.Remote_kitty = Remote_kitty_if_needed // it is what runs the daemon
	}
	if files.Enabled {
		host_opts.Copy = append(host_opts.Copy, files.Extra...)
	} else {
		host_opts.Copy = nil
	}
	if use_askpass && (host_opts.Askpass == Askpass_native || (host_opts.Askpass == Askpass_unless_set && os.Getenv("SSH_ASKPASS") == "")) {
		set_askpass(hostname, uname, overrides)
	}
	if literal_env == nil {
		literal_env = make(map[string]string)
	}
	literal_env[DomainShellEnvVar] = host_opts.Login_shell
	literal_env[DomainClientVersionEnvVar] = kitty.VersionString
	if host_opts.Shell_integration != "inherited" {
		literal_env[DomainShellIntegrationEnvVar] = host_opts.Shell_integration
	}
	// Shells differ in what is special inside quotes, so there must be no quotes, backslashes or exclamation marks in the name
	cd := connection_data{
		remote_args: []string{"exec", "sh", "-c", "'" + domain_bridge_script + "'", utils.QuoteStringForSH(net_url.PathEscape(name))},
		host_opts:   host_opts, hostname_for_match: hostname, username: uname, literal_env: literal_env,
		request_id: "domain", dont_create_shm: true, read_from_stdin: true, on_copy_error: on_error,
	}
	if err = get_remote_command(&cd); err != nil {
		return nil, err
	}
	// In ssh CLI parsing the first value wins
	argv := append([]string{SSHExe(), "-o", "RemoteCommand=none"}, ssh_args...)
	// The connection is not shared, as then it could not be known whether it still works, or be closed
	argv = append(argv, "-o", "ControlPath=none", "-o", "ConnectTimeout=20")
	// The domain has a keepalive of its own, but only once there is a connection to its daemon
	argv = append(argv, "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-T")
	if user != "" {
		argv = append(argv, "-l", user)
	}
	if port != "" {
		argv = append(argv, "-p", port)
	}
	argv = append(append(argv, "--", host), cd.rcmd...)
	input := strings.Builder{}
	input.WriteString("\nKITTY_DATA_START\nOK\n") // the empty line discards leading data
	for data := cd.tarfile; data != ""; {
		n := min(len(data), 254) // see get_ssh_data()
		input.WriteString(data[:n])
		input.WriteByte('\n')
		data = data[n:]
	}
	input.WriteString("KITTY_DATA_END\n")
	return &DomainCommand{Argv: argv, Input: input.String()}, nil
}
