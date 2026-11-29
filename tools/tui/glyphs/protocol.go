// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

var _ = fmt.Print

// The codepoints that can be registered with the glyph protocol
const (
	FirstCodepoint rune = 0x100000
	LastCodepoint  rune = 0x1003ff
)

const prefix = "25a1;"

// SupportQuery is the escape code to query for support of the glyph
// protocol, the reply is an APC escape code, see ParseSupportReply()
const SupportQuery = "\x1b_25a1;s\x1b\\"

// ParseSupportReply returns whether the payload of an APC escape code is a
// reply to SupportQuery and if so, whether the vg format is supported
func ParseSupportReply(payload []byte) (is_reply, vg_supported bool) {
	rest, found := strings.CutPrefix(string(payload), prefix+"s")
	if !found || (rest != "" && rest[0] != ';') {
		return false, false
	}
	for field := range strings.SplitSeq(rest, ";") {
		if formats, found := strings.CutPrefix(field, "fmt="); found {
			return true, slices.Contains(strings.Split(formats, ","), "vg")
		}
	}
	return true, false
}

// Reply is a reply to a register or clear command
type Reply struct {
	Verb      byte
	Codepoint rune
	OK        bool
	// The reason for failure
	Reason string
}

// ParseReply parses the payload of an APC escape code that is a reply to a
// register or clear command
func ParseReply(payload []byte) (ans Reply, ok bool) {
	rest, found := strings.CutPrefix(string(payload), prefix)
	if !found || len(rest) < 1 || (rest[0] != 'r' && rest[0] != 'c') || (len(rest) > 1 && rest[1] != ';') {
		return ans, false
	}
	ans.Verb = rest[0]
	for field := range strings.SplitSeq(rest[1:], ";") {
		key, val, _ := strings.Cut(field, "=")
		switch key {
		case "cp":
			if cp, err := strconv.ParseUint(val, 16, 32); err == nil && cp <= math.MaxInt32 {
				ans.Codepoint = rune(cp)
			}
		case "status":
			ans.OK = val == "0"
		case "reason":
			ans.Reason = val
		}
	}
	return ans, true
}

// ClearCommand returns the escape code to clear the registration of the
// specified codepoint, without a reply
func ClearCommand(cp rune) string {
	return fmt.Sprintf("\x1b_25a1;c;cp=%x;reply=0\x1b\\", cp)
}
