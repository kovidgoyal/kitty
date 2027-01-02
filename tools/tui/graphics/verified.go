// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"io"
	"os"

	"github.com/kovidgoyal/kitty/tools/utils/images"
)

// NumOfVerifiedMediaQueries is the number of image ids used by VerifiedMedia.WriteQueries()
const NumOfVerifiedMediaQueries = 2

// Data smaller than this is sent in the escape code, which is faster than creating an object for it
const min_size_for_media = 32 * 1024

// VerifiedMedia transmits image data using shared memory (t=S) or temporary
// files (t=T), if queries found that the terminal supports them and is on the
// same computer, otherwise in the escape codes (t=d). The media that are not
// verified are never used.
type VerifiedMedia struct {
	// The image ids of the queries that have not been replied to, else zero
	memory_id, files_id               uint32
	memory_supported, files_supported bool
	// What the terminal may not have removed, by the id of the query, zero for images
	temp map[uint32]*temp_resource
}

func (self *VerifiedMedia) with_memory(gc *GraphicsCommand, data []byte, id uint32) ([]byte, error) {
	m, dest, payload, err := gc.CreateSharedMemory("tty-graphics-*", uint64(len(data)), true)
	if err != nil {
		return nil, err
	}
	copy(dest, data)
	r := resource_for(self.temp, id)
	r.mmaps = append(r.mmaps, m)
	return payload, m.Close()
}

func (self *VerifiedMedia) with_file(gc *GraphicsCommand, data []byte, id uint32) (payload []byte, err error) {
	f, err := images.CreateTempInRAM()
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	if payload, err = gc.WriteTemporaryFile(f, data, true); err == nil {
		r := resource_for(self.temp, id)
		r.paths = append(r.paths, f.Name())
	}
	return
}

// WriteQueries writes the queries, which use the NumOfVerifiedMediaQueries
// image ids starting at first_id. A medium that cannot be used here is not queried for.
func (self *VerifiedMedia) WriteQueries(o io.StringWriter, first_id uint32) error {
	self.temp = make(map[uint32]*temp_resource)
	query := func(id uint32, create func(*GraphicsCommand, []byte, uint32) ([]byte, error)) (uint32, error) {
		gc := GraphicsCommand{}
		gc.SetAction(GRT_action_query).SetImageId(id).SetDataWidth(1).SetDataHeight(1).SetFormat(GRT_format_rgb)
		payload, err := create(&gc, []byte{1, 2, 3}, id)
		if err != nil {
			// not available on this computer
			return 0, nil
		}
		return id, gc.WriteWithPayloadTo(o, payload)
	}
	var err error
	if self.memory_id, err = query(first_id, self.with_memory); err == nil {
		self.files_id, err = query(first_id+1, self.with_file)
	}
	return err
}

// HandleResponse returns true if gc is the reply to one of the queries
func (self *VerifiedMedia) HandleResponse(gc *GraphicsCommand) bool {
	id := gc.ImageId()
	ok := gc.ResponseMessage() == "OK"
	switch {
	case id == 0:
		return false
	case id == self.memory_id:
		self.memory_id, self.memory_supported = 0, ok
	case id == self.files_id:
		self.files_id, self.files_supported = 0, ok
	default:
		return false
	}
	if r := self.temp[id]; r != nil {
		// the terminal removed it, if it supports it
		r.remove()
		delete(self.temp, id)
	}
	return true
}

// Transmit returns the escape codes of the command with the data, which must
// not be compressed, using the best medium that the terminal supports
func (self *VerifiedMedia) Transmit(gc GraphicsCommand, data []byte) string {
	if len(data) >= min_size_for_media {
		if self.memory_supported {
			c := gc
			if payload, err := self.with_memory(&c, data, 0); err == nil {
				return c.AsAPC(payload)
			}
		}
		if self.files_supported {
			c := gc
			if payload, err := self.with_file(&c, data, 0); err == nil {
				return c.AsAPC(payload)
			}
		}
	}
	return gc.AsAPC(data)
}

// Cleanup removes whatever the terminal did not remove, call it when done
func (self *VerifiedMedia) Cleanup() {
	for _, r := range self.temp {
		r.remove()
	}
	clear(self.temp)
}
