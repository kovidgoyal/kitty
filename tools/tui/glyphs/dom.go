// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
)

var _ = fmt.Print

const svg_namespace = "http://www.w3.org/2000/svg"
const xlink_namespace = "http://www.w3.org/1999/xlink"

// node is an element of an SVG document. Elements not in the SVG namespace
// are discarded along with their children, as they are not rendered.
type node struct {
	tag      string
	attrs    map[string]string
	children []*node
	parent   *node
	// The character data directly inside this element
	text strings.Builder
	// The values of properties after the cascade, before inheritance
	specified map[string]string
}

func (n *node) attr(name string) (string, bool) {
	v, ok := n.attrs[name]
	return v, ok
}

func (n *node) href() string {
	if v, ok := n.attrs["href"]; ok {
		return v
	}
	return n.attrs["xlink:href"]
}

func (n *node) classes() []string { return strings.Fields(n.attrs["class"]) }

// has_text returns true if this element or its descendants contain non
// whitespace text
func (n *node) has_text() bool {
	if strings.TrimSpace(n.text.String()) != "" {
		return true
	}
	return slices.ContainsFunc(n.children, (*node).has_text)
}

var entity_pat = sync_once_regexp(`<!ENTITY\s+([^\s%]+)\s+(?:"([^"]*)"|'([^']*)')\s*>`)

func sync_once_regexp(pat string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(pat) })
}

func charset_reader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "iso-8859-1", "latin1", "latin-1", "iso8859-1":
		data, err := io.ReadAll(input)
		if err != nil {
			return nil, err
		}
		var b bytes.Buffer
		for _, c := range data {
			b.WriteRune(rune(c))
		}
		return &b, nil
	}
	return nil, unsupported("XML charset: %s", charset)
}

// parse_xml parses an SVG document returning the root svg element
func parse_xml(data []byte) (root *node, err error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = charset_reader
	d.Entity = map[string]string{}
	var stack []*node
	// The depth of elements not in the SVG namespace, which are skipped
	foreign_depth := 0
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("invalid XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.Directive:
			// Entities defined in the internal subset of the DOCTYPE, as
			// used by Adobe Illustrator
			for _, m := range entity_pat().FindAllStringSubmatch(string(t), -1) {
				d.Entity[m[1]] = m[2] + m[3]
			}
		case xml.StartElement:
			if foreign_depth > 0 || (t.Name.Space != svg_namespace && t.Name.Space != "") {
				foreign_depth++
				if len(stack) == 0 {
					return nil, fmt.Errorf("the root element is not an SVG element")
				}
				continue
			}
			n := &node{tag: t.Name.Local, attrs: make(map[string]string, len(t.Attr))}
			for _, a := range t.Attr {
				switch a.Name.Space {
				case "":
					n.attrs[a.Name.Local] = a.Value
				case xlink_namespace:
					n.attrs["xlink:"+a.Name.Local] = a.Value
				}
			}
			if len(stack) > 0 {
				n.parent = stack[len(stack)-1]
				n.parent.children = append(n.parent.children, n)
			} else if root != nil {
				return nil, fmt.Errorf("multiple root elements")
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if foreign_depth > 0 {
				foreign_depth--
			} else if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if foreign_depth == 0 && len(stack) > 0 {
				stack[len(stack)-1].text.Write(t)
			}
		}
	}
	if root == nil || root.tag != "svg" {
		return nil, fmt.Errorf("not an SVG document")
	}
	return root, nil
}

// CSS {{{

// The properties that can be specified as presentation attributes
var presentation_attributes = map[string]bool{
	"fill": true, "fill-opacity": true, "fill-rule": true,
	"stroke": true, "stroke-width": true, "stroke-opacity": true, "stroke-linecap": true, "stroke-linejoin": true,
	"stroke-miterlimit": true, "stroke-dasharray": true, "stroke-dashoffset": true,
	"opacity": true, "color": true, "display": true, "visibility": true,
	"clip-path": true, "clip-rule": true, "mask": true, "filter": true,
	"marker-start": true, "marker-mid": true, "marker-end": true,
	"stop-color": true, "stop-opacity": true, "paint-order": true, "vector-effect": true,
	"mix-blend-mode": true, "solid-color": true, "solid-opacity": true,
}

type compound_selector struct {
	tag     string
	id      string
	classes []string
}

func (s compound_selector) matches(n *node) bool {
	if s.tag != "" && s.tag != "*" && s.tag != n.tag {
		return false
	}
	if s.id != "" && n.attrs["id"] != s.id {
		return false
	}
	if len(s.classes) > 0 {
		have := n.classes()
		for _, c := range s.classes {
			if !slices.Contains(have, c) {
				return false
			}
		}
	}
	return true
}

// selector is a sequence of compound selectors and the combinators between
// them, ' ' for descendant and '>' for child
type selector struct {
	parts       []compound_selector
	combinators []byte
	specificity [3]int
}

func (s *selector) matches_at(n *node, idx int) bool {
	if !s.parts[idx].matches(n) {
		return false
	}
	if idx == 0 {
		return true
	}
	switch s.combinators[idx-1] {
	case '>':
		return n.parent != nil && s.matches_at(n.parent, idx-1)
	default:
		for a := n.parent; a != nil; a = a.parent {
			if s.matches_at(a, idx-1) {
				return true
			}
		}
	}
	return false
}

