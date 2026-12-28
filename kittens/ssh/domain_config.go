// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package ssh

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/shell_integration"
)

var _ = fmt.Print

// The settings for domains from domains.conf. It is like ssh.conf, with domain
// instead of hostname lines.
type DomainSettings struct {
	// The values of the copy lines, as they are only resolved for the domain that is used
	Copy []string

	ColorScheme, ColorSchemeDark, ColorSchemeLight, ColorSchemeNoPreference string

	ShellIntegration, LoginShell, Cwd string
	Env                               []*EnvInstruction

	// Whether all windows in the domain can use remote control
	AllowRemoteControl bool
}

// A change to the environment of programs, from an env line
type DomainEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
	// The value is used as is, otherwise variables in it are expanded on the computer of the domain
	Literal bool `json:"literal,omitempty"`
	// Remove the variable
	Delete bool `json:"delete,omitempty"`
}

// The settings for the programs run in a domain, which kitty sends along with every new window
type DomainProgramSettings struct {
	// Empty when it is that of kitty.conf or ssh.conf
	ShellIntegration string         `json:"shell_integration,omitempty"`
	LoginShell       string         `json:"login_shell,omitempty"`
	Cwd              string         `json:"cwd,omitempty"`
	Env              []DomainEnvVar `json:"env,omitempty"`
}

// get_local_env is used for the variables that are copied from this computer
func (s *DomainSettings) ProgramSettings(get_local_env func(string) (string, bool)) (ans DomainProgramSettings) {
	ans.LoginShell, ans.Cwd = s.LoginShell, s.Cwd
	if s.ShellIntegration != "inherited" {
		ans.ShellIntegration = s.ShellIntegration
	}
	for _, e := range s.Env {
		x := DomainEnvVar{Name: e.key, Value: e.val, Literal: e.literal_quote, Delete: e.delete_on_remote}
		if e.copy_from_local {
			val, found := get_local_env(e.key)
			if !found {
				continue
			}
			x.Value, x.Literal = val, true
		}
		ans.Env = append(ans.Env, x)
	}
	return
}

type domain_block struct {
	patterns []string
	settings DomainSettings
}

func (b *domain_block) parse(key, val string) error {
	s := &b.settings
	switch key {
	case "copy":
		s.Copy = append(s.Copy, val)
	case "color_scheme":
		s.ColorScheme = val
	case "color_scheme_dark":
		s.ColorSchemeDark = val
	case "color_scheme_light":
		s.ColorSchemeLight = val
	case "color_scheme_no_preference":
		s.ColorSchemeNoPreference = val
	case "shell_integration":
		s.ShellIntegration = val
	case "login_shell":
		s.LoginShell = val
	case "cwd":
		s.Cwd = val
	case "allow_remote_control":
		switch strings.ToLower(val) {
		case "y", "yes", "true":
			s.AllowRemoteControl = true
		case "n", "no", "false":
			s.AllowRemoteControl = false
		default:
			return fmt.Errorf("Must be yes or no, not: %s", val)
		}
	case "env":
		x, err := ParseEnvInstruction(val)
		if err != nil {
			return err
		}
		s.Env = append(s.Env, x...)
	default:
		return fmt.Errorf("Unknown setting for a domain: %s", key)
	}
	return nil
}

// Unlike with filepath.Match, * matches everything, as addresses have slashes
func domain_pattern_matches(pattern, x string) bool {
	q := strings.ReplaceAll(strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, `.*`), `\?`, `.`)
	matched, err := regexp.MatchString(`\A(?:`+q+`)\z`, x)
	return matched && err == nil
}

// The contents of domains.conf, which must match kitty/domains_conf.py
type DomainsConf struct {
	// The values of the alias lines, as only the domain package can parse addresses
	Aliases  []string
	BadLines []config.ConfigLine
	blocks   []*domain_block
}

func LoadDomainsConf(paths ...string) (*DomainsConf, error) {
	ans := &DomainsConf{blocks: []*domain_block{{patterns: []string{"*"}}}}
	p := config.ConfigParser{LineHandler: func(key, val string) error {
		switch key {
		case "alias":
			ans.Aliases = append(ans.Aliases, val)
		case "domain":
			ans.blocks = append(ans.blocks, &domain_block{patterns: strings.Fields(val)})
		default:
			return ans.blocks[len(ans.blocks)-1].parse(key, val)
		}
		return nil
	}}
	if err := p.LoadConfig("domains.conf", paths, nil); err != nil {
		return nil, err
	}
	ans.BadLines = p.BadLines()
	return ans, nil
}

