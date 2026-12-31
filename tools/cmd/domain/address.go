// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	net_url "net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/machine_id"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// The address of a domain, which is a daemon that runs programs in ptys. One of:
//
//	local:name             a daemon on this computer, the name can be empty
//	unix:/path or unix:@x  a daemon on this computer using exactly this socket
//	ssh://user@host:port/name options
//	                       the daemon local:name on another computer. Only the host is required,
//	                       the options are those of the ssh program.
//	podman://user@container/name options
//	docker://user@container/name options
//	                       the daemon local:name in a container. Only the container is required,
//	                       the options are those that podman and docker have before the exec command.
//	distrobox://container/name options
//	                       the same, using the distrobox enter command and its options
//	toolbox://container/name options
//	                       the same, using Toolbx, the options are those that toolbox has before the run command
//	k8s://pod/name options
//	                       the daemon local:name in a Kubernetes pod, using kubectl exec and its options
//	incus://user@remote:instance/name options
//	lxd://user@remote:instance/name options
//	                       the daemon local:name in an Incus or LXD instance, using incus exec or lxc exec, the
//	                       options being those that are before exec. Only the instance is required.
//	exec:name command      the daemon local:name wherever command, when followed by sh, runs a shell
type Address struct {
	Scheme string
	// For all but unix
	Name string
	// For unix, the path of the socket, starts with @ for an abstract socket
	Path string
	// For ssh and containers, all but the host can be empty. For exec the options are the command.
	// The options are as typed, to be split like a shell does.
	User, Host, Port, Options string
}

func (a Address) String() string {
	switch a.Scheme {
	case "unix":
		return "unix:" + a.Path
	case "ssh", "podman", "docker", "distrobox", "toolbox", "k8s", "incus", "lxd":
		return a.url()
	case "exec":
		return "exec:" + percent_encode(a.Name) + " " + a.Options
	}
	return a.Scheme + ":" + a.Name
}

const address_prefixes = "local:, unix:, ssh:, podman:, docker:, distrobox:, toolbox:, k8s:, incus:, lxd: or exec:"

const max_name_length = 128

func has_control_characters(x string) bool {
	return strings.ContainsFunc(x, func(r rune) bool { return r < ' ' || (r >= 0x7f && r < 0xa0) || r == utf8_error })
}

func check_name(what, name string) error {
	if len(name) > max_name_length {
		return fmt.Errorf("The name of a %s must be at most %d bytes long", what, max_name_length)
	}
	if has_control_characters(name) {
		return fmt.Errorf("The name of a %s must not contain control characters or invalid UTF-8: %#v", what, name)
	}
	return nil
}

const utf8_error = '\uFFFD'

// An empty spec is the same as local:
func ParseAddress(spec string) (ans Address, err error) {
	if spec == "" {
		spec = "local:"
	}
	scheme, rest, found := strings.Cut(spec, ":")
	if !found {
		return ans, fmt.Errorf("%#v is not a valid address for a domain, it must start with %s", spec, address_prefixes)
	}
	ans.Scheme = scheme
	switch scheme {
	case "local":
		ans.Name = rest
		return ans, check_name("domain", rest)
	case "unix":
		if has_control_characters(rest) {
			return ans, fmt.Errorf("The path to the socket of a domain must not contain control characters or invalid UTF-8: %#v", rest)
		}
		if strings.HasPrefix(rest, "@") {
			if runtime.GOOS != "linux" {
				return ans, fmt.Errorf("Abstract UNIX sockets are only supported on Linux. Cannot use: %s", spec)
			}
			if rest == "@" {
				return ans, fmt.Errorf("The abstract UNIX socket has no name: %s", spec)
			}
			ans.Path = rest
			return ans, check_socket_path(rest)
		}
		ans.Path = utils.Expanduser(rest)
		if !filepath.IsAbs(ans.Path) {
			return ans, fmt.Errorf("The path to the socket of a domain must be absolute, not: %s", spec)
		}
		ans.Path = filepath.Clean(ans.Path)
		return ans, check_socket_path(ans.Path)
	case "ssh":
		return parse_ssh_address(spec)
	case "podman", "docker", "distrobox", "toolbox", "k8s", "incus", "lxd":
		return parse_container_address(scheme, spec)
	case "exec":
		return parse_exec_address(spec)
	case "tcp":
		return ans, fmt.Errorf("Domains using %s are not supported yet: %s", scheme, spec)
	}
	return ans, fmt.Errorf("Unknown type of domain: %#v in the address: %s", scheme, spec)
}

// Whether the domain is on another computer or in a container, so that it is reached using a connector
func (a Address) is_remote() bool { return a.Scheme == "ssh" || a.Scheme == "exec" || a.is_container() }

func (a Address) is_container() bool {
	switch a.Scheme {
	case "podman", "docker", "distrobox", "toolbox", "k8s":
		return true
	}
	return a.is_instance()
}

// Whether the domain is in an instance of Incus or LXD, which are like separate computers
func (a Address) is_instance() bool { return a.Scheme == "incus" || a.Scheme == "lxd" }

