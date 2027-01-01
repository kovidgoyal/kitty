// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package config

import (
	"fmt"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

var _ = fmt.Print

// Parse records of the form key<field_sep>value, separated by record_sep. A
// record_sep of a single space means any run of whitespace, like str.split() in
// the python parsers of the same options.
func ParseStrDict(val, record_sep, field_sep string) (map[string]string, error) {
	ans := make(map[string]string)
	records := strings.SplitSeq(val, record_sep)
	if record_sep == " " {
		records = strings.FieldsSeq(val)
	}
	for record := range records {
		key, val, found := strings.Cut(record, field_sep)
		if found {
			ans[key] = val
		}
	}
	return ans, nil
}

func PositiveFloat(val string) (ans float64, err error) {
	ans, err = strconv.ParseFloat(val, 64)
	if err == nil {
		ans = max(0, ans)
	}
	return
}

func UnitFloat(val string) (ans float64, err error) {
	ans, err = strconv.ParseFloat(val, 64)
	if err == nil {
		ans = max(0, min(ans, 1))
	}
	return
}

func StringLiteral(val string) (string, error) {
	ans := strings.Builder{}
	ans.Grow(len(val))
	var buf [8]rune
	bufcount := 0
	buflimit := 0
	var prefix rune
	type State int
	const (
		normal State = iota
		backslash
		octal
		hex
	)
	var state State
	decode := func(base int) {
		text := string(buf[:bufcount])
		if num, err := strconv.ParseUint(text, base, 32); err == nil && num <= utf8.MaxRune {
			ans.WriteRune(rune(num))
		}
		state = normal
		bufcount = 0
		buflimit = 0
		prefix = 0
	}

	write_invalid_buf := func() {
		ans.WriteByte('\\')
		ans.WriteRune(prefix)
		for _, r := range buf[:bufcount] {
			ans.WriteRune(r)
		}
		state = normal
		bufcount = 0
		buflimit = 0
		prefix = 0
	}

	var dispatch_ch_recurse func(rune)

	dispatch_ch := func(ch rune) {
		switch state {
		case normal:
			switch ch {
			case '\\':
				state = backslash
			default:
				ans.WriteRune(ch)
			}
		case octal:
			switch ch {
			case '0', '1', '2', '3', '4', '5', '6', '7':
				if bufcount >= buflimit {
					decode(8)
					dispatch_ch_recurse(ch)
				} else {
					buf[bufcount] = ch
					bufcount++
				}
			default:
				decode(8)
				dispatch_ch_recurse(ch)
			}
		case hex:
			switch ch {
			case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'a', 'A', 'b', 'B', 'c', 'C', 'd', 'D', 'e', 'E', 'f', 'F':
				buf[bufcount] = ch
				bufcount++
				if bufcount >= buflimit {
					decode(16)
				}
			default:
				write_invalid_buf()
				dispatch_ch_recurse(ch)
			}
		case backslash:
			switch ch {
			case '\n':
				state = normal
			case '\\':
				ans.WriteRune('\\')
				state = normal
			case '\'', '"':
				ans.WriteRune(ch)
				state = normal
			case 'a':
				ans.WriteRune('\a')
				state = normal
			case 'b':
				ans.WriteRune('\b')
				state = normal
			case 'f':
				ans.WriteRune('\f')
				state = normal
			case 'n':
				ans.WriteRune('\n')
				state = normal
			case 'r':
				ans.WriteRune('\r')
				state = normal
			case 't':
				ans.WriteRune('\t')
				state = normal
			case 'v':
				ans.WriteRune('\v')
				state = normal
			case '0', '1', '2', '3', '4', '5', '6', '7':
				buf[0] = ch
				bufcount = 1
				buflimit = 3
				state = octal
			case 'x':
				bufcount = 0
				buflimit = 2
				state = hex
				prefix = ch
			case 'u':
				bufcount = 0
				buflimit = 4
				state = hex
				prefix = ch
			case 'U':
				bufcount = 0
				buflimit = 8
				state = hex
				prefix = ch
			default:
				ans.WriteByte('\\')
				ans.WriteRune(ch)
				state = normal
			}
		}
	}
	dispatch_ch_recurse = dispatch_ch
	for _, ch := range val {
		dispatch_ch(ch)
	}
	switch state {
	case octal:
		decode(8)
	case hex:
		write_invalid_buf()
	case backslash:
		ans.WriteRune('\\')
	}
	return ans.String(), nil
}

var ModMap = sync.OnceValue(func() map[string]string {
	return map[string]string{
		"shift":     "shift",
		"⇧":         "shift",
		"alt":       "alt",
		"option":    "alt",
		"opt":       "alt",
		"⌥":         "alt",
		"super":     "super",
		"command":   "super",
		"cmd":       "super",
		"⌘":         "super",
		"control":   "ctrl",
		"ctrl":      "ctrl",
		"⌃":         "ctrl",
		"hyper":     "hyper",
		"meta":      "meta",
		"num_lock":  "num_lock",
		"caps_lock": "caps_lock",
	}
})

var ShortcutSpecPat = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`([^+])>`)
})

