// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package svg2vg

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tui/glyphs"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The output is the vb, fit and align keys of the glyph protocol register
// command followed by the vg payload, so it can be used directly in a
// register command as: <APC>25a1;r;cp=...;fmt=vg;<contents of .vg file><ST>

func is_svg(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".svg" || ext == ".svgz"
}

func convert_file(path string) error {
	g, err := glyphs.FromSVGFile(path)
	if err != nil {
		return err
	}
	output := strings.TrimSuffix(path, filepath.Ext(path)) + ".vg"
	return utils.AtomicWriteFile(output, strings.NewReader(g.Serialize()), 0o644)
}

func convert_paths(args []string) (rc int) {
	failed := func(path string, err error) {
		fmt.Fprintf(os.Stderr, "Failed to convert %s with error: %s\n", path, err)
		rc = 1
	}
	for _, arg := range args {
		st, err := os.Stat(arg)
		if err != nil {
			failed(arg, err)
			continue
		}
		if !st.IsDir() {
			// files specified explicitly are converted regardless of their extension
			if err = convert_file(arg); err != nil {
				failed(arg, err)
			}
			continue
		}
		err = filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				failed(path, err)
				return nil
			}
			if d.Type().IsRegular() && is_svg(d.Name()) {
				if err = convert_file(path); err != nil {
					failed(path, err)
				}
			}
			return nil
		})
		if err != nil {
			failed(arg, err)
		}
	}
	return
}

func convert_stdin() (rc int, err error) {
	var buf bytes.Buffer
	if _, err = io.Copy(&buf, os.Stdin); err != nil {
		return 1, err
	}
	g, err := glyphs.FromSVG(buf.Bytes())
	if err != nil {
		return 1, err
	}
	if _, err = os.Stdout.WriteString(g.Serialize()); err != nil {
		return 1, err
	}
	return 0, nil
}

func EntryPoint(root *cli.Command) {
	root.AddSubCommand(&cli.Command{
		Name:             "__svg2vg__",
		Hidden:           true,
		OnlyArgsAllowed:  true,
		Usage:            "[file or directory ...]",
		ShortDescription: "Convert SVG images to the vg format of the glyph protocol",
		HelpText: "Convert SVG images to the vg format used by the glyph protocol. With no arguments, reads SVG from STDIN and writes vg to STDOUT. " +
			"Otherwise, converts the specified files and all .svg and .svgz files in the specified directories, recursively, writing the output to a file with the .vg extension next to each input file.",
		Run: func(cmd *cli.Command, args []string) (rc int, err error) {
			if len(args) == 0 {
				return convert_stdin()
			}
			return convert_paths(args), nil
		},
	})
}
