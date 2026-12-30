// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tool

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/utils"
)

func sub_commands(cmd *cli.Command) (ans []*cli.Command) {
	for _, g := range cmd.SubCommandGroups {
		ans = append(ans, g.SubCommands...)
	}
	return
}

func describe_command(cmd *cli.Command, prefix string) string {
	if cmd == nil {
		return ""
	}
	ans := fmt.Sprintf("%s%s %v %s %s %s %v\n", prefix, cmd.Name, cmd.Hidden, cmd.Usage, cmd.ShortDescription, cmd.HelpText, cmd.OnlyArgsAllowed)
	_ = cmd.VisitAllOptions(func(o *cli.Option) error {
		ans += fmt.Sprintf("%s  %s %v %s %v %s\n", prefix, o.Name, o.Aliases, o.Default, o.Choices, o.Help)
		return nil
	})
	for _, g := range cmd.SubCommandGroups {
		for _, sc := range g.SubCommands {
			ans += describe_command(sc, prefix+cmd.Name+" ")
		}
	}
	return ans
}

func TestAddingOnlyTheNamedCommand(t *testing.T) {
	create := func(args ...string) *cli.Command {
		root := cli.NewRootCommand()
		KittyToolEntryPoints(root, args...)
		if err := root.Validate(); err != nil {
			t.Fatal(err)
		}
		return root
	}
	check := func(expected *cli.Command, limit int, args ...string) {
		t.Helper()
		parent := create(args...)
		if len(args) > 1 {
			parent = parent.FindSubCommand("@")
		}
		if diff := cmp.Diff(describe_command(expected, ""), describe_command(parent.FindSubCommand(expected.Name), "")); diff != "" {
			t.Fatalf("%s differs:\n%s", args, diff)
		}
		if num := len(sub_commands(parent)); num > limit {
			t.Fatalf("%d commands added for: %s", num, args)
		}
	}
	full := create()
	for _, e := range entry_points {
		check(full.FindSubCommand(e.name), 2, e.name) // quick-access-terminal has an alias
	}
	for _, c := range sub_commands(full) {
		check(c, utils.IfElse(c.Hidden || c.Name == "@", len(sub_commands(full)), 2), c.Name)
	}
	at_commands := sub_commands(full.FindSubCommand("@"))
	for _, c := range at_commands {
		check(c, 1, "@", c.Name, "ls")
		check(c, 1, "@", "--to", "ls", c.Name, "ls")
		check(c, 1, "@", "--to=ls", c.Name, "ls")
	}
	for _, args := range [][]string{{"@", "l"}, {"@", "--to"}, {"@", "--to", "ls"}, {"@", "--password", "ls", "ls"}, {"@", "xxx", "ls"}, {"@", "--help"}} {
		if num := len(sub_commands(create(args...).FindSubCommand("@"))); num != len(at_commands) {
			t.Fatalf("%d instead of %d commands added for: %v", num, len(at_commands), args)
		}
	}
}
