// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"slices"
	"strings"
)

// The data of the images that WriteStateDeferringImages() transmitted blank, as
// private commands, which are parsed after the state it returned. The output of
// the program can be parsed between them, as long as they are between escape
// codes and characters, and the remaining data of an image is parsed before any
// command in the output that uses it, see Use().
type DeferredImageData struct {
	images []*deferred_image
	// Whether the first transfer of the first image is partly taken
	is_partial bool
}

type deferred_image struct {
	gm            *graphics_manager
	internal_id   uint64
	root_frame_id uint32
	// Each is the chunks of a transmission
	transfers [][]string
}

// An image whose data or animation commands have used
type ImageAccess struct {
	gm          *graphics_manager
	internal_id uint64
}

func (self *graphics_manager) note_access(img *graphics_image) {
	if !slices.Contains(self.accessed, img.internal_id) {
		self.accessed = append(self.accessed, img.internal_id)
	}
}

// The images that commands have used since the last call
func (s *Screen) TakeImageAccesses() (ans []ImageAccess) {
	for _, gm := range []*graphics_manager{s.main_grman, s.alt_grman} {
		for _, id := range gm.accessed {
			ans = append(ans, ImageAccess{gm, id})
		}
		gm.accessed = gm.accessed[:0]
	}
	return
}

func (d *DeferredImageData) IsEmpty() bool { return d == nil || len(d.images) == 0 }

// The number of bytes that are yet to be taken
func (d *DeferredImageData) Size() (ans int) {
	if d != nil {
		for _, img := range d.images {
			for _, transfer := range img.transfers {
				for _, chunk := range transfer {
					ans += len(chunk)
				}
			}
		}
	}
	return
}

// Take the next chunk of the first image
func (d *DeferredImageData) take_chunk(sb *strings.Builder) {
	img := d.images[0]
	sb.WriteString(img.transfers[0][0])
	img.transfers[0] = img.transfers[0][1:]
	d.is_partial = len(img.transfers[0]) > 0
	if !d.is_partial {
		img.transfers = img.transfers[1:]
		if len(img.transfers) == 0 {
			d.images = d.images[1:]
		}
	}
}

// Whether the image is gone or its data was replaced, so that it needs no more
func (img *deferred_image) is_stale() bool {
	x := img.gm.img_by_internal_id(img.internal_id)
	return x == nil || !x.root_frame_data_loaded || x.root_frame.id != img.root_frame_id
}

// The next commands, at least max_size bytes of them unless there are no more.
// The screen must not have parsed anything that was not given to Use().
func (d *DeferredImageData) Next(max_size int) string {
	var sb strings.Builder
	for !d.IsEmpty() && sb.Len() < max_size {
		if d.images[0].is_stale() {
			d.images, d.is_partial = d.images[1:], false
			continue
		}
		d.take_chunk(&sb)
	}
	return sb.String()
}

// The remaining commands for those of the images, to be parsed before the
// commands that used them
func (d *DeferredImageData) Use(accessed []ImageAccess) string {
	if d.IsEmpty() {
		return ""
	}
	is_used := func(img *deferred_image) bool { return slices.Contains(accessed, ImageAccess{img.gm, img.internal_id}) }
	if !slices.ContainsFunc(d.images, is_used) {
		return ""
	}
	var sb strings.Builder
	// a transmission cannot be interrupted by another
	for d.is_partial {
		d.take_chunk(&sb)
	}
	d.images = slices.DeleteFunc(d.images, func(img *deferred_image) bool {
		// whether or not it is stale, as the command that used it can be why
		if !is_used(img) {
			return false
		}
		for _, transfer := range img.transfers {
			for _, chunk := range transfer {
				sb.WriteString(chunk)
			}
		}
		return true
	})
	return sb.String()
}

// All the remaining commands
func (d *DeferredImageData) All() string {
	var sb strings.Builder
	for !d.IsEmpty() {
		d.take_chunk(&sb)
	}
	return sb.String()
}
