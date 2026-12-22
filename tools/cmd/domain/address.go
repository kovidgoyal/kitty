// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/machine_id"
)

var _ = fmt.Print

// The address of a domain, which is a daemon that runs programs in ptys. One of:
//
//	local:name             a daemon on this computer, the name can be empty
//	unix:/path or unix:@x  a daemon on this computer using exactly this socket
type Address struct {
	Scheme string
	// For local
	Name string
	// For unix, the path of the socket, starts with @ for an abstract socket
	Path string
}

func (a Address) String() string {
	if a.Scheme == "unix" {
		return "unix:" + a.Path
	}
	return a.Scheme + ":" + a.Name
}

const max_name_length = 128

func check_name(what, name string) error {
	if len(name) > max_name_length {
		return fmt.Errorf("The name of a %s must be at most %d bytes long", what, max_name_length)
	}
	if strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || (r >= 0x7f && r < 0xa0) || r == utf8_error }) {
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
		return ans, fmt.Errorf("%#v is not a valid address for a domain, it must start with local: or unix:", spec)
	}
	ans.Scheme = scheme
	switch scheme {
	case "local":
		ans.Name = rest
		return ans, check_name("domain", rest)
	case "unix":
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
	case "ssh", "tcp":
		return ans, fmt.Errorf("Domains using %s are not supported yet: %s", scheme, spec)
	}
	return ans, fmt.Errorf("Unknown type of domain: %#v in the address: %s", scheme, spec)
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

// Identifies the domain on this computer. The home directory can be shared by
// several computers, each of which has its own domains. Hashing also keeps
// paths short and allows any name.
func (a Address) hash() string {
	mid, err := machine_id.MachineId()
	if err != nil || mid == "" {
		if mid, err = os.Hostname(); err != nil {
			mid = "unknown"
		}
	}
	h := sha256.Sum256([]byte(mid + "\x00" + a.String()))
	return hex.EncodeToString(h[:8])
}

// The path of the socket of the domain
func (a Address) socket_path() (string, error) {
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
