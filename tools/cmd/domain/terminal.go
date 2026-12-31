// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"strconv"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The most titles kept by the title stack
const max_title_stack = 256

// What the Screen leaves to the terminal it is in: the title and the replies
// to some queries. The replies are only used while no client is attached, see
// reply_writer. Its fields are guarded by the mutex of the window.
type screen_host struct {
	*vt.Screen
	title, icon string
	title_stack []string
	// Of the last client
	terminal TerminalInfo
}

func (h *screen_host) set_terminal(t *TerminalInfo) {
	apply_colors(&h.ColorProfile, t.Colors)
	q := &h.terminal
	// unlike the rest, what an earlier client supported is of no use
	q.Protocols = t.Protocols
	q.HardenGraphicsProtocol = t.HardenGraphicsProtocol
	h.ImageFilePolicy.RequireVerified = t.blocks_unverified_images()
	if len(t.Colors) > 0 {
		// colors that are not specified do not change
		colors := make(map[string]*uint32, max(len(t.Colors), len(q.Colors)))
		maps.Copy(colors, q.Colors)
		maps.Copy(colors, t.Colors)
		q.Colors = colors
	}
	if t.DA1 != "" {
		q.DA1 = t.DA1
	}
	if t.ColorScheme != "" {
		q.ColorScheme = t.ColorScheme
	}
	if t.Capabilities != nil {
		q.Capabilities = t.Capabilities
	}
}

func (h *screen_host) reply(prefix, payload, suffix string) {
	_, _ = io.WriteString(h.Output, prefix+payload+suffix)
}

// kitty answers DA1 in Python
func (h *screen_host) ReportDeviceAttributes(which uint, start_modifier byte) {
	if which == 0 && start_modifier == 0 {
		h.reply("\x1b[", h.terminal.DA1, "")
	} else {
		h.Screen.ReportDeviceAttributes(which, start_modifier)
	}
}

// kitty answers the query for the color scheme preference in Python
func (h *screen_host) ReportDeviceStatus(which uint, private bool) {
	if which == 996 && private {
		if h.terminal.ColorScheme != "" {
			h.reply("\x1b[", h.terminal.ColorScheme, "")
		}
	} else {
		h.Screen.ReportDeviceStatus(which, private)
	}
}

// kitty answers XTGETTCAP in Python. Capabilities that are not known are
// reported as such, so that programs do not wait for a reply.
func (h *screen_host) RequestCapabilities(kind byte, query []byte) {
	if kind != '+' {
		h.Screen.RequestCapabilities(kind, query)
		return
	}
	for encoded_name := range bytes.SplitSeq(query, []byte{';'}) {
		ans := "0+r" + string(encoded_name)
		if name, err := hex.DecodeString(string(encoded_name)); err == nil {
			if val, found := h.terminal.Capabilities[string(name)]; found {
				ans = "1+r" + string(encoded_name)
				if val != "" {
					ans += "=" + hex.EncodeToString([]byte(val))
				}
			}
		}
		h.reply("\x1bP", ans, "\x1b\\")
	}
}

// Remote control using the terminal, see remote_control.go for using a socket.
// Without an answer programs would wait for a long time.
func (h *screen_host) HandleKittyDCS(kind vt.KittyDCSKind, data []byte) {
	if kind == vt.KittyDCSCmd && rc_command_wants_response(data) {
		h.reply(rc_error_response(rc_error_no_kitty), "", "")
	}
	// Otherwise edit-in-kitty takes the reply to the device attributes query
	// that follows to mean that kitty is too old
	if kind == vt.KittyDCSEdit2 && string(data) == "hello" {
		h.reply("\x1bP", "@kitty-edit2|UNAVAILABLE;", "\x1b\\")
	}
	if kind == vt.KittyDCSDomainConnect && string(data) == "hello" {
		h.reply("\x1bP", connect_protocol_prefix+"UNAVAILABLE;", "\x1b\\")
	}
}

func (h *screen_host) SetTitle(title []byte) { h.title = string(title) }
func (h *screen_host) SetIcon(icon []byte)   { h.icon = string(icon) }

// CSI 22 t and CSI 23 t. As in kitty the icon is ignored.
func (h *screen_host) ManipulateTitleStack(op uint, which uint) {
	if which != 0 && which != 2 {
		return
	}
	switch {
	case op == 23 && len(h.title_stack) > 0:
		last := len(h.title_stack) - 1
		h.title, h.title_stack = h.title_stack[last], h.title_stack[:last]
	case op == 22 && h.title != "":
		if len(h.title_stack) >= max_title_stack {
			h.title_stack = h.title_stack[1:]
		}
		h.title_stack = append(h.title_stack, h.title)
	}
}

// The escape codes that restore the titles
func (h *screen_host) write_titles(b *bytes.Buffer) {
	for _, t := range h.title_stack {
		fmt.Fprintf(b, "\x1b]2;%s\x1b\\\x1b[22;2t", t)
	}
	if h.title != "" || len(h.title_stack) > 0 {
		fmt.Fprintf(b, "\x1b]2;%s\x1b\\", h.title)
	}
	if h.icon != "" {
		fmt.Fprintf(b, "\x1b]1;%s\x1b\\", h.icon)
	}
}

// Make the colors of the terminal of the client the configured colors of the screen
func apply_colors(cp *vt.ColorProfile, colors map[string]*uint32) {
	if len(colors) == 0 {
		return
	}
	c := &cp.Configured
	for name, dest := range map[string]*vt.DynamicColor{
		"foreground": &c.DefaultFG, "background": &c.DefaultBG, "cursor": &c.CursorColor, "cursor_text": &c.CursorTextColor,
		"selection_foreground": &c.HighlightFG, "selection_background": &c.HighlightBG, "visual_bell": &c.VisualBellColor,
	} {
		if val, found := colors[name]; found {
			if val == nil {
				*dest = vt.DynamicColor{Type: vt.COLOR_IS_SPECIAL}
			} else {
				*dest = vt.DynamicColor{Type: vt.COLOR_IS_RGB, RGB: *val & 0xffffff}
			}
		}
	}
	for i := range 256 {
		if val := colors[strconv.Itoa(i)]; val != nil {
			cp.OrigColorTable[i] = *val & 0xffffff
		}
	}
	cp.Resolve()
}
