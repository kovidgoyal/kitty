// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"os"
	"strings"
	"sync"
)

var _ = fmt.Print

var hostname string = "*"

var Hostname = sync.OnceValue(func() string {
	h, err := os.Hostname()
	if err == nil {
		return h
	}
	return ""
})

// Host names are not case sensitive and can be written with a trailing dot
func normalize_hostname(host string) string {
	if len(host) > 1 {
		host = strings.TrimSuffix(host, ".")
	}
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, host)
}

// IsLocalHost checks if the host of a URL, without any user or port, refers to
// the computer named local_hostname. This must match is_local_netloc() in
// kitty/utils.py, both are tested against kitty_tests/local_host_tests.json
func IsLocalHost(host, local_hostname string) bool {
	if host == "" {
		return true
	}
	host = normalize_hostname(host)
	return host == "localhost" || (local_hostname != "" && host == normalize_hostname(local_hostname))
}
