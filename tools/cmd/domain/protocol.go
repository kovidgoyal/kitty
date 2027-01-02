// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kovidgoyal/kitty/kittens/ssh"
	"io"
	"net"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// kitty has one connection to the daemon of a domain, the control connection.
// The messages on it are JSON objects, each preceded by its length as a 32 bit
// big endian integer. kitty sends requests and the daemon answers each with a
// response that has the id of the request. The daemon also sends events, which
// have no id.
//
// The input and output of every window use a socket of their own, on which
// there are only the raw bytes. kitty creates a pair of connected sockets and
// sends one of them with the request to create or attach to the window, as
// ancillary data. The daemon closes it when the window is no longer attached,
// having first sent an event on the control connection if the reason is
// anything other than kitty having asked for it.

// Changed only when a client cannot talk to the daemon at all, everything
// else is negotiated with features. The hello, list, kill and upgrade commands must keep
// working for all versions, as a daemon keeps running when kitty is updated.
//
// kitty and the daemon it talks to can be of different versions, especially for domains
// on other computers. So add features and fields that can be ignored instead of changing
// the version. If it has to be changed, the daemon must continue to accept clients using
// the previous one, and kitty must be able to fall back to it.
const protocol_version = 2

// The optional parts of the protocol this daemon has
var features = []string{feature_layouts, feature_read_only}

// The set-layout and get-layouts commands
const feature_layouts = "layouts"

// See AttachArgs.ReadOnly
const feature_read_only = "read-only"

const max_message_size = 64 * 1024 * 1024

// The largest value of SetLayoutArgs.Layout
const max_layout_size = 1024 * 1024

// The most file descriptors received and not yet used by a request
const max_pending_fds = 16

type error_code string

const (
	err_failed          error_code = "failed"
	err_unknown_command error_code = "unknown-command"
	err_bad_request     error_code = "bad-request"
	err_no_such_window  error_code = "no-such-window"
	// Another client controls the group, see AttachArgs.TakeControl
	err_controlled_elsewhere error_code = "controlled-elsewhere"
	err_bad_version          error_code = "bad-version"
	// See UpgradeArgs.OnlyIfConvenient
	err_not_convenient error_code = "not-convenient"
)

type ProtocolError struct {
	Code    error_code `json:"code"`
	Message string     `json:"message"`
}

func (e *ProtocolError) Error() string { return e.Message }

func protocol_error(code error_code, format string, args ...any) *ProtocolError {
	return &ProtocolError{code, fmt.Sprintf(format, args...)}
}

type request struct {
	Id   uint64          `json:"id"`
	Cmd  string          `json:"cmd"`
	Args json.RawMessage `json:"args,omitempty"`
}

