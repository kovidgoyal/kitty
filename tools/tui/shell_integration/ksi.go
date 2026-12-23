// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package shell_integration

import (
	"strings"

	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/tools/utils"
)

// EffectiveKSIEnvVar returns the value of KITTY_SHELL_INTEGRATION for the
// shell_integration setting x. An empty return value means shell integration
// is disabled. fallback is called only when x is empty or has unknown words.
func EffectiveKSIEnvVar(x string, fallback func() string) string {
	parts := strings.Fields(strings.ToLower(x))
	current := utils.NewSetWithItems(parts...)
	if current.Has("disabled") {
		return ""
	}
	allowed := utils.NewSetWithItems(kitty.AllowedShellIntegrationValues...)
	if len(parts) == 0 || !current.IsSubsetOf(allowed) {
		return fallback()
	}
	return strings.Join(parts, " ")
}
