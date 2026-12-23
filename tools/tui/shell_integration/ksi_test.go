// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package shell_integration

import (
	"testing"
)

func TestEffectiveKSIEnvVar(t *testing.T) {
	const fallback = "no-title"
	for x, expected := range map[string]string{
		"enabled":               "enabled",
		"enabled\tno-cursor":    "enabled no-cursor",
		"no-rc  No-Cursor":      "no-rc no-cursor",
		" no-title\t\tno-sudo ": "no-title no-sudo",
		"disabled":              "",
		"no-rc\tdisabled":       "",
		"":                      fallback,
		" \t ":                  fallback,
		"no-rc unknown":         fallback,
	} {
		if got := EffectiveKSIEnvVar(x, func() string { return fallback }); got != expected {
			t.Errorf("shell_integration %#v: got %#v, expected %#v", x, got, expected)
		}
	}
}
