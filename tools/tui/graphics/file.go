// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"crypto/rand"
	"fmt"

	shm "github.com/kovidgoyal/go-shm/v3"
	"golang.org/x/sys/unix"
)

// The shared memory objects of t=S start with this followed by a random token, see the graphics protocol specification
const (
	shm_marker     = "tty-graphics-protocol\x00"
	shm_token_size = 16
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

// Set the transmission medium of this command to the temporary file at path, which the terminal removes, and return
// the payload of the command. verified is whether the terminal supports t=T, otherwise, or if the metadata of the
// file is not available, t=t is used.
func (self *GraphicsCommand) SetTemporaryFile(path string, verified bool) []byte {
	if verified {
		if payload, err := VerifiedFilePayload(path); err == nil {
			self.SetTransmission(GRT_transmission_verified_tempfile)
			return payload
		}
	}
	self.SetTransmission(GRT_transmission_tempfile)
	return []byte(path)
}

// Create a shared memory object for transmitting size bytes of image data and set the transmission medium, data size
// and data offset of this command for it. verified is whether the terminal supports t=S, otherwise t=s is used.
// Returns the object, the part of it that the data must be written to and the payload of the command. The terminal
// unlinks the object after reading it, the caller has to close it.
func (self *GraphicsCommand) CreateSharedMemory(pattern string, size uint64, verified bool) (m shm.MMap, data, payload []byte, err error) {
	var header []byte
	if verified {
		header = make([]byte, len(shm_marker)+shm_token_size)
		copy(header, shm_marker)
		if _, err = rand.Read(header[len(shm_marker):]); err != nil {
			return nil, nil, nil, fmt.Errorf("Failed to generate a token with error: %w", err)
		}
	}
	if m, err = shm.CreateTemp(pattern, uint64(len(header))+size); err != nil {
		return nil, nil, nil, err
	}
	// the object can be larger than asked for, on macOS
	data = m.Slice()[len(header):][:size]
	copy(m.Slice(), header)
	self.SetDataSize(size).SetDataOffset(uint64(len(header)))
	if verified {
		self.SetTransmission(GRT_transmission_verified_sharedmem)
		payload = fmt.Appendf(nil, "%x:%s", header[len(shm_marker):], m.Name())
	} else {
		self.SetTransmission(GRT_transmission_sharedmem)
		payload = []byte(m.Name())
	}
	return
}