// Encodes everything that can be encoded, must match quote() in options/utils.py
func percent_encode(x string) string {
	b := strings.Builder{}
	for _, ch := range []byte(x) {
		if ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ('0' <= ch && ch <= '9') || strings.IndexByte("-._~", ch) > -1 {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

func (a Address) url() string {
	b := strings.Builder{}
	b.WriteString(a.Scheme + "://")
	if a.User != "" {
		b.WriteString(percent_encode(a.User) + "@")
	}
	if strings.Contains(a.Host, ":") && a.Scheme == "ssh" {
		b.WriteString("[" + a.Host + "]")
	} else {
		b.WriteString(a.Host)
	}
	if a.Port != "" {
		b.WriteString(":" + a.Port)
	}
	if a.Name != "" {
		b.WriteString("/" + percent_encode(a.Name))
	}
	if a.Options != "" {
		b.WriteString(" " + a.Options)
	}
	return b.String()
}

func has_invalid_characters(spec string) bool {
	return strings.ContainsFunc(spec, func(r rune) bool { return r < ' ' || (r >= 0x7f && r < 0xa0) || r == utf8_error })
}

var container_name_pattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// The name of an instance can be preceded by that of the server it is on
var instance_name_pattern = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9_.-]*:)?[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func parse_container_address(scheme, spec string) (ans Address, err error) {
	fail := func(reason string) (Address, error) {
		return Address{}, fmt.Errorf("%#v is not a valid address for a domain, %s", spec, reason)
	}
	if has_invalid_characters(spec) {
		return fail("it has control characters or invalid UTF-8")
	}
	url, options, _ := strings.Cut(spec, " ")
	ans.Scheme, ans.Options = scheme, strings.Trim(options, " ")
	if _, err := shlex.Split(ans.Options); err != nil {
		return fail("its options are invalid: " + err.Error())
	}
	rest, found := strings.CutPrefix(url, scheme+"://")
	if !found {
		return fail("it must start with " + scheme + "://")
	}
	authority, name, _ := strings.Cut(rest, "/")
	if ans.Name, err = net_url.PathUnescape(strings.TrimSuffix(name, "/")); err != nil {
		return fail(err.Error())
	}
	ans.Host = authority
	if i := strings.LastIndexByte(authority, '@'); i > -1 {
		ans.Host = authority[i+1:]
		if ans.User, err = net_url.PathUnescape(authority[:i]); err != nil {
			return fail(err.Error())
		}
		if ans.User == "" {
			return fail("the name of the user is empty")
		}
		if scheme == "distrobox" || scheme == "toolbox" || scheme == "k8s" {
			return fail(scheme + " does not allow specifying the user")
		}
		if ans.is_instance() && ans.User[0] == '-' { // it would be an option of su
			return fail("the name of the user is invalid")
		}
	}
	pattern := container_name_pattern
	if ans.is_instance() {
		pattern = instance_name_pattern
	}
	if !pattern.MatchString(ans.Host) {
		return fail("the name of the container is missing or invalid")
	}
	for _, x := range []string{ans.User, ans.Name} {
		if err = check_name("user or domain", x); err != nil {
			return Address{}, err
		}
	}
	return ans, nil
}

func parse_exec_address(spec string) (ans Address, err error) {
	fail := func(reason string) (Address, error) {
		return Address{}, fmt.Errorf("%#v is not a valid address for a domain, %s", spec, reason)
	}
	if has_invalid_characters(spec) {
		return fail("it has control characters or invalid UTF-8")
	}
	name, command, _ := strings.Cut(strings.TrimPrefix(spec, "exec:"), " ")
	ans.Scheme, ans.Options = "exec", strings.Trim(command, " ")
	if words, err := shlex.Split(ans.Options); err != nil {
		return fail("its command is invalid: " + err.Error())
	} else if len(words) == 0 || words[0] == "" {
		return fail("it has no command, it must be of the form exec:name command")
	}
	if ans.Name, err = net_url.PathUnescape(name); err != nil {
		return fail(err.Error())
	}
	return ans, check_name("domain", ans.Name)
}

// Everything that OpenSSH accepts, and in addition IPv6 addresses in brackets, the name of the domain and options
func parse_ssh_address(spec string) (ans Address, err error) {
	fail := func(reason string) (Address, error) {
		return Address{}, fmt.Errorf("%#v is not a valid address for a domain, %s", spec, reason)
	}
	if has_invalid_characters(spec) {
		return fail("it has control characters or invalid UTF-8")
	}
	url, options, _ := strings.Cut(spec, " ")
	ans.Scheme, ans.Options = "ssh", strings.Trim(options, " ")
	if _, err := shlex.Split(ans.Options); err != nil {
		return fail("its options are invalid: " + err.Error())
	}
	rest, found := strings.CutPrefix(url, "ssh://")
	if !found {
		return fail("it must start with ssh://")
	}
	authority, name, _ := strings.Cut(rest, "/")
	if ans.Name, err = net_url.PathUnescape(strings.TrimSuffix(name, "/")); err != nil {
		return fail(err.Error())
	}
	host := authority
	if i := strings.LastIndexByte(authority, '@'); i > -1 {
		user, _, _ := strings.Cut(authority[:i], ";") // connection parameters, which OpenSSH ignores
		if ans.User, err = net_url.PathUnescape(user); err != nil {
			return fail(err.Error())
		}
		if ans.User == "" {
			return fail("the name of the user is empty")
		}
		host = authority[i+1:]
	}
	port, has_port := "", false
	if strings.HasPrefix(host, "[") {
		var after string
		if ans.Host, after, found = strings.Cut(host[1:], "]"); !found || (after != "" && after[0] != ':') {
			return fail("the IPv6 address is invalid")
		}
		if after != "" {
			port, has_port = after[1:], true
		}
	} else if strings.Count(host, ":") > 1 {
		return fail("IPv6 addresses must be enclosed in brackets")
	} else {
		ans.Host, port, has_port = strings.Cut(host, ":")
	}
	if ans.Host == "" || ans.Host[0] == '-' || strings.ContainsAny(ans.Host, "[]") {
		return fail("the name of the host is missing or invalid")
	}
	if has_port {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return fail("the port is invalid")
		}
		ans.Port = strconv.FormatUint(n, 10)
	}
	for _, x := range []string{ans.User, ans.Name} {
		if err = check_name("user or domain", x); err != nil {
			return Address{}, err
		}
	}
	return ans, nil
}

func (a Address) is_abstract() bool { return strings.HasPrefix(a.Path, "@") }

func check_socket_path(path string) error {
	// sun_path must have space for a trailing NUL as well
	limit := len(syscall.RawSockaddrUnix{}.Path) - 1
	if len(path) > limit {
		return fmt.Errorf("The path to the socket is too long, the operating system allows only %d bytes: %s\nUse a domain with a shorter path of the form unix:/path/to/socket", limit, path)
	}
	return nil
}

func owned_by_us(st fs.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == os.Geteuid()
}

// The directory with the sockets of local: domains, which only the user can
// access. It is in the cache directory, as directories for temporary files are
// cleaned periodically and the runtime directory is removed on logout.
func sockets_dir() (string, error) {
	ans := filepath.Join(utils.CacheDir(), "domains")
	if err := os.MkdirAll(ans, 0o700); err != nil {
		return "", err
	}
	st, err := os.Lstat(ans)
	if err != nil {
		return "", err
	}
	if !st.IsDir() || !owned_by_us(st) {
		return "", fmt.Errorf("%s must be a directory owned by you", ans)
	}
	if st.Mode().Perm() != 0o700 {
		if err = os.Chmod(ans, 0o700); err != nil {
			return "", err
		}
	}
	return ans, nil
}

// Files that exist only inside containers. The last is in Kubernetes pods, whose
// containers can share a home directory and have the same host name.
var container_markers = []string{"/run/.containerenv", "/.dockerenv", "/var/run/secrets/kubernetes.io"}

// Identifies the container this process is running in, empty if it is not in
// one. Containers, for example, those of distrobox, can share the home directory,
// machine id, host name and process ids with the computer they run on. They always have
// a root directory of their own. It changes when the container is restarted,
// which is fine, as that ends the daemons in it.
var container_id = sync.OnceValue(func() string {
	markers := container_markers
	// pods need not have a service account token, but always have this
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		markers = append(slices.Clone(markers), "/")
	}
	return container_id_for("/", markers)
})

