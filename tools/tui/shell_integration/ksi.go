// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package shell_integration

import (
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty"
)

// EffectiveKSIEnvVar returns the value of KITTY_SHELL_INTEGRATION for the
// shell_integration setting x. An empty return value means shell integration
// is disabled. fallback, which returns the value from kitty.conf, is called
// only when x is empty or has unknown words. Its value is treated as kitty
// treats it: unknown words are dropped and the default is used if none remain.
func EffectiveKSIEnvVar(x string, fallback func() string) string {
	words, unknown := ksi_words(x)
	if !slices.Contains(words, "disabled") && (len(words) == 0 || len(unknown) > 0) {
		var ignored []string
		words, ignored = ksi_words(fallback())
		if len(words) == 0 && len(ignored) > 0 {
			return kitty.KittyConfigDefaults.Shell_integration
		}
	}
	if slices.Contains(words, "disabled") {
		return ""
	}
	return strings.Join(words, " ")
}

// ksi_words splits a shell_integration value into its known and unknown words
func ksi_words(x string) (known, unknown []string) {
	for _, word := range strings.Fields(strings.ToLower(x)) {
		if slices.Contains(kitty.AllowedShellIntegrationValues, word) {
			known = append(known, word)
		} else {
			unknown = append(unknown, word)
		}
	}
	return
}
