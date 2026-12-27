// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// Domains in containers. The bridge is run in the container using the exec
// command of whatever manages the container, see Address. All that is needed
// in the container is a POSIX shell with the usual utilities. As many images have no
// means of downloading anything, kitten is sent to the container over the same
// connection that is then used to talk to the daemon.

// Run by sh, which reads it from STDIN, so that it does not matter if the
// command interprets its arguments, as ssh does. It must not be followed by
// anything until the script asks for it, as shells read more than they need.
//
//go:embed container_bootstrap.sh
var container_bootstrap_script string

const (
	// Sent by the script
	container_send_kitten = "kitty-domain-send-kitten:" // followed by which one, the OS and the architecture
	container_run_bridge  = "kitty-domain-run-bridge"
	container_check_home  = "kitty-domain-check-home"
	container_send_files  = "kitty-domain-send-files:" // followed by whether the home directory is shared and its path
	container_copy_failed = "kitty-domain-copy-failed:"

	// The kitten running this process, which is the best one to use, but works
	// only if the container is similar enough to this computer
	own_kitten = "own"
	// A statically linked kitten, that has to be downloaded
	static_kitten = "static"
)

// Trying again is pointless until the user does something about it
type needs_user_error struct{ message string }

func (e *needs_user_error) Error() string { return e.message }