func NormalizeShortcut(spec string) string {
	parts := strings.Split(strings.ToLower(spec), "+")
	key := parts[len(parts)-1]
	if len(parts) == 1 {
		return key
	}
	mods := parts[:len(parts)-1]
	mmap := ModMap()
	mods = utils.Map(func(x string) string {
		ans := mmap[x]
		if ans == "" {
			ans = x
		}
		return ans
	}, mods)
	slices.Sort(mods)
	return strings.Join(mods, "+") + "+" + key
}

func NormalizeShortcuts(spec string) []string {
	if strings.HasSuffix(spec, "+") {
		spec = spec[:len(spec)-1] + "plus"
	}
	spec = strings.ReplaceAll(spec, "++", "+plus")
	spec = ShortcutSpecPat().ReplaceAllString(spec, "$1\x00")
	return utils.Map(NormalizeShortcut, strings.Split(spec, "\x00"))
}

type KeyAction struct {
	Normalized_keys []string
	Name            string
	Args            string
	AllowFallback   string
	// The keyboard mode the shortcut is of, as in map --mode, empty for the
	// default one
	Mode string
}

func (self *KeyAction) String() string {
	return fmt.Sprintf("map %#v %#v %#v\n", strings.Join(self.Normalized_keys, ">"), self.Name, self.Args)
}

func validateAllowFallback(value string) error {
	if value == "" || value == "none" {
		return nil
	}
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part != "shifted" && part != "ascii" {
			return fmt.Errorf("Invalid allow-fallback value %#v, allowed values: shifted, ascii, none", part)
		}
	}
	return nil
}

func ParseMap(val string) (*KeyAction, error) {
	allow_fallback := "shifted"
	mode := ""
	for strings.HasPrefix(val, "--") {
		flag, rest := cut_word(val)
		if rest == "" {
			return nil, fmt.Errorf("No key specified after flag %s", flag)
		}
		// --flag=value or --flag value
		name, value, has_value := strings.Cut(flag, "=")
		if !has_value {
			value, rest = cut_word(rest)
			if rest == "" {
				return nil, fmt.Errorf("No key specified after %s %s", flag, value)
			}
		}
		switch strings.ReplaceAll(name[2:], "-", "_") {
		case "allow_fallback":
			if err := validateAllowFallback(value); err != nil {
				return nil, err
			}
			allow_fallback = utils.IfElse(value == "none", "", value)
		case "mode":
			mode = value
		default:
			return nil, fmt.Errorf("Unknown map option: %s", flag)
		}
		val = rest
	}
	spec, action := cut_word(val)
	if action == "" {
		return nil, fmt.Errorf("No action specified for shortcut %s", val)
	}
	action_name, action_args := cut_word(action)
	return &KeyAction{Name: action_name, Args: action_args, Normalized_keys: NormalizeShortcuts(spec), AllowFallback: allow_fallback, Mode: mode}, nil
}

type partialMatch struct {
	action   *KeyAction
	priority int
	// Whether the last key pressed matched only as the duplicate of a key on the numeric keypad
	keypad_equivalent bool
}