func (s *selector) matches(n *node) bool { return s.matches_at(n, len(s.parts)-1) }

var simple_selector_pat = sync_once_regexp(`^([a-zA-Z][-a-zA-Z0-9_]*|\*)?((?:[#.][-a-zA-Z0-9_]+)*)$`)
var simple_selector_part_pat = sync_once_regexp(`[#.][-a-zA-Z0-9_]+`)

func parse_compound_selector(s string) (ans compound_selector, ok bool) {
	m := simple_selector_pat().FindStringSubmatch(s)
	if m == nil || s == "" {
		return
	}
	ans.tag = m[1]
	for _, part := range simple_selector_part_pat().FindAllString(m[2], -1) {
		if part[0] == '#' {
			if ans.id != "" {
				return ans, false
			}
			ans.id = part[1:]
		} else {
			ans.classes = append(ans.classes, part[1:])
		}
	}
	return ans, true
}

func parse_selector(s string) (ans selector, err error) {
	s = strings.ReplaceAll(s, ">", " > ")
	expect_compound := true
	for _, tok := range strings.Fields(s) {
		if tok == ">" {
			if expect_compound {
				return ans, unsupported("CSS selector: %s", s)
			}
			ans.combinators = append(ans.combinators, '>')
			expect_compound = true
			continue
		}
		if !expect_compound {
			ans.combinators = append(ans.combinators, ' ')
		}
		cs, ok := parse_compound_selector(tok)
		if !ok {
			return ans, unsupported("CSS selector: %s", s)
		}
		ans.parts = append(ans.parts, cs)
		if cs.id != "" {
			ans.specificity[0]++
		}
		ans.specificity[1] += len(cs.classes)
		if cs.tag != "" && cs.tag != "*" {
			ans.specificity[2]++
		}
		expect_compound = false
	}
	if len(ans.parts) == 0 || expect_compound {
		return ans, unsupported("CSS selector: %s", s)
	}
	return
}

type declaration struct {
	name, value string
	important   bool
}

func parse_declarations(s string) (ans []declaration) {
	for decl := range strings.SplitSeq(s, ";") {
		name, value, found := strings.Cut(decl, ":")
		if !found {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		value = strings.TrimSpace(value)
		important := false
		if idx := strings.Index(value, "!"); idx > -1 && strings.EqualFold(strings.TrimSpace(value[idx+1:]), "important") {
			important = true
			value = strings.TrimSpace(value[:idx])
		}
		if name != "" {
			ans = append(ans, declaration{name, value, important})
		}
	}
	return
}

type css_rule struct {
	sel   selector
	decls []declaration
	order int
}

var css_comment_pat = sync_once_regexp(`(?s)/\*.*?\*/`)

func parse_stylesheet(css string, order_base int) (ans []css_rule, err error) {
	css = css_comment_pat().ReplaceAllString(css, " ")
	css = strings.NewReplacer("<!--", " ", "-->", " ").Replace(css)
	for {
		css = strings.TrimSpace(css)
		if css == "" {
			return
		}
		if css[0] == '@' {
			return nil, unsupported("CSS at-rule in stylesheet")
		}
		open := strings.IndexByte(css, '{')
		if open < 0 {
			return nil, fmt.Errorf("invalid stylesheet")
		}
		end := strings.IndexByte(css, '}')
		if end < open {
			return nil, fmt.Errorf("invalid stylesheet")
		}
		decls := parse_declarations(css[open+1 : end])
		for sel := range strings.SplitSeq(css[:open], ",") {
			s, err := parse_selector(sel)
			if err != nil {
				return nil, err
			}
			ans = append(ans, css_rule{sel: s, decls: decls, order: order_base + len(ans)})
		}
		css = css[end+1:]
	}
}

func (n *node) walk(f func(*node)) {
	f(n)
	for _, c := range n.children {
		c.walk(f)
	}
}

// cascade computes the specified values of properties for every element
func cascade(root *node) error {
	var rules []css_rule
	var err error
	root.walk(func(n *node) {
		if err == nil && n.tag == "style" {
			if t, ok := n.attrs["type"]; ok && t != "" && !strings.EqualFold(t, "text/css") {
				return
			}
			var r []css_rule
			if r, err = parse_stylesheet(n.text.String(), len(rules)); err == nil {
				rules = append(rules, r...)
			}
		}
	})
	if err != nil {
		return err
	}
	// Rules in increasing order of precedence
	slices.SortStableFunc(rules, func(a, b css_rule) int {
		for i := range 3 {
			if a.sel.specificity[i] != b.sel.specificity[i] {
				return a.sel.specificity[i] - b.sel.specificity[i]
			}
		}
		return a.order - b.order
	})
	root.walk(func(n *node) {
		n.specified = map[string]string{}
		for name, val := range n.attrs {
			if presentation_attributes[name] {
				n.specified[name] = strings.TrimSpace(val)
			}
		}
		var important []declaration
		apply := func(decls []declaration) {
			for _, d := range decls {
				if d.important {
					important = append(important, d)
				} else {
					n.specified[d.name] = d.value
				}
			}
		}
		for _, r := range rules {
			if r.sel.matches(n) {
				apply(r.decls)
			}
		}
		if s, ok := n.attrs["style"]; ok {
			apply(parse_declarations(s))
		}
		for _, d := range important {
			n.specified[d.name] = d.value
		}
	})
	return nil
}

// }}}