func (a Address) engine_command(args ...string) (*exec.Cmd, error) {
	options, err := shlex.Split(a.Options)
	if err != nil {
		return nil, err
	}
	argv := []string{a.Scheme}
	if a.Scheme == "lxd" {
		argv[0] = "lxc"
	}
	switch a.Scheme {
	case "k8s": // options such as -c are only accepted after the subcommand
		argv = []string{"kubectl", args[0]}
		if args[0] == "get" {
			options = without_kubectl_exec_options(options)
		}
		argv = append(argv, options...)
		args = args[1:]
	case "exec":
		argv = options
	case "distrobox":
		argv = append(argv, args[0])
		if args[0] == "list" { // it does not support the options of enter
			for _, x := range options {
				if x == "--root" || x == "-r" {
					argv = append(argv, x)
				}
			}
		} else {
			argv = append(argv, options...)
		}
		args = args[1:]
	default:
		argv = append(argv, options...)
	}
	argv = append(argv, args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	// These are about the kitty running this process, distrobox passes on the environment to the container
	cmd.Env = slices.DeleteFunc(os.Environ(), func(x string) bool {
		return strings.HasPrefix(x, "KITTY_") || strings.HasPrefix(x, "TERMINFO=") || strings.HasPrefix(x, "WINDOWID=")
	})
	return cmd, nil
}

// Remove the options that kubectl exec has but kubectl get does not. Short ones
// can be combined, for example, -qc name.
func without_kubectl_exec_options(options []string) (ans []string) {
	for i := 0; i < len(options); i++ {
		x := options[i]
		name, _, has_value := strings.Cut(x, "=")
		switch name {
		case "--container", "--pod-running-timeout":
			if !has_value {
				i++
			}
			continue
		case "--quiet", "--stdin", "--tty":
			continue
		}
		if len(x) > 1 && x[0] == '-' && x[1] != '-' {
			rest := strings.TrimLeft(x[1:], "qit")
			if rest == "" || rest[0] == '=' { // for example, -q=true
				continue
			}
			if rest[0] == 'c' {
				if rest == "c" {
					i++
				}
				continue
			}
			x = "-" + rest
		}
		ans = append(ans, x)
	}
	return
}

// Whether the command that runs programs in the container starts it, if needed
func (a Address) starts_on_use() bool { return a.Scheme == "distrobox" || a.Scheme == "toolbox" }

// Whether the command creates or starts containers, so that their state has to
// be checked before running it
func (a Address) must_check_first() bool { return a.starts_on_use() }

// The command to run sh in the container, with only STDIN, STDOUT and STDERR being connected to it
func (a Address) container_shell_command(args ...string) (*exec.Cmd, error) {
	args = append([]string{"sh"}, args...)
	switch a.Scheme {
	case "exec":
		return a.engine_command(args...)
	case "distrobox":
		return a.engine_command(append([]string{"enter", "--no-tty", "--no-workdir", "--name", a.Host, "--"}, args...)...)
	case "toolbox":
		cmd, err := a.engine_command(append([]string{"run", "--container", a.Host}, args...)...)
		if err == nil {
			// it uses the current directory as the working directory in the container
			cmd.Dir = utils.Expanduser("~")
		}
		return cmd, err
	case "k8s":
		return a.engine_command(append([]string{"exec", "-i", a.Host, "--"}, args...)...)
	case "incus", "lxd":
		// their --user needs a numeric id and does not set up the groups and environment of the user
		if a.User != "" {
			args = append([]string{"su", "-s", "/bin/sh", a.User}, args[1:]...)
		}
		return a.engine_command(append([]string{"exec", a.Host, "-T", "--"}, args...)...)
	}
	prefix := []string{"exec", "-i"}
	if a.User != "" {
		prefix = append(prefix, "--user="+a.User)
	}
	return a.engine_command(append(append(prefix, a.Host), args...)...)
}

// The command to run sh wherever the domain, which must not be on this computer or use ssh, is.
// The script to run has to be sent to its STDIN.
func ShellCommandFor(address string) (*exec.Cmd, error) {
	a, err := ParseAddress(address)
	if err != nil {
		return nil, err
	}
	if a.Scheme != "exec" && !a.is_container() {
		return nil, fmt.Errorf("The domain %s is not in a container", a)
	}
	return a.container_shell_command()
}

type container_state int

const (
	container_running container_state = iota
	container_stopped
	container_missing
)

func parse_distrobox_list(output, name string) container_state {
	for line := range strings.SplitSeq(output, "\n") {
		if fields := strings.Split(line, "|"); len(fields) > 2 && strings.TrimSpace(fields[1]) == name {
			status := strings.TrimSpace(fields[2])
			return utils.IfElse(strings.HasPrefix(status, "Up") || strings.Contains(status, "running"), container_running, container_stopped)
		}
	}
	return container_missing
}

func parse_pod_phase(output, name string) (container_state, error) {
	switch phase := strings.TrimSpace(output); phase {
	case "Running":
		return container_running, nil
	case "Succeeded", "Failed":
		return container_stopped, nil
	default: // it can start running later
		return container_stopped, fmt.Errorf("The pod %s is not running, it is in the phase: %s", name, phase)
	}
}

// The list has all instances whose names start with the one asked for
func (a Address) parse_instance_list(output string) (container_state, error) {
	name := a.Host[strings.IndexByte(a.Host, ':')+1:]
	for line := range strings.SplitSeq(output, "\n") {
		if found, status, ok := strings.Cut(strings.TrimSpace(line), ","); ok && found == name {
			switch status = strings.ToUpper(status); status {
			case "RUNNING", "READY": // the latter is set by programs in the instance
				return container_running, nil
			case "STOPPED":
				return container_stopped, nil
			case "FROZEN":
				return container_stopped, &needs_user_error{fmt.Sprintf("The instance %s is paused", a.Host)}
			}
			// such as ERROR, programs can still be running in it
			return container_stopped, fmt.Errorf("The instance %s is in the state: %s", a.Host, status)
		}
	}
	return container_missing, nil
}

// What the command calls what the domain is in
func (a Address) container_noun() string {
	switch {
	case a.Scheme == "k8s":
		return "pod"
	case a.is_instance():
		return "instance"
	}
	return "container"
}

// setup is called with commands before they are run
func (a Address) container_state(setup func(*exec.Cmd)) (ans container_state, err error) {
	run := func(args ...string) (string, string, error) {
		cmd, err := a.engine_command(args...)
		if err != nil {
			return "", "", err
		}
		errs := &error_tail{}
		cmd.Stderr = errs
		setup(cmd)
		output, err := cmd.Output()
		return string(output), errs.message(), err
	}
	if a.Scheme == "distrobox" {
		output, msg, err := run("list", "--no-color")
		if err != nil {
			return ans, command_error("distrobox", msg, err)
		}
		return parse_distrobox_list(output, a.Host), nil
	}
	if a.is_instance() {
		output, msg, err := run("list", a.Host, "--format=csv", "--columns=ns")
		if err != nil {
			return ans, command_error(a.Scheme, msg, err)
		}
		return a.parse_instance_list(output)
	}
	if a.Scheme == "k8s" {
		output, msg, err := run("get", "pod", a.Host, "--output=jsonpath={.status.phase}")
		if err != nil {
			// the namespace of the pod can also be what is missing
			if strings.Contains(msg, "(NotFound)") {
				return container_missing, nil
			}
			return ans, command_error("kubectl", msg, err)
		}
		return parse_pod_phase(output, a.Host)
	}
	if a.Scheme == "toolbox" { // its containers are managed by podman, the options are not for it
		a.Scheme, a.Options = "podman", ""
	}
	output, msg, err := run("inspect", "--type", "container", "--format", "{{.State.Status}}", a.Host)
	if err != nil {
		if strings.Contains(strings.ToLower(msg), "no such container") {
			return container_missing, nil
		}
		return ans, command_error(a.Scheme, msg, err)
	}
	switch status := strings.TrimSpace(output); status {
	case "running":
		return container_running, nil
	case "paused":
		return ans, &needs_user_error{fmt.Sprintf("The container %s is paused", a.Host)}
	default:
		return container_stopped, nil
	}
}

// How long to wait for the state of the containers of remembered domains
const container_state_timeout = 3 * time.Second

// Whether it is certain that there are no programs left in the container, as it
// is not running. Not checked when there are options or a server, as they can mean
// that something has to be connected to, which can need a password.
func (a Address) is_container_gone() bool {
	if !a.is_container() || a.Options != "" || (a.is_instance() && strings.Contains(a.Host, ":")) {
		return false
	}
	result := make(chan bool, 1)
	go func() {
		state, err := a.container_state(func(*exec.Cmd) {})
		result <- err == nil && state != container_running
	}()
	select {
	case ans := <-result:
		return ans
	case <-time.After(container_state_timeout):
		return false
	}
}

func command_error(name, output string, err error) error {
	if output == "" {
		return fmt.Errorf("%s failed: %w", name, err)
	}
	return errors.New(output)
}

// Make sure that the container is running. It is started only when the user
// wants to connect and never created.
func (a Address) ensure_container(may_start bool, setup func(*exec.Cmd)) (was_running bool, err error) {
	state, err := a.container_state(setup)
	if err != nil {
		return false, err
	}
	switch {
	case state == container_running:
		return true, nil
	case state == container_missing:
		return false, &needs_user_error{fmt.Sprintf("There is no %s named %s in %s", a.container_noun(), a.Host, a.Scheme)}
	case a.Scheme == "k8s": // pods that have finished cannot be started again
		return false, &needs_user_error{fmt.Sprintf("The programs in the pod %s have finished", a.Host)}
	case !may_start:
		return false, &needs_user_error{fmt.Sprintf("The %s %s is not running", a.container_noun(), a.Host)}
	case a.starts_on_use():
		return false, nil
	}
	cmd, err := a.engine_command("start", a.Host)
	if err != nil {
		return false, err
	}
	errs := &error_tail{}
	cmd.Stderr = errs
	setup(cmd)
	if err = cmd.Run(); err != nil {
		return false, command_error(a.Scheme, errs.message(), err)
	}
	return false, nil
}

func container_bridge_command(address Address, files ssh.DomainFiles) (*bridge_command, error) {
	cmd, err := address.container_shell_command()
	if err != nil {
		return nil, err
	}
	own, err := id_of_own_kitten()
	if err != nil {
		return nil, err
	}
	b := strings.Builder{}
	for _, x := range [][2]string{
		{"domain_name", address.Name}, {"own_id", own}, {"static_id", id_of_static_kitten()},
		{"login_shell", utils.IfElse(address.Scheme == "distrobox" || address.Scheme == "toolbox" || address.is_instance(), "", "no")},
		{"is_instance", utils.IfElse(address.is_instance(), "yes", "")},
		{"client_version", kitty.VersionString},
		{"copy_files", utils.IfElse(len(files.Extra) > 0, "yes", "")},
	} {
		b.WriteString(x[0] + "=" + utils.QuoteStringForSH(x[1]) + "\n")
	}
	b.WriteString(container_bootstrap_script)
	converse := func(stream io.ReadWriter) error { return answer_bootstrap_script(stream, address, files) }
	return &bridge_command{cmd: cmd, input: b.String(), converse: converse}, nil
}

// Answer the bootstrap script until it runs the bridge, sending it what it asks for
func answer_bootstrap_script(stream io.ReadWriter, address Address, files ssh.DomainFiles) error {
	var problem error
	report := files.OnError
	if report == nil {
		report = func(err error) { fmt.Fprintln(os.Stderr, err) }
	}
	// A file in the home directory, to find out if the container shares it
	marker := ""
	checked_home, sent_files := false, false
	remove_marker := func() {
		if marker != "" {
			_ = os.Remove(marker)
		}
	}
	defer remove_marker()
	for num := 0; num < max_before_greeting; {
		line, err := read_line(stream, max_before_greeting-num)
		if err != nil {
			if problem != nil {
				return problem
			}
			return fmt.Errorf("The connection was closed before the domain in the container could be used: %w", err)
		}
		num += len(line) + 1
		if line == container_run_bridge {
			return nil
		}
		if line == container_check_home {
			if checked_home { // each would create a file
				return errors.New("The container asked to check the home directory twice")
			}
			checked_home = true
			name := ""
			if f, err := os.CreateTemp(utils.Expanduser("~"), ".kitty-domain-home-check-*"); err == nil {
				marker, name = f.Name(), filepath.Base(f.Name())
				_ = f.Close()
			} else {
				report(fmt.Errorf("Failed to check if the container shares the home directory, assuming it does: %w", err))
			}
			if _, err = io.WriteString(stream, name+"\n"); err != nil {
				return err
			}
		}
		if spec, found := strings.CutPrefix(line, container_send_files); found {
			if sent_files {
				return errors.New("The container asked for the files twice")
			}
			sent_files = true
			shared, home, _ := strings.Cut(spec, ":")
			// assumed to be shared if that cannot be checked
			err = send_files(stream, files.Extra, home, shared_directories(address, home, shared != "no" || marker == ""), report)
			remove_marker()
			if err != nil {
				return err
			}
		}
		if msg, found := strings.CutPrefix(line, container_copy_failed); found {
			report(fmt.Errorf("Failed to copy files into the container: %s", msg))
		}
		if spec, found := strings.CutPrefix(line, container_send_kitten); found {
			if err = send_kitten(stream, spec); err != nil {
				problem = err // the script can still find another one to use
				if _, err = io.WriteString(stream, "0 none\n"); err != nil {
					return problem
				}
			}
		}
	}
	return errors.New("There was too much output from the container before the domain in it could be used")
}

// Read no more than the line, as what follows is for something else
func read_line(r io.Reader, limit int) (string, error) {
	var ans, b = []byte{}, []byte{0}
	for len(ans) < limit {
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			break
		}
		ans = append(ans, b[0])
	}
	return strings.TrimSuffix(string(ans), "\r"), nil
}

