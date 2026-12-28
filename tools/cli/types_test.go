// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package cli

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils/shlex"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

type empty_options struct {
}

type base_options struct {
	FromParent int
}

type options struct {
	FromParent      int
	SimpleString    string
	Choices         string
	SetMe           bool
	Int             int
	Float           float64
	List            []string
	ListWithDefault []string
}

func TestCLIRequiredOptionValues(t *testing.T) {
	for _, typ := range []string{"string", "int", "float", "list", "choices"} {
		for _, tc := range []struct {
			args   []string
			option string
		}{
			{[]string{"--value"}, "--value"},
			{[]string{"-v"}, "-v"},
			{[]string{"-bv"}, "-v"},
			{[]string{"--value", "1", "--value"}, "--value"},
		} {
			for _, child := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/child=%t", typ, strings.Join(tc.args, " "), child), func(t *testing.T) {
					root := NewRootCommand()
					root.Add(OptionSpec{Name: "--bool -b", Type: "bool-set", Depth: 1})
					spec := OptionSpec{Name: "--value -v", Type: typ, Depth: 1}
					if typ == "choices" {
						spec.Choices = "1 2"
					}
					root.Add(spec)
					args := []string{"test"}
					if child {
						root.AddSubCommand(&Command{Name: "child"})
						args = append(args, "child")
					}
					_, err := root.ParseArgs(append(args, tc.args...))
					var pe *ParseError
					if !errors.As(err, &pe) || pe.Option == nil || !strings.Contains(pe.Error(), tc.option) || !strings.Contains(pe.Error(), "requires a value") {
						t.Fatalf("Expected missing-value error for %s, got %v", tc.option, err)
					}
				})
			}
		}
	}
}

func TestBoolResetOption(t *testing.T) {
	opt, err := option_from_spec(OptionSpec{Name: "--no-thing -n", Type: "bool-reset"})
	if err != nil {
		t.Fatal(err)
	}
	if val := opt.parsed_value(); val != true {
		t.Fatalf("Incorrect default value: %v", val)
	}
	for _, flag := range []string{"--no-thing", "-n"} {
		opt.seen_option = flag
		if err := opt.add_value(""); err != nil || opt.parsed_value() != false {
			t.Fatalf("%s did not reset the option, error: %v", flag, err)
		}
	}
}

func TestCLIParsing(t *testing.T) {

	rt := func(expected_cmd *Command, cmdline string, expected_options any, expected_args ...string) {
		if opts, ok := expected_options.(*options); ok && opts.ListWithDefault == nil {
			opts.ListWithDefault = []string{`1`, `2`}
		}
		cp, err := shlex.Split(cmdline)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := expected_cmd.ParseArgs(cp)
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := expected_options.(*options); ok {
			if s.Choices == "" {
				s.Choices = "a"
			}
			if s.List == nil {
				s.List = make([]string, 0)
			}
		}
		actual_options := reflect.New(reflect.TypeOf(expected_options).Elem()).Interface()
		err = cmd.GetOptionValues(actual_options)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(expected_options, actual_options); diff != "" {
			t.Fatalf("Option values incorrect (expected != actual):\nCommand line: %s\n%s", cmdline, diff)
		}
		if expected_args == nil {
			expected_args = []string{}
		}
		if diff := cmp.Diff(expected_args, cmd.Args); diff != "" {
			t.Fatalf("Argument values incorrect (expected != actual):\nCommand line: %s\n%s", cmdline, diff)
		}
		cmd.Root().ResetAfterParseArgs()
	}

	root := NewRootCommand()
	root.Add(OptionSpec{Name: "--from-parent -p", Type: "count", Depth: 1})
	child1 := root.AddSubCommand(&Command{Name: "child1"})
	child1.Add(OptionSpec{Name: "--choices", Choices: "a b c"})
	child1.Add(OptionSpec{Name: "--simple-string -s"})
	child1.Add(OptionSpec{Name: "--set-me -b", Type: "bool-set"})
	child1.Add(OptionSpec{Name: "--int -i", Type: "int"})
	child1.Add(OptionSpec{Name: "--float", Type: "float"})
	child1.Add(OptionSpec{Name: "--list", Type: "list"})
	child1.Add(OptionSpec{Name: "--list-with-default -L", Type: "list", Default: "1 2"})
	child1.SubCommandIsOptional = true
	gc1 := child1.AddSubCommand(&Command{Name: "gc1"})

	rt(
		child1, "test --from-parent child1 -ps ss --choices b --from-parent one two",
		&options{SimpleString: "ss", Choices: "b", FromParent: 3},
		"one", "two",
	)
	rt(child1, "test child1", &options{})
	rt(child1, "test child1 --set-me one", &options{SetMe: true}, "one")
	rt(child1, "test child1 --set-me=y one", &options{SetMe: true}, "one")
	rt(child1, "test child1 --set-me=n one", &options{SetMe: false}, "one")
	rt(child1, "test child1 --set-me=n --set-me one", &options{SetMe: true}, "one")
	rt(child1, "test child1 --set-me=y -b=n one", &options{SetMe: false}, "one")
	rt(child1, "test child1 --set-me --simple-string=foo one", &options{SimpleString: "foo", SetMe: true}, "one")
	rt(child1, "test child1 --set-me --simp=foo one", &options{SimpleString: "foo", SetMe: true}, "one")
	rt(child1, "test child1 --set-me --simple-string= one", &options{SetMe: true}, "one")
	rt(child1, "test child1 --simple-string ''", &options{})
	rt(child1, "test child1 -bs ''", &options{SetMe: true})
	rt(child1, "test child1 -bp", &options{SetMe: true, FromParent: 1})
	rt(child1, "test child1 --simple-string --", &options{SimpleString: "--"})
	rt(child1, "test child1 --int -3 --simple-s -s --float=3.3", &options{SimpleString: "-s", Int: -3, Float: 3.3})
	rt(child1, "test child1 -bi=3 --float=3.3", &options{SetMe: true, Int: 3, Float: 3.3})
	rt(child1, "test child1 --list -3 -p --list one", &options{FromParent: 1, List: []string{"-3", "one"}})
	rt(child1, "test child1 -L 3 -L 4", &options{ListWithDefault: []string{`1`, `2`, `3`, `4`}})
	rt(gc1, "test -p child1 -p gc1 xxx", &empty_options{}, "xxx")

	_, err := child1.ParseArgs(strings.Split("test child1 --choices x", " "))
	if err == nil {
		t.Fatalf("Invalid choice not caught")
	}
	root.ResetAfterParseArgs()
	gc1.ParseArgs(strings.Split("test child1 -p gc1 xxx", " "))
	err = gc1.GetOptionValues(&base_options{})
	if err == nil {
		t.Fatalf("Invalid choice not caught")
	}
}
