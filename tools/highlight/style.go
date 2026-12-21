// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package highlight

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
)

type trilean uint8

const (
	pass trilean = iota
	yes
	no
)

// The style of a token, with the semantics of pygments styles, see
// https://pygments.org/docs/styles/#style-rules
type StyleEntry struct {
	// The foreground color as 0xRRGGBB, only when HasColor is true
	Color                   uint32
	HasColor                bool
	bold, italic, underline trilean
	no_inherit              bool
}

func (s StyleEntry) Bold() bool      { return s.bold == yes }
func (s StyleEntry) Italic() bool    { return s.italic == yes }
func (s StyleEntry) Underline() bool { return s.underline == yes }

// Parse a pygments style entry, such as "bold #008000", backgrounds and
// borders are ignored
func ParseStyleEntry(spec string) (ans StyleEntry, err error) {
	for part := range strings.FieldsSeq(spec) {
		switch part {
		case "bold":
			ans.bold = yes
		case "nobold":
			ans.bold = no
		case "italic":
			ans.italic = yes
		case "noitalic":
			ans.italic = no
		case "underline":
			ans.underline = yes
		case "nounderline":
			ans.underline = no
		case "inherit":
			ans.no_inherit = false
		case "noinherit":
			ans.no_inherit = true
		default:
			switch {
			case strings.HasPrefix(part, "bg:"), strings.HasPrefix(part, "border:"):
			case strings.HasPrefix(part, "#"):
				if ans.Color, err = parse_color(part[1:]); err != nil {
					return ans, fmt.Errorf("invalid color %#v in the style entry %#v: %w", part, spec, err)
				}
				ans.HasColor = true
			default:
				return ans, fmt.Errorf("unknown part %#v in the style entry %#v", part, spec)
			}
		}
	}
	return
}

func parse_color(hex string) (uint32, error) {
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		return 0, fmt.Errorf("a color must have 3 or 6 hex digits")
	}
	n, err := strconv.ParseUint(hex, 16, 32)
	return uint32(n), err
}

// Fill in the attributes not set in s from those of its ancestors, nearest
// first, stopping at an entry with noinherit
func (s StyleEntry) inherit(ancestors ...StyleEntry) StyleEntry {
	for _, a := range ancestors {
		if s.no_inherit {
			break
		}
		if !s.HasColor {
			s.Color, s.HasColor = a.Color, a.HasColor
		}
		if s.bold == pass {
			s.bold = a.bold
		}
		if s.italic == pass {
			s.italic = a.italic
		}
		if s.underline == pass {
			s.underline = a.underline
		}
	}
	return s
}

type style_spec_entry struct {
	tt   TokenType
	spec string
}

type style_spec struct {
	name    string
	entries []style_spec_entry
}

type Style struct {
	Name     string
	entries  map[TokenType]StyleEntry
	resolved sync.Map
}

func new_style(spec *style_spec) (*Style, error) {
	ans := &Style{Name: spec.name, entries: make(map[TokenType]StyleEntry, len(spec.entries))}
	for _, e := range spec.entries {
		entry, err := ParseStyleEntry(e.spec)
		if err != nil {
			return nil, fmt.Errorf("invalid entry in the style %s: %w", spec.name, err)
		}
		ans.entries[e.tt] = entry
	}
	return ans, nil
}

// The style of tokens of the type t, inheriting from its sub-category,
// category, Text and Background, in that order
func (s *Style) Get(t TokenType) StyleEntry {
	if ans, ok := s.resolved.Load(t); ok {
		return ans.(StyleEntry)
	}
	e := s.entries
	ans := e[t].inherit(e[t.SubCategory()], e[t.Category()], e[Text], e[Background])
	s.resolved.Store(t, ans)
	return ans
}

var style_cache = struct {
	sync.Mutex
	styles map[string]*Style
}{styles: make(map[string]*Style)}

// The builtin style of the name, case insensitive, or nil if there is none
func GetStyle(name string) (*Style, error) {
	name = strings.ToLower(name)
	style_cache.Lock()
	defer style_cache.Unlock()
	if s, found := style_cache.styles[name]; found {
		return s, nil
	}
	for i := range builtin_styles {
		if builtin_styles[i].name == name {
			s, err := new_style(&builtin_styles[i])
			if err != nil {
				return nil, err
			}
			style_cache.styles[name] = s
			return s, nil
		}
	}
	return nil, nil
}

// The names of all the builtin styles
func StyleNames() []string {
	ans := make([]string, len(builtin_styles))
	for i := range builtin_styles {
		ans[i] = builtin_styles[i].name
	}
	return ans
}