var go_architectures = map[string]string{
	"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64", "armv8l": "arm", "armv7l": "arm", "arm": "arm", "i386": "386", "i686": "386",
}

// The directories of the container whose files are those of this computer
func shared_directories(address Address, container_home string, is_home_shared bool) (ans []string) {
	local := []string{utils.Expanduser("~")}
	if q, err := filepath.EvalSymlinks(local[0]); err == nil && q != local[0] {
		local = append(local, q)
	}
	if is_home_shared {
		ans = append(append(ans, container_home), local...)
	}
	// These are also mounted, even when a distrobox container has a home of its own
	if address.Scheme == "distrobox" || address.Scheme == "toolbox" {
		ans = append(append(ans, local...), "/run/host", "/run/user", "/dev", "/tmp", "/mnt", "/media", "/run/media", "/var/mnt")
	}
	if address.Scheme == "toolbox" { // see initContainerMounts in its source code
		ans = append(ans, "/run/libvirt", "/run/systemd", "/run/udev", "/var/lib/flatpak", "/var/lib/libvirt", "/var/lib/systemd/coredump", "/var/log/journal")
	}
	return
}

// Failing to read the files does not prevent connecting
func send_files(w io.Writer, files []*ssh.CopyInstruction, container_home string, shared []string, report func(error)) error {
	files, skipped := ssh.FilesNotShared(files, container_home, shared)
	for _, err := range skipped {
		report(err)
	}
	var data []byte
	if len(files) > 0 {
		var err error
		if data, err = ssh.CopyArchive(files, report); err != nil {
			report(fmt.Errorf("Failed to read the files to copy with error: %w", err))
		}
	}
	if _, err := fmt.Fprintf(w, "%d\n", len(data)); err != nil {
		return err
	}
	// The script can exit once it has the size, then even writing nothing fails on macOS
	if len(data) == 0 {
		return nil
	}
	_, err := w.Write(data)
	return err
}