// A response, or an event if it has the name of one
type message struct {
	Id     uint64          `json:"id,omitempty"`
	Event  string          `json:"event,omitempty"`
	Error  *ProtocolError  `json:"error,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

const (
	// The program of a window ended, the data is an exited_event
	event_exited = "exited"
	// Another client took control of a group, the data is a control_lost_event
	event_control_lost = "control-lost"
	// The processes in an attached window changed, the data is a process_info_event
	event_process_info = "process-info"
	// A program in a window the client is attached to sent a remote control
	// command, the data is a remote_control_event. Every one must be answered using
	// the remote-control-response command, in the order they were sent.
	event_remote_control = "remote-control"
	// The program will not send any more commands or read their responses, the data is a remote_control_closed_event
	event_remote_control_closed = "remote-control-closed"
)

type remote_control_event struct {
	// Identifies the connection of the program, which can send several commands
	Connection uint64 `json:"connection"`
	// The window the program is running in
	Uid string `json:"uid"`
	// As in the escape code used for remote control
	Command string `json:"command"`
}

type remote_control_closed_event struct {
	Connection uint64 `json:"connection"`
}

type RemoteControlResponseArgs struct {
	Connection uint64 `json:"connection"`
	// What to send to the program, if anything
	Data string `json:"data,omitempty"`
	// Set when this is for the oldest command that has not been handled yet,
	// otherwise it is for one that was pending
	Handled bool `json:"handled,omitempty"`
	// There will be another response for the command, later
	Pending bool `json:"pending,omitempty"`
}

// What a client that controls a window needs to decrypt what programs send it
type RemoteControlInfo struct {
	// That for KITTY_PUBLIC_KEY, which is the same for all programs in the group. Other
	// groups have others, as different clients can control them and neither knows
	// what was already used with the other one.
	PrivateKey []byte `json:"private_key"`
	// The time since when the client controls the group, in nanoseconds since the epoch. Anything encrypted
	// before that was meant for another client, so using it now could be a replay attack.
	ControlledSince int64 `json:"controlled_since"`
}

type exited_event struct {
	Uid        string `json:"uid"`
	ExitStatus int    `json:"exit_status"`
}

type control_lost_event struct {
	Group string `json:"group"`
}

type ProcessInfo struct {
	Pid     int      `json:"pid"`
	Cmdline []string `json:"cmdline"`
	Cwd     string   `json:"cwd"`
}

type process_info_event struct {
	Uid string `json:"uid"`
	// The process that was started in the window
	Root ProcessInfo `json:"root"`
	// The other process groups using the terminal are in the background. Sorted by pid.
	Foreground []ProcessInfo `json:"foreground"`
	Background []ProcessInfo `json:"background"`
}

// The first request on a connection
type HelloArgs struct {
	Version int `json:"version"`
	// The pid of the client, to tell the user what controls a group
	Pid int `json:"pid"`
	// The client is on another computer, so send it the data of images that
	// programs transmit using files and shared memory
	InlineImages bool `json:"inline_images,omitempty"`
	// Random, the same for all connections of a client. A new connection
	// replaces an older one of the same client, as it can take a long time to
	// notice that a connection to another computer no longer works.
	ClientId string `json:"client_id,omitempty"`
	// The client uses the acknowledge-exit command when it gets the event for
	// the end of a program. Until then the window is kept, as it is not known if the event arrived.
	AcknowledgesExits bool `json:"acknowledges_exits,omitempty"`
}

type HelloResult struct {
	Version  int      `json:"version"`
	Features []string `json:"features"`
	Address  string   `json:"address"`
	Pid      int      `json:"pid"`
	// The version of kitty the daemon is from
	KittyVersion [3]int `json:"kitty_version"`
	// How many times the upgrade command has succeeded
	Upgrades int `json:"upgrades"`
}

// Replace the daemon with that of another version of kitty, keeping all the
// programs running. Can be used without the hello command. There is a response
// only if this fails, in which case the daemon continues as before, otherwise the connections of all
// clients are closed and they can connect again.
type UpgradeArgs struct {
	// The path to the kitten to use
	Exe string `json:"exe"`
	// The version of kitty it is from
	KittyVersion [3]int `json:"kitty_version"`
	// Refuse if it is not newer or there are other clients
	OnlyIfConvenient bool `json:"only_if_convenient"`
}

type WindowSize struct {
	Columns uint16 `json:"columns"`
	Lines   uint16 `json:"lines"`
	// In pixels, zero if unknown
	Width  uint16 `json:"width"`
	Height uint16 `json:"height"`
}

// What is needed to answer the queries of programs like the terminal of the
// last client did, while there is none
type TerminalInfo struct {
	// The configured colors as 0xRRGGBB. The keys are the names used by OSC 21
	// and the numbers from 0 to 255. A color that is null is not set.
	Colors map[string]*uint32 `json:"colors,omitempty"`
	// The reply to CSI c, without the CSI
	DA1 string `json:"da1,omitempty"`
	// The reply to CSI ? 996 n, without the CSI
	ColorScheme string `json:"color_scheme,omitempty"`
	// The values of the terminfo capabilities for XTGETTCAP, those that are
	// boolean and true have an empty value
	Capabilities map[string]string `json:"capabilities,omitempty"`
	// The optional escape code protocols the client supports, of those that the
	// daemon has to know about. A protocol that is not listed is not supported,
	// which is also the case for clients that do not send the list. The daemon
	// must not tell programs that such a protocol is supported when answering
	// queries, or use it in the state it sends to such a client.
	Protocols []string `json:"protocols,omitempty"`
	// Whether the user blocks the unverified transmission media of the
	// graphics protocol, see harden_graphics_protocol in kitty.conf. If it is
	// not sent they are blocked, so that the option can be removed from kitty
	// once they are always blocked. See blocks_unverified_images()
	HardenGraphicsProtocol *bool `json:"harden_graphics_protocol,omitempty"`
}

func (t *TerminalInfo) blocks_unverified_images() bool {
	return t.HardenGraphicsProtocol == nil || *t.HardenGraphicsProtocol
}

// Needs the socket for the window as ancillary data
type NewWindowArgs struct {
	Group string   `json:"group"`
	Argv  []string `json:"argv"`
	// Before the client changed it to integrate with shells and the like. The
	// daemon does not use it, it is for clients that attach later.
	UnmodifiedArgv []string `json:"unmodified_argv,omitempty"`
	// The full environment of the program, as KEY=VALUE. The daemon sets the
	// variables that are for communicating with kitty, see remote_control.go.
	Env        []string   `json:"env"`
	Cwd        string     `json:"cwd"`
	Size       WindowSize `json:"size"`
	Scrollback uint       `json:"scrollback"`
	// The maximum size in bytes of the history of lines that no longer fit in
	// the scrollback, zero for none. See scrollback_pager_history_size in kitty.conf.
	PagerHistorySize  uint         `json:"pager_history_size,omitempty"`
	CloseOnChildDeath bool         `json:"close_on_child_death"`
	Terminal          TerminalInfo `json:"terminal"`
	TakeControl       bool         `json:"take_control"`
	// Run the program in the working directory of a process in another window, instead of in Cwd
	CwdFrom *CwdFrom `json:"cwd_from,omitempty"`
	// When not null, the program reads this instead of the input from the client
	Stdin []byte `json:"stdin,omitempty"`
	// Set when the client is on another computer and so does not know what can be run here
	Remote *RemoteArgs `json:"remote,omitempty"`
	// Set when remote control by the program is limited by passwords only this
	// client knows. It is told to clients that attach later, so that they do not
	// allow more because of not knowing that. The daemon does not use it.
	RemoteControlRestricted bool `json:"remote_control_restricted,omitempty"`
	// Put in the private commands sent to the client, which rejects those
	// without it, so that programs cannot use them. Up to 64 letters and digits.
	ImageCommandToken string `json:"image_command_token,omitempty"`
}

// Makes the other arguments relative to the environment of the daemon. Env has
// only the changes to it, those without an = remove the variable. When Argv is
// empty the login shell of the user is run. An empty Cwd is the home directory.
type RemoteArgs struct {
	// The value of the shell_integration option of the client or of its settings for the domain, for shells
	ShellIntegration string `json:"shell_integration"`
	// The shell to use instead of the login shell of the user
	LoginShell string `json:"login_shell,omitempty"`
	// Changes to the environment of the daemon, those in NewWindowArgs.Env take precedence
	DomainEnv []ssh.DomainEnvVar `json:"domain_env,omitempty"`
	// The directory to use when Cwd is empty, ignored if it is not a directory
	DefaultCwd string `json:"default_cwd,omitempty"`
	// Run a shell in the window once the program ends
	Hold bool `json:"hold"`
	// A command for the login shell to run when it starts
	StartupCommand []string `json:"startup_command,omitempty"`
}

type CwdFrom struct {
	Uid string `json:"uid"`
	// One of: root, oldest or anything else for the newest foreground process
	Process string `json:"process"`
}

type NewWindowResult struct {
	Uid           string             `json:"uid"`
	Pid           int                `json:"pid"`
	RemoteControl *RemoteControlInfo `json:"remote_control,omitempty"`
}

// Needs the socket for the window as ancillary data. The first thing sent on it
// is the state of the window.
type AttachArgs struct {
	Uid      string       `json:"uid"`
	Size     WindowSize   `json:"size"`
	Terminal TerminalInfo `json:"terminal"`
	// Whether the client had been attached to the window before, so that its
	// screen has to be reset first
	Reset bool `json:"reset"`
	// Attach even if another client controls the group of the window, which
	// is then detached from all the windows in the group
	TakeControl bool `json:"take_control"`
	// See the output of the program without being able to change anything, no
	// matter which client controls the group. The other arguments that
	// describe the client are ignored, the window keeps the size it has. When that changes the
	// daemon closes the socket, the client then has to attach again.
	ReadOnly bool `json:"read_only,omitempty"`
	// As in NewWindowArgs, also used when ReadOnly
	ImageCommandToken string `json:"image_command_token,omitempty"`
}

// Whether token can be put in an escape code
func is_valid_image_command_token(token string) bool {
	return len(token) <= 64 && strings.IndexFunc(token, func(r rune) bool {
		return !('0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z')
	}) < 0
}

type AttachResult struct {
	Pid int `json:"pid"`
	// The environment as in NewWindowArgs
	Env []string `json:"env"`
	// Set when the program ended while the window was not attached. Its final
	// state is sent, after which the daemon closes the socket.
	ExitStatus *int `json:"exit_status,omitempty"`
	// Whether the run-again command can be used, it takes AttachArgs and returns
	// AttachResult. The window keeps its uid.
	CanRunAgain bool `json:"can_run_again,omitempty"`
	// The number of bytes the state of the window needs, to estimate how long it takes to receive
	StateSize int `json:"state_size"`
	// The size the state is for, only when attaching with ReadOnly
	Size *WindowSize `json:"size,omitempty"`
	// Not present when attaching with ReadOnly
	RemoteControl *RemoteControlInfo `json:"remote_control,omitempty"`
	// As in NewWindowArgs
	RemoteControlRestricted bool `json:"remote_control_restricted,omitempty"`
}

type ResizeArgs struct {
	Uid  string     `json:"uid"`
	Size WindowSize `json:"size"`
	// Send the state of the window again, as after attaching with Reset. Needed when
	// the screen of the client can have been resized before it parsed the state it
	// was sent on attaching, which is correct only for a screen of the size it was sent for.
	SendState bool `json:"send_state,omitempty"`
}

type SetTerminalArgs struct {
	Uid      string       `json:"uid"`
	Terminal TerminalInfo `json:"terminal"`
}

// A key that can cause the terminal to send a signal, such as Ctrl+C
type SignalKeyArgs struct {
	Uid string `json:"uid"`
	Key byte   `json:"key"`
}

// Send signals, such as SIGTERM, to the foreground process
type SignalArgs struct {
	Uid     string   `json:"uid"`
	Signals []string `json:"signals"`
}

// For detach, reset-termios and kill. Detaching also works for windows attached to with ReadOnly. Killing the window hangs up its program, or forgets the
// window if the program ended already. reset-termios is sent when the user resets the terminal, so it also allows the t=f, t=t and t=s media of the graphics
// protocol again, if they were blocked because loading with them failed too often. Programs must not be able to cause it.
type WindowArgs struct {
	Uid string `json:"uid"`
}

type KillArgs struct {
	Uid string `json:"uid"`
	// Fail if another client controls the group, which the client might not know
	UnlessControlledElsewhere bool `json:"unless_controlled_elsewhere,omitempty"`
}

// How some of the windows of a group are arranged. Clients store one of these
// for each of their OS windows, so that the windows can be arranged like that
// again after detaching from them.
type Layout struct {
	// Chosen by the client, a new layout replaces the one with the same id
	Id string `json:"id"`
	// The windows it is for. A window has only one layout, the last that was
	// set for it. A layout is removed when there are no windows left that it is for.
	Uids []string `json:"uids"`
	// Defined by the client, the daemon does not look at it
	Layout string `json:"layout"`
}

// Refused when another client controls the group
type SetLayoutArgs struct {
	Group string `json:"group"`
	Layout
}

type GetLayoutsArgs struct {
	Group string `json:"group"`
}

type GetLayoutsResult struct {
	// The one that was changed last is last
	Layouts []Layout `json:"layouts"`
}

type ListResult struct {
	Groups []GroupInfo `json:"groups"`
}

type GroupInfo struct {
	Name string `json:"name"`
	// The pid of the client that controls the group, zero if there is none
	ControlledBy int `json:"controlled_by"`
	// Whether that is the client that asked, based on the id of the client
	IsOurs  bool         `json:"is_ours,omitempty"`
	Windows []WindowInfo `json:"windows"`
	// Only present in the output of kitten domain ls
	Layouts []Layout `json:"layouts,omitempty"`
}

type WindowInfo struct {
	Uid            string   `json:"uid"`
	Argv           []string `json:"argv"`
	UnmodifiedArgv []string `json:"unmodified_argv,omitempty"`
	Cwd            string   `json:"cwd"`
	Pid            int      `json:"pid"`
	Title          string   `json:"title"`
	Attached       bool     `json:"attached"`
	// How many clients are attached with ReadOnly
	Viewers    int        `json:"viewers,omitempty"`
	Size       WindowSize `json:"size"`
	ExitStatus *int       `json:"exit_status,omitempty"`
	// Only present in the output of kitten domain ls, never sent by the daemon.
	// Whether kitty on this computer allows it to use remote control, see
	// launch --allow-remote-control.
	AllowsRemoteControl bool `json:"allows_remote_control,omitempty"`
}

func encode_message(v any) ([]byte, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(payload) > max_message_size {
		return nil, fmt.Errorf("The message is too large: %d bytes", len(payload))
	}
	return append(binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(payload)), uint32(len(payload))), payload...), nil
}

// Reads from a UNIX socket, keeping the file descriptors that are received,
// which arrive no later than the first byte of the message they were sent with
type fd_reader struct {
	conn *net.UnixConn
	oob  []byte
	mu   sync.Mutex
	fds  []int
}

func (r *fd_reader) Read(p []byte) (int, error) {
	if r.oob == nil {
		r.oob = make([]byte, unix.CmsgSpace(max_pending_fds*4))
	}
	// Go sets the close on exec flag on the received file descriptors
	n, oobn, flags, _, err := r.conn.ReadMsgUnix(p, r.oob)
	if oobn > 0 {
		if perr := r.add_fds(r.oob[:oobn]); perr != nil && err == nil {
			err = perr
		}
	}
	if err == nil && flags&unix.MSG_CTRUNC != 0 {
		err = errors.New("Too many file descriptors were received at once")
	}
	if n == 0 && err == nil && len(p) > 0 {
		err = io.EOF
	}
	return n, err
}

func (r *fd_reader) add_fds(oob []byte) error {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range msgs {
		if fds, err := unix.ParseUnixRights(&m); err == nil {
			r.fds = append(r.fds, fds...)
		}
	}
	if len(r.fds) > max_pending_fds {
		return errors.New("Too many file descriptors were received")
	}
	return nil
}

// The oldest file descriptor that was received, as a socket
func (r *fd_reader) take_socket() (*net.UnixConn, error) {
	r.mu.Lock()
	if len(r.fds) == 0 {
		r.mu.Unlock()
		return nil, errors.New("No socket for the window was sent with the request")
	}
	fd := r.fds[0]
	r.fds = r.fds[1:]
	r.mu.Unlock()
	return socket_from_fd(fd)
}

func (r *fd_reader) has_fds() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.fds) > 0
}

// Takes ownership of fd
func socket_from_fd(fd int) (*net.UnixConn, error) {
	f := os.NewFile(uintptr(fd), "window-socket")
	defer func() { _ = f.Close() }()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, fmt.Errorf("The file descriptor for the window is not a socket: %w", err)
	}
	if ans, ok := c.(*net.UnixConn); ok {
		return ans, nil
	}
	_ = c.Close()
	return nil, errors.New("The file descriptor for the window is not a UNIX socket")
}

func (r *fd_reader) close_fds() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, fd := range r.fds {
		_ = unix.Close(fd)
	}
	r.fds = nil
}

// Whether the process at the other end of the socket is run by this user. Both
// the daemon and its clients check, as anyone can listen on an abstract socket.
func check_peer(conn *net.UnixConn) error {
	uid, err := utils.UidOfPeer(conn)
	if err != nil {
		return err
	}
	if uid != os.Geteuid() {
		return fmt.Errorf("The process at the other end of the socket is run by another user, with the uid: %d", uid)
	}
	return nil
}

func read_message(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	sz := binary.BigEndian.Uint32(hdr[:])
	if sz > max_message_size {
		return fmt.Errorf("The message is too large: %d bytes", sz)
	}
	payload := make([]byte, sz)
	if _, err := io.ReadFull(r, payload); err != nil {
		return err
	}
	return json.Unmarshal(payload, v)
}
