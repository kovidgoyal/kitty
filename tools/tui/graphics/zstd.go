// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"io"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

// The values of the o key that must be supported to use zstd, as which of them
// is used depends on the image
var zstd_compressions = [...]GRT_o{GRT_compression_zstd, GRT_compression_zstd_planar}

// The action of the feature queries, transmission
const zstd_query_action = 't'

// ZstdSupport finds out, using feature queries, whether the terminal supports
// zstd compressed image data. Until it has replied, and if it never does, it
// is taken to not support it. Set GraphicsCommand.UseZstd to Supported().
type ZstdSupport struct {
	// The image ids of the queries that have not been replied to, else zero
	ids       [len(zstd_compressions)]uint32
	supported [len(zstd_compressions)]bool
}

// NumOfZstdQueries is the number of image ids used by WriteQueries()
const NumOfZstdQueries = uint32(len(zstd_compressions))

// WriteQueries writes the queries, which use the NumOfZstdQueries image ids
// starting at first_id. template is used for any wrapping of the escape codes.
func (self *ZstdSupport) WriteQueries(o io.StringWriter, template GraphicsCommand, first_id uint32) (err error) {
	*self = ZstdSupport{}
	for i, compression := range zstd_compressions {
		g := template
		self.ids[i] = first_id + uint32(i)
		g.SetAction(GRT_action_query).SetImageId(self.ids[i]).SetCompression(compression)
		g.e = zstd_query_action
		if err = g.WriteWithPayloadTo(o, nil); err != nil {
			return
		}
	}
	return
}

func (self *ZstdSupport) WriteQueriesToLoop(lp *loop.Loop, template GraphicsCommand, first_id uint32) error {
	return self.WriteQueries(&loop_io_writer{lp}, template, first_id)
}

// HandleResponse returns true if gc is the reply to one of the queries
func (self *ZstdSupport) HandleResponse(gc *GraphicsCommand) bool {
	id := gc.ImageId()
	for i, q := range self.ids {
		if q != 0 && q == id {
			self.ids[i] = 0
			// a terminal that does not support feature queries replies without e
			self.supported[i] = gc.ResponseMessage() == "OK" && gc.e == zstd_query_action && gc.o == zstd_compressions[i]
			return true
		}
	}
	return false
}

func (self *ZstdSupport) Supported() bool {
	for _, x := range self.supported {
		if !x {
			return false
		}
	}
	return true
}

// The number of bytes per pixel of payload if it is to be compressed with zstd,
// which requires it to be exactly the pixels of the image, else zero
func (self *GraphicsCommand) zstd_channels(payload []byte) (channels int) {
	if !self.UseZstd || self.t != GRT_transmission_direct {
		return 0
	}
	switch self.f {
	case GRT_format_rgba:
		channels = 4
	case GRT_format_rgb:
		channels = 3
	case GRT_format_indexed:
		channels = 1
	case GRT_format_indexed_alpha:
		channels = 2
	}
	if uint64(len(payload)) != self.s*self.v*uint64(channels) {
		return 0
	}
	return
}

// Returns GRT_compression_none if compressing does not make data smaller
func compress_with_zstd(data []byte, width, channels int) (GRT_o, []byte) {
	compressed, encoding, ok := pixelzstd.Compress(data, width, channels, pixelzstd.Default)
	switch {
	case !ok:
		return GRT_compression_none, nil
	case encoding == pixelzstd.Planar:
		return GRT_compression_zstd_planar, compressed
	}
	return GRT_compression_zstd, compressed
}