func container_id_for(root string, markers []string) string {
	for _, path := range markers {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if st, err := os.Stat(root); err == nil {
			if s, ok := st.Sys().(*syscall.Stat_t); ok {
				return fmt.Sprintf("%d:%d", s.Dev, s.Ino)
			}
		}
	}
	return ""
}

// Identifies the domain on this computer. The home directory can be shared by
// several computers and containers, each of which has its own domains. Hashing also keeps
// paths short and allows any name.
func (a Address) hash() string {
	mid, err := machine_id.MachineId()
	if err != nil || mid == "" {
		if mid, err = os.Hostname(); err != nil {
			mid = "unknown"
		}
	}
	if c := container_id(); c != "" {
		mid += "\x00" + c
	}
	h := sha256.Sum256([]byte(mid + "\x00" + a.String()))
	return hex.EncodeToString(h[:8])
}

// The path of the socket of the domain
func (a Address) socket_path() (string, error) {
	if a.is_remote() {
		return "", fmt.Errorf("The domain %s is on another computer or in a container", a)
	}
	if a.Scheme == "unix" {
		return a.Path, nil
	}
	dir, err := sockets_dir()
	if err != nil {
		return "", err
	}
	ans := filepath.Join(dir, a.hash())
	return ans, check_socket_path(ans)
}

// Remove the socket left behind at path by a daemon that is gone. Anything
// else is kept, as the address may have been given by mistake.
func remove_socket(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if st.Mode().Type() != fs.ModeSocket || !owned_by_us(st) {
		return fmt.Errorf("%s exists and is not a socket owned by you, refusing to replace it", path)
	}
	return os.Remove(path)
}
