// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package loop

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
)

var _ = fmt.Print

// The OSC code used to ask the terminal to open URLs in response to user
// input, see docs/open-url-protocol.rst
const OPEN_URL_CODE = 5525

// QueryOpenURLSupport asks the terminal whether it can open URLs for the
// program, use ParseOpenURLResponse() to handle the reply. id is an identifier
// as for IsValidActivationTokenId(). Send a query to which all terminals reply,
// such as with QueryCapabilities(), after it, if its reply arrives first, the
// terminal does not support opening URLs.
func (self *Loop) QueryOpenURLSupport(id string) error {
	if !IsValidActivationTokenId(id) {
		return fmt.Errorf("invalid open URL request identifier: %#v", id)
	}
	self.QueueWriteString(fmt.Sprintf("\x1b]%d;i=%s:p=?\x1b\\", OPEN_URL_CODE, id))
	return nil
}

// OpenURLRequest asks the terminal to open a URL as if the user had clicked on
// a hyperlink to it
type OpenURLRequest struct {
	// The identifier of the request, as for IsValidActivationTokenId(), use a
	// different one for every request
	Id string
	// The serial of the key or mouse button press or release by the user the
	// request is in response to, see KeyEvent.Serial and MouseEvent.Serial
	Serial uint32
	URL    string
	// The text of the link as shown to the user, if any
	Text string
}

// RequestOpenURL asks the terminal to open a URL, use ParseOpenURLResponse()
// to handle the reply. The request includes the machine id of this machine, so
// that the terminal knows whether file URLs are on its machine.
func (self *Loop) RequestOpenURL(r OpenURLRequest) error {
	ec, err := open_url_escape_code(r, effective_machine_id(""))
	if err == nil {
		self.QueueWriteString(ec)
	}
	return err
}

// The escape code of a request, machine_id is as sent in the request, empty
// to not send it
func open_url_escape_code(r OpenURLRequest, machine_id string) (string, error) {
	if !IsValidActivationTokenId(r.Id) {
		return "", fmt.Errorf("invalid open URL request identifier: %#v", r.Id)
	}
	if r.Serial == 0 {
		return "", fmt.Errorf("the terminal did not report the serial of the user input needed to open URLs")
	}
	b := strings.Builder{}
	fmt.Fprintf(&b, "\x1b]%d;i=%s:s=%d", OPEN_URL_CODE, r.Id, r.Serial)
	if r.Text != "" {
		b.WriteString(":t=" + base64.StdEncoding.EncodeToString([]byte(r.Text)))
	}
	if machine_id != "" {
		b.WriteString(":m=" + base64.StdEncoding.EncodeToString([]byte(machine_id)))
	}
	b.WriteString(";" + base64.StdEncoding.EncodeToString([]byte(r.URL)) + "\x1b\\")
	return b.String(), nil
}

// OpenURLResponse is a reply to QueryOpenURLSupport() or RequestOpenURL()
type OpenURLResponse struct {
	Id string
	// Whether this is the reply to a query for support
	IsQueryReply bool
	// For replies to queries, the keys of requests the terminal understands,
	// other than i and p, such as "t" for the text of links. Terminals ignore
	// the keys they do not understand.
	SupportedKeys []string
	// The error code, such as ENOTFOCUSED, empty if the terminal opened the
	// URL. Treat unknown codes as failures, as for the known ones.
	Error string
}

// ParseOpenURLResponse parses raw, the contents of an OSC escape code,
// returning false if it is not a reply to an open URL request. Unknown keys
// are ignored, for forward compatibility.
func ParseOpenURLResponse(raw []byte) (ans OpenURLResponse, ok bool) {
	prefix := fmt.Appendf(nil, "%d;", OPEN_URL_CODE)
	if !bytes.HasPrefix(raw, prefix) {
		return
	}
	metadata, payload, _ := strings.Cut(string(raw[len(prefix):]), ";")
	for item := range strings.SplitSeq(metadata, ":") {
		k, v, found := strings.Cut(item, "=")
		if !found {
			return ans, false
		}
		switch k {
		case "i":
			ans.Id = v
		case "e":
			ans.Error = v
		case "p":
			ans.IsQueryReply = v == "?"
		}
	}
	if ans.Id == "" {
		return ans, false
	}
	if ans.Error != "" {
		return ans, !ans.IsQueryReply
	}
	if ans.IsQueryReply {
		// The payload describes what the terminal supports, as key=value pairs
		for item := range strings.SplitSeq(payload, ":") {
			if k, v, found := strings.Cut(item, "="); found && k == "k" && v != "" {
				ans.SupportedKeys = strings.Split(v, ",")
			}
		}
		return ans, true
	}
	return ans, payload == "ok"
}