// A shortcut that matches the pressed key itself, even if only the start of it,
// wins over shortcuts for the key that a keypad key duplicates. Otherwise a
// shortcut for enter would prevent typing a sequence that starts with kp_enter.
func prefer_non_keypad_matches(matches []partialMatch) []partialMatch {
	if slices.ContainsFunc(matches, func(pm partialMatch) bool { return !pm.keypad_equivalent }) {
		return slices.DeleteFunc(matches, func(pm partialMatch) bool { return pm.keypad_equivalent })
	}
	return matches
}

type ShortcutTracker struct {
	partial_matches      []partialMatch
	partial_num_consumed int
}

func (self *ShortcutTracker) Match(ev *loop.KeyEvent, all_actions []*KeyAction) *KeyAction {
	if self.partial_num_consumed > 0 {
		ev.Handled = true
		new_matches := self.partial_matches[:0]
		for _, pm := range self.partial_matches {
			if self.partial_num_consumed >= len(pm.action.Normalized_keys) {
				continue
			}
			p := ev.MatchesPressOrRepeatPriorityWithFallback(pm.action.Normalized_keys[self.partial_num_consumed], pm.action.AllowFallback)
			if p >= 0 {
				if p > pm.priority {
					pm.priority = p
				}
				pm.keypad_equivalent = p == loop.KeypadMatchPriority
				new_matches = append(new_matches, pm)
			}
		}
		self.partial_matches = prefer_non_keypad_matches(new_matches)
		if len(self.partial_matches) == 0 {
			self.partial_num_consumed = 0
			return nil
		}
	} else {
		new_matches := self.partial_matches[:0]
		for _, ac := range all_actions {
			p := ev.MatchesPressOrRepeatPriorityWithFallback(ac.Normalized_keys[0], ac.AllowFallback)
			if p >= 0 {
				new_matches = append(new_matches, partialMatch{action: ac, priority: p, keypad_equivalent: p == loop.KeypadMatchPriority})
			}
		}
		self.partial_matches = prefer_non_keypad_matches(new_matches)
		if len(self.partial_matches) == 0 {
			return nil
		}
		ev.Handled = true
	}
	self.partial_num_consumed++
	var best *partialMatch
	for i := range self.partial_matches {
		pm := &self.partial_matches[i]
		if self.partial_num_consumed >= len(pm.action.Normalized_keys) {
			if best == nil || pm.priority < best.priority {
				best = pm
			}
		}
	}
	if best != nil {
		self.partial_num_consumed = 0
		self.partial_matches = nil
		return best.action
	}
	return nil
}

// Whether the first keys of a shortcut of more than one key were pressed
func (self *ShortcutTracker) InSequence() bool { return self.partial_num_consumed > 0 }

// Forget the keys of a sequence pressed so far, if any
func (self *ShortcutTracker) Reset() {
	self.partial_num_consumed, self.partial_matches = 0, nil
}

// The actions of the keys, without those mapped again later, in the order of
// the definitions, a key mapped again keeps the place of its first
// definition, so that the defaults stay in the order of the docs. The keys of
// each mode are mapped separately. Keys mapped to no_op are removed.
func ResolveShortcuts(actions []*KeyAction) []*KeyAction {
	seen := make(map[string]int, len(actions))
	ans := make([]*KeyAction, 0, len(actions))
	for _, ac := range actions {
		key := ac.Mode + "\x00" + strings.Join(ac.Normalized_keys, "\x00")
		if idx, found := seen[key]; found {
			ans[idx] = ac
		} else {
			seen[key] = len(ans)
			ans = append(ans, ac)
		}
	}
	return slices.DeleteFunc(ans, func(ac *KeyAction) bool { return ac.Name == "no_op" || ac.Name == "no-op" })
}

// IsCopyOnSelectToClipboard returns true if val, the value of copy_on_select
// in kitty.conf, means that selected text is also copied to the clipboard, as
// in kitty. The private buffers of kitty, that copy_on_select can be set to,
// cannot be copied to by a kitten.
func IsCopyOnSelectToClipboard(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	// the boolean values are for backwards compatibility, as in kitty
	case "clipboard", "y", "yes", "true":
		return true
	}
	return false
}
