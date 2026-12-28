// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// The payload of a t=F command for the file at path: the metadata of the file
// followed by path, see the graphics protocol specification
func VerifiedFilePayload(path string) ([]byte, error) {
	var s unix.Stat_t
	if err := unix.Stat(path, &s); err != nil {
		return nil, fmt.Errorf("Failed to stat: %s with error: %w", path, err)
	}
	// terminals refuse these, as such values are too easy to guess
	if unix.TimespecToNsec(s.Ctim) == 0 || s.Ino == 0 {
		return nil, fmt.Errorf("The change time or file id of %s are not available", path)
	}
	return fmt.Appendf(nil, "%d:%d:%d:%d:%s", s.Size, unix.TimespecToNsec(s.Mtim), unix.TimespecToNsec(s.Ctim), uint64(s.Ino), path), nil
}

// Set the transmission medium of this command to the file at path and return
// the payload of the command. verified is whether the terminal supports t=F,
// otherwise, or if the metadata of the file is not available, t=f is used.
func (self *GraphicsCommand) SetFile(path string, verified bool) []byte {
	if verified {
		if payload, err := VerifiedFilePayload(path); err == nil {
			self.SetTransmission(GRT_transmission_verified_file)
			return payload
		}
	}
	self.SetTransmission(GRT_transmission_file)
	return []byte(path)
}
