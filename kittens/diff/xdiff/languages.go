// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package xdiff

import "strings"

// git only uses the patterns of a language when told to by .gitattributes, so
// choose them by file extension. .m is not listed as it is used by both
// Objective-C and MATLAB.
var extension_drivers = map[string]string{
	"ada": "ada", "adb": "ada", "ads": "ada",
	"sh": "bash", "bash": "bash", "zsh": "bash",
	"bib": "bibtex",
	"c":   "cpp", "h": "cpp", "cc": "cpp", "cpp": "cpp", "cxx": "cpp", "c++": "cpp", "hh": "cpp", "hpp": "cpp", "hxx": "cpp",
	"cs":  "csharp",
	"css": "css", "scss": "css",
	"dts": "dts", "dtsi": "dts",
	"ex": "elixir", "exs": "elixir",
	"f": "fortran", "f90": "fortran", "f95": "fortran", "f03": "fortran", "for": "fortran",
	"go":   "golang",
	"htm":  "html",
	"cfg":  "ini",
	"toml": "ini",
	"kt":   "kotlin", "kts": "kotlin",
	"md":  "markdown",
	"mm":  "objc",
	"pas": "pascal",
	"pl":  "perl", "pm": "perl",
	"py": "python", "pyi": "python", "pyw": "python",
	"rb":  "ruby",
	"rs":  "rust",
	"scm": "scheme", "ss": "scheme", "rkt": "scheme", "el": "scheme", "lisp": "scheme",
	"sty": "tex",
}

// TitleFinderFor returns the finder for a language, which is either a file
// extension or the name of a git diff driver. Returns nil if there is none, for
// which MakeHunks uses the same rule as git.
func TitleFinderFor(language string) TitleFinder {
	language = strings.ToLower(language)
	if d, found := extension_drivers[language]; found {
		language = d
	}
	return drivers[language]
}