// The settings of the domain with the specified address and aliases. As with
// ssh.conf, the last block that matches is used, on its own.
func (c *DomainsConf) SettingsFor(address string, names []string) *DomainSettings {
	// also without the options of ssh and the like
	without_options, _, _ := strings.Cut(address, " ")
	candidates := append([]string{address, without_options}, names...)
	for _, b := range slices.Backward(c.blocks) {
		for _, pattern := range b.patterns {
			if slices.ContainsFunc(candidates, func(x string) bool { return domain_pattern_matches(pattern, x) }) {
				return &b.settings
			}
		}
	}
	return &c.blocks[0].settings
}

func LoadDomainSettings(address string, names []string, paths ...string) (*DomainSettings, []config.ConfigLine, error) {
	c, err := LoadDomainsConf(paths...)
	if err != nil {
		return nil, nil, err
	}
	return c.SettingsFor(address, names), c.BadLines, nil
}

// The files to copy, the errors are for the lines that cannot be used
func (s *DomainSettings) CopyInstructions() (ans []*CopyInstruction, errs []error) {
	for _, spec := range s.Copy {
		if x, err := ParseCopyInstruction(spec); err == nil {
			ans = append(ans, x...)
		} else {
			errs = append(errs, fmt.Errorf("Ignoring: copy %s with error: %w", spec, err))
		}
	}
	return
}

// The colors for the dark, light and no preference system color schemes, in the
// form that kitty accepts. Empty if no color schemes are specified.
func (s *DomainSettings) Colors() (map[string]map[string]any, error) {
	return color_scheme_payload(s.ColorScheme, s.ColorSchemeDark, s.ColorSchemeLight, s.ColorSchemeNoPreference)
}

// Whether path is dir or inside it
func is_within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// Remove those that would write into a directory that a container shares with
// this computer, as that would change the files of the user on it. The home
// directory of the container can be inside a shared directory, without being
// shared itself, in which case it can be written to.
func FilesNotShared(instructions []*CopyInstruction, container_home string, shared []string) (ans []*CopyInstruction, skipped []error) {
	container_home = path.Clean(container_home)
	for _, ci := range instructions {
		dest, found := strings.CutPrefix(ci.arcname, "home/")
		if found {
			dest = path.Join(container_home, dest)
		} else {
			dest = path.Clean(strings.TrimPrefix(ci.arcname, "root"))
		}
		if slices.ContainsFunc(shared, func(dir string) bool {
			// copying a directory into a parent of dir can also write into it
			if is_within(dir, dest) {
				return true
			}
			if !is_within(dest, dir) {
				return false
			}
			is_in_own_home := container_home != dir && is_within(container_home, dir) && is_within(dest, container_home)
			return !is_in_own_home
		}) {
			skipped = append(skipped, fmt.Errorf("Not copied: %s as %s is, or could be, shared with this computer", ci.local_path, dest))
		} else {
			ans = append(ans, ci)
		}
	}
	return
}

// A gzipped tarball of the files, with those for the home directory in home and
// the rest in root, along with the shell functions to move them into place
func CopyArchive(instructions []*CopyInstruction, on_error func(error)) ([]byte, error) {
	w := bytes.Buffer{}
	gw := gzip.NewWriter(&w)
	tw := tar.NewWriter(gw)
	add := func(h *tar.Header, data []byte) (err error) {
		h.Mode |= 0o600 // see make_tarfile()
		if err = tw.WriteHeader(h); err == nil && data != nil {
			_, err = tw.Write(data)
		}
		return
	}
	seen := make(map[file_unique_id]string, len(instructions))
	if err := add_copy_files(instructions, add, seen, on_error); err != nil {
		return nil, err
	}
	utils_sh := shell_integration.Data()["shell-integration/ssh/bootstrap-utils.sh"].Data
	if err := add(&tar.Header{Typeflag: tar.TypeReg, Name: "bootstrap-utils.sh", Mode: 0o644, Size: int64(len(utils_sh)), Format: tar.FormatPAX}, utils_sh); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return w.Bytes(), nil
}
