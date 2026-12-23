package themes

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/tools/themes"
)

func TestLimitLengthsOfSearchMatches(t *testing.T) {
	prefix := strings.Repeat("a", 30)
	highlighted := func(ch string) string { return themes.MARK_BEFORE + ch + themes.MARK_AFTER }
	text := prefix + highlighted("x") + highlighted("y") + highlighted("z")
	if diff := cmp.Diff(prefix+highlighted("x")+"…", limit_lengths(text)); diff != "" {
		t.Fatalf("Unexpected truncation:\n%s", diff)
	}
}
