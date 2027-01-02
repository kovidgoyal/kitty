// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"
)

var _ = fmt.Print

// Secure mode, as in less: when LESSSECURE, or PAGERSECURE, which is not
// specific to less, is set, to any value, such as 1, as systemd does for the
// pager it runs as root, the features that run
// programs, write files, read files other than the ones given, or suspend the
// pager to the shell are disabled, except for the ones named in LESSSECURE_ALLOW.

// The features that secure mode disables, a bit each
type secure_feature uint

const (
	// ! and | run programs in the shell
	feature_shell secure_feature = 1 << iota
	feature_pipe
	// :e reads files other than the ones given
	feature_examine
	// s, :write and :save write files
	feature_logfile
	// ctrl+z and :suspend suspend the pager to the shell
	feature_stop
	// --open-link-with runs a program to open hyperlinks with
	feature_osc8
	// geninclude in pager.conf and kitty.conf runs programs, they are to the
	// pager what lesskey files are to less
	feature_lesskey
	// rsvg-convert is run to render SVG images, as less runs the program of
	// LESSOPEN to show files that are not text
	feature_lessopen
	// The features of less that the pager does not have, which can be named
	// in LESSSECURE_ALLOW, so that the value less uses works for the pager
	feature_edit
	feature_glob
	feature_history
	feature_tags
)

// The names of the features, as in less, see the SECURITY section of its man page
var secure_feature_names = []struct {
	name    string
	feature secure_feature
}{
	{"edit", feature_edit},
	{"examine", feature_examine},
	{"glob", feature_glob},
	{"history", feature_history},
	{"lesskey", feature_lesskey},
	{"lessopen", feature_lessopen},
	{"logfile", feature_logfile},
	{"osc8", feature_osc8},
	{"pipe", feature_pipe},
	{"shell", feature_shell},
	{"stop", feature_stop},
	{"tags", feature_tags},
}

// The feature that the name, or an abbreviation of it, is the name of, and
// whether the abbreviation is that of more than one, 0 if none
func secure_feature_named(name string) (found secure_feature, ambiguous bool) {
	for _, f := range secure_feature_names {
		if f.name == name {
			return f.feature, false
		}
		if strings.HasPrefix(f.name, name) {
			if found != 0 {
				return 0, true
			}
			found = f.feature
		}
	}
	return found, false
}

// The features that are disabled, for the values of LESSSECURE, PAGERSECURE
// and LESSSECURE_ALLOW: none if both LESSSECURE and PAGERSECURE are empty, as
// for less, else all but
// those named in the comma separated list of LESSSECURE_ALLOW. The names in it
// that are unknown or ambiguous are ignored, as by less, and are told of in
// the message, empty if there are none.
func disabled_features(lesssecure, pagersecure, allow string) (disabled secure_feature, message string) {
	if lesssecure == "" && pagersecure == "" {
		return 0, ""
	}
	disabled = ^secure_feature(0)
	var bad []string
	for name := range strings.SplitSeq(allow, ",") {
		if name = strings.TrimSpace(name); name != "" {
			f, ambiguous := secure_feature_named(name)
			switch {
			case ambiguous:
				bad = append(bad, fmt.Sprintf("ambiguous name %#v", name))
			case f == 0:
				bad = append(bad, fmt.Sprintf("invalid name %#v", name))
			}
			disabled &^= f
		}
	}
	if len(bad) > 0 {
		message = "LESSSECURE_ALLOW: " + strings.Join(bad, ", ")
	}
	return disabled, message
}

const disabled_message = "Disabled by secure mode"

// Whether the feature is disabled, telling the user so if it is
func (self *app) is_disabled(f secure_feature) bool {
	if self.disabled&f == 0 {
		return false
	}
	self.message = disabled_message
	return true
}

// The feature that the action of a shortcut uses, 0 if none, for the help,
// which does not list the shortcuts of features that are disabled
func feature_of_action(name string) secure_feature {
	switch name {
	case "shell_command":
		return feature_shell
	case "pipe":
		return feature_pipe
	case "save":
		return feature_logfile
	}
	return 0
}
