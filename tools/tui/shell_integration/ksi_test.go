// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package shell_integration

import (
	"testing"

	"github.com/kovidgoyal/kitty"
)

func TestEffectiveKSIEnvVar(t *testing.T) {
	check := func(x, fallback, expected string) {
		t.Helper()
		if got := EffectiveKSIEnvVar(x, func() string { return fallback }); got != expected {
			t.Errorf("shell_integration %#v with fallback %#v: got %#v, expected %#v", x, fallback, got, expected)
		}
	}
	for x, expected := range map[string]string{
		"enabled":               "enabled",
		"enabled\tno-cursor":    "enabled no-cursor",
		"no-rc  No-Cursor":      "no-rc no-cursor",
		" no-title\t\tno-sudo ": "no-title no-sudo",
		"disabled":              "",
		"no-rc\tdisabled":       "",
		"unknown disabled":      "",
		"No-RC\tunknown":        "no-rc",
		"unknown":               "no-title",
	} {
		check(x, "no-title", expected)
	}
	for fallback, expected := range map[string]string{
		"No-RC\t no-cursor": "no-rc no-cursor",
		"no-rc\tunknown":    "no-rc",
		"disabled":          "",
		"unknown\tDisabled": "",
		"unknown":           kitty.KittyConfigDefaults.Shell_integration,
		"":                  "",
	} {
		for _, x := range []string{"", " \t ", "unknown  other"} {
			check(x, fallback, expected)
		}
	}
}
