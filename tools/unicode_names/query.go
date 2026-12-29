// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package unicode_names

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kovidgoyal/kitty/tools/utils"
)

//go:embed data_generated.bin
var unicode_name_data string
var _ = fmt.Print

// The codepoints that have names, in ascending order
var codepoints []rune

// One line per codepoint, see generate_unicode_names() in gen/go_code.py
var lines string

// line_starts[i] is the offset in lines of the line for codepoints[i], the last one is the length of lines
var line_starts []uint32

var parse_once sync.Once

func parse_data() {
	raw := utils.ReadCompressedEmbeddedData(unicode_name_data)
	num := int(binary.LittleEndian.Uint32(raw))
	raw = raw[4:]
	codepoints = make([]rune, num)
	for i := range codepoints {
		codepoints[i] = rune(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	lines = utils.UnsafeBytesToString(raw[4*num:])
	line_starts = make([]uint32, num+1)
	for i := range num {
		pos := line_starts[i]
		line_starts[i+1] = pos + uint32(strings.IndexByte(lines[pos:], '\n')+1)
	}
}

func Initialize() {
	parse_once.Do(parse_data)
}

func line(idx int) string { return lines[line_starts[idx]:line_starts[idx+1]] }

func NameForCodePoint(cp rune) string {
	Initialize()
	idx, found := slices.BinarySearch(codepoints, cp)
	if !found {
		return ""
	}
	name := line(idx)[1:]
	return name[:strings.IndexAny(name, "\t\n")]
}

// The offset in text of the first word that starts with the prefix. Words with
// only a single letter are ignored.
func index_of_word(text, space_and_prefix string) int {
	for pos := 0; ; {
		idx := strings.Index(text[pos:], space_and_prefix)
		if idx < 0 {
			return -1
		}
		pos += idx + 1
		if text[pos] > ' ' && text[pos+1] > ' ' {
			return pos
		}
	}
}

func CodePointsForQuery(query string) (ans []rune) {
	Initialize()
	ans = []rune{}
	if strings.ContainsAny(query, "\t\n") {
		return
	}
	prefixes := strings.Split(strings.ToLower(query), " ")
	for i := range prefixes {
		prefixes[i] = " " + prefixes[i]
	}
	// Search for the longest prefix first as it likely has the fewest matches
	slices.SortStableFunc(prefixes, func(a, b string) int { return len(b) - len(a) })
	first, rest := prefixes[0], prefixes[1:]
	for idx := 0; idx < len(codepoints); idx++ {
		start := int(line_starts[idx])
		pos := index_of_word(lines[start:], first)
		if pos < 0 {
			break
		}
		num, _ := slices.BinarySearch(line_starts[idx:], uint32(start+pos+1)) // lines that start at or before the match
		idx += num - 1
		if cp := codepoints[idx]; cp > 32 && (cp < 127 || cp > 159) && !slices.ContainsFunc(rest, func(p string) bool { return index_of_word(line(idx), p) < 0 }) {
			ans = append(ans, cp)
		}
	}
	return
}

func Develop() {
	start := time.Now()
	Initialize()
	fmt.Println("Parsing unicode name data took:", time.Since(start))
	start = time.Now()
	num := CodePointsForQuery("arr")
	fmt.Println("Querying arr took:", time.Since(start), "and found:", len(num))
	start = time.Now()
	num = CodePointsForQuery("arr right")
	fmt.Println("Querying arr right took:", time.Since(start), "and found:", len(num))
}
