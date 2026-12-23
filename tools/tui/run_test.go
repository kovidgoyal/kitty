package tui

import (
	"testing"
)

func TestTUIEffectiveKSIEnvVar(t *testing.T) {
	for x, expected := range map[string]string{
		"enabled":               "enabled",
		"enabled\tno-cursor":    "enabled no-cursor",
		"no-rc  No-Cursor":      "no-rc no-cursor",
		" no-title\t\tno-sudo ": "no-title no-sudo",
		"disabled":              "",
		"no-rc\tdisabled":       "",
	} {
		if got := get_effective_ksi_env_var(x); got != expected {
			t.Errorf("shell_integration %#v: got %#v, expected %#v", x, got, expected)
		}
	}
}
