// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package shell_integration

import (
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty"
)

// EffectiveKSIEnvVar returns the value of KITTY_SHELL_INTEGRATION for the
// shell_integration setting x. An empty return value means shell integration
// is disabled. Unknown words are dropped, as kitty does. fallback, which returns
// the value from kitty.conf, is called only when x has no known words. If that
// value has only unknown words, the default is used.
func EffectiveKSIEnvVar(x string, fallback func() string) string {
	words, _ := ksi_words(x)
	if len(words) == 0 {
		var unknown []string
		words, unknown = ksi_words(fallback())
		if len(words) == 0 && len(unknown) > 0 {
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