// kitten runs itself again, for instance to start the daemon, which does not
// work if it is run by a loader, as happens to one linked against glibc in a
// container with musl and a compatibility layer
func check_kitten(path string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	a, err := os.Stat(exe)
	if err != nil {
		return err
	}
	b, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(a, b) {
		return fmt.Errorf("%s is run by %s", path, exe)
	}
	return nil
}

// Returns an error only if nothing was sent
func send_kitten(w io.Writer, spec string) error {
	kind, platform, _ := strings.Cut(spec, ":")
	os_name, machine, _ := strings.Cut(platform, ":")
	arch, found := go_architectures[machine]
	if os_name != "Linux" || !found {
		return fmt.Errorf("Domains are not supported in containers with the operating system: %s %s", os_name, machine)
	}
	path, id := "", ""
	var err error
	switch kind {
	case own_kitten:
		if runtime.GOOS != "linux" || runtime.GOARCH != arch {
			return fmt.Errorf("The kitten on this computer cannot be used in a container for: %s", arch)
		}
		if path, err = os.Executable(); err == nil {
			id, err = id_of_own_kitten()
		}
	case static_kitten:
		if path, err = download_static_kitten(arch); err == nil {
			id = id_of_static_kitten()
		}
	default:
		err = fmt.Errorf("The container asked for an unknown kitten: %s", kind)
	}
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(w, "%d %s\n", st.Size(), id); err == nil {
		_, _ = io.CopyN(w, f, st.Size())
	}
	return nil // the script reports a failure to receive it
}

