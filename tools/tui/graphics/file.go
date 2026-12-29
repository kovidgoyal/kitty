// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"crypto/rand"
	"fmt"
	"os"

	shm "github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/utils/machine_id"
	"golang.org/x/sys/unix"
)

// The files of t=T and the shared memory objects of t=S start with a header of token_marker, padded with NUL bytes to
// token_marker_size, followed by a random token, see the graphics protocol specification
const (
	token_marker      = "tty-graphics-protocol"
	token_marker_size = 48
	token_header_size = token_marker_size + 16
)

// A header with a new token
func new_token_header() ([]byte, error) {
	header := make([]byte, token_header_size)
	copy(header, token_marker)
	if _, err := rand.Read(header[token_marker_size:]); err != nil {
		return nil, fmt.Errorf("Failed to generate a token with error: %w", err)
	}
	return header, nil
}

// The payload of a t=T or t=S command for the file or object name that starts with header
func token_payload(header []byte, name string) []byte {
	return fmt.Appendf(nil, "%x:%s", header[token_marker_size:], name)
}

// The payload of a t=F command for the file at path: the metadata of the file
// followed by the system id and path, see the graphics protocol specification
func VerifiedFilePayload(path string) ([]byte, error) {
	var s unix.Stat_t
	if err := unix.Stat(path, &s); err != nil {
		return nil, fmt.Errorf("Failed to stat: %s with error: %w", path, err)
	}
	// terminals refuse these, as such values are too easy to guess
	if unix.TimespecToNsec(s.Ctim) == 0 || s.Ino == 0 {
		return nil, fmt.Errorf("The change time or file id of %s are not available", path)
	}
	system_id, err := machine_id.SystemId()
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "%d:%d:%d:%d:%s:%s", s.Size, unix.TimespecToNsec(s.Mtim), unix.TimespecToNsec(s.Ctim), uint64(s.Ino), system_id, path), nil
}

// Set the transmission medium of this command to the file at path and return
// the payload of the command. verified is whether the terminal supports t=F,
// otherwise, or if the metadata of the file or the system id is not available, t=f is used.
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

// Write data to the new temporary file f, for the terminal to read and remove, and set the transmission medium and
// data size of this command for it. verified is whether the terminal supports t=T, otherwise t=t is used. Returns the
// payload of the command.
func (self *GraphicsCommand) WriteTemporaryFile(f *os.File, data []byte, verified bool) (payload []byte, err error) {
	t, payload := GRT_transmission_tempfile, []byte(f.Name())
	if verified {
		header, err := new_token_header()
		if err != nil {
			return nil, err
		}
		if _, err = f.Write(header); err != nil {
			return nil, fmt.Errorf("Failed to write to the temporary file: %s with error: %w", f.Name(), err)
		}
		t, payload = GRT_transmission_verified_tempfile, token_payload(header, f.Name())
	}
	if _, err = f.Write(data); err != nil {
		return nil, fmt.Errorf("Failed to write to the temporary file: %s with error: %w", f.Name(), err)
	}
	self.SetTransmission(t).SetDataSize(uint64(len(data)))
	return payload, nil
}

// Create a shared memory object for transmitting size bytes of image data and set the transmission medium and data size
// of this command for it. verified is whether the terminal supports t=S, otherwise t=s is used. Returns the object, the
// part of it that the data must be written to and the payload of the command. The terminal unlinks the object after
// reading it, the caller has to close it.
func (self *GraphicsCommand) CreateSharedMemory(pattern string, size uint64, verified bool) (m shm.MMap, data, payload []byte, err error) {
	var header []byte
	if verified {
		if header, err = new_token_header(); err != nil {
			return nil, nil, nil, err
		}
	}
	if m, err = shm.CreateTemp(pattern, uint64(len(header))+size); err != nil {
		return nil, nil, nil, err
	}
	// the object can be larger than asked for, on macOS
	data = m.Slice()[len(header):][:size]
	copy(m.Slice(), header)
	self.SetDataSize(size)
	if verified {
		self.SetTransmission(GRT_transmission_verified_sharedmem)
		payload = token_payload(header, m.Name())
	} else {
		self.SetTransmission(GRT_transmission_sharedmem)
		payload = []byte(m.Name())
	}
	return
}