func short_hash(x string) string {
	h := sha256.Sum256([]byte(x))
	return hex.EncodeToString(h[:8])
}

// Changes when kitten is updated or built again, even if its version does not change
func id_of_own_kitten() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	st, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	return short_hash(fmt.Sprintf("%s:%d:%d", kitty.VersionString, st.Size(), st.ModTime().UnixNano())), nil
}

func id_of_static_kitten() string {
	return short_hash(kitty.VersionString + ":" + kitty.VCSRevision + ":" + ssh.DomainKittenVersion)
}

// Used by tests, to not download anything
const static_kitten_env_var = "KITTY_DOMAIN_STATIC_KITTEN"

// Returns the path to the downloaded kitten, which is kept until kitty is updated
func download_static_kitten(arch string) (string, error) {
	if path := os.Getenv(static_kitten_env_var); path != "" {
		return path, nil
	}
	dir := filepath.Join(utils.CacheDir(), "static-kittens")
	prefix := "kitten-linux-" + arch
	path := filepath.Join(dir, prefix+"-"+id_of_static_kitten())
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "download-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err = f.Close(); err != nil {
		return "", err
	}
	release := "download/" + ssh.DomainKittenVersion
	if ssh.DomainKittenVersion == "latest" {
		release = "download/v" + kitty.VersionString
	}
	url := fmt.Sprintf("https://github.com/kovidgoyal/kitty/releases/%s/%s", release, prefix)
	if err = utils.DownloadToFile(tmp, url, true, nil, nil); err != nil {
		return "", fmt.Errorf("Failed to download the kitten to use in the container from %s with error: %w", url, err)
	}
	old, err := filepath.Glob(filepath.Join(dir, prefix+"-*"))
	if err != nil {
		return "", err
	}
	if err = os.Rename(tmp, path); err != nil {
		return "", err
	}
	for _, x := range old {
		if x != path {
			_ = os.Remove(x) // from another version of kitty
		}
	}
	return path, nil
}
