// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
)

// The checks of graphics commands of the shared tests, see the description in parser_tests.json.

func (st *screen_test_state) check_graphics(step screen_test_step) {
	t := st.t
	t.Helper()
	s := st.s
	msg := st.msg
	if step.Response_code != nil {
		var want *string
		if err := json.Unmarshal(step.Response_code, &want); err != nil {
			t.Fatalf("%s: invalid response_code: %s", msg, err)
		}
		var got *string
		if w := st.out.String(); w != "" {
			_, after, _ := strings.Cut(w, ";")
			code, _, _ := strings.Cut(strings.SplitN(after, "\x1b", 2)[0], ":")
			got = &code
		}
		if !(want == nil && got == nil || want != nil && got != nil && *want == *got) {
			str := func(x *string) string {
				if x == nil {
					return "null"
				}
				return *x
			}
			t.Errorf("%s response_code: expected %s got %s", msg, str(want), str(got))
		}
	}
	if step.Layer_count != nil || step.Layers != nil {
		layers := s.grman.update_layers(deref_or(step.Layers_scrolled_by, s.scrolled_by), 0, -1, -1, 2/float32(s.columns), 2/float32(s.lines), s.columns, s.lines, s.cell_pixel_size(), nil)
		if step.Layer_count != nil && len(layers) != *step.Layer_count {
			t.Errorf("%s layer_count: expected %d got %d", msg, *step.Layer_count, len(layers))
		}
		if step.Layers != nil {
			st.check_layers(step.Layers, layers, msg+" layers")
		}
	}
	if step.Drawn_layers != nil {
		st.check_layers(step.Drawn_layers, s.update_graphics_layers(), msg+" drawn_layers")
	}
	check_client_id_index(t, s.grman, msg)
	st.check_smooth_scroll(step)
	for _, x := range []struct {
		key    string
		images map[string]json.RawMessage
		lookup func(uint32) *graphics_image
	}{
		{"images", step.Images, func(id uint32) *graphics_image {
			if id == 0 {
				return nil
			}
			return s.grman.img_by_client_id(id)
		}},
		{"numbered_images", step.Numbered_images, func(n uint32) *graphics_image { return s.grman.img_by_client_number(n) }},
	} {
		for ident, expected := range x.images {
			n, err := strconv.ParseUint(ident, 10, 32)
			if err != nil {
				t.Fatalf("%s %s: invalid id: %s", msg, x.key, ident)
			}
			st.check_image(expected, x.lookup(uint32(n)), fmt.Sprintf("%s %s: %s", msg, x.key, ident))
		}
	}
}

// The image, and its frames, as checked by the images and numbered_images checks
func (st *screen_test_state) check_image(expected json.RawMessage, img *graphics_image, msg string) {
	t := st.t
	t.Helper()
	if string(expected) == "null" {
		if img != nil {
			t.Errorf("%s: expected no image, got one with client id %d", msg, img.client_id)
		}
		return
	}
	if img == nil {
		t.Errorf("%s: expected an image, got none", msg)
		return
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal(expected, &want); err != nil {
		t.Fatalf("%s: invalid image: %s", msg, err)
	}
	g := st.s.grman
	// the data of a frame as a copy, with the frames it is drawn over applied
	frame_data := func(f *graphics_frame) []byte {
		cfd := g.get_coalesced_frame_data(img, f)
		if cfd.buf == nil {
			t.Fatalf("%s: failed to get the data of frame %d", msg, f.id)
		}
		px_sz := uint64(px_size(cfd.is_opaque))
		if img.indexed_px_sz != 0 {
			px_sz = uint64(img.indexed_px_sz)
		}
		return cfd.buf[:px_sz*uint64(img.width)*uint64(img.height)]
	}
	frame_ids := []uint32{img.root_frame.id}
	for _, f := range img.extra_frames {
		frame_ids = append(frame_ids, f.id)
	}
	attributes := map[string]any{
		"width": img.width, "height": img.height, "client_id": img.client_id, "client_number": img.client_number,
		"is_4byte_aligned": img.root_frame.is_4byte_aligned, "indexed_px_sz": img.indexed_px_sz,
		"root_frame_gap": img.root_frame.gap, "current_frame_index": img.current_frame_index,
	}
	for key, val := range want {
		switch key {
		case "data":
			var text string
			if err := json.Unmarshal(val, &text); err != nil {
				t.Fatalf("%s %s: %s", msg, key, err)
			}
			if want, got := unescape_bytes(t, text), frame_data(&img.root_frame); !bytes.Equal(want, got) {
				t.Errorf("%s data: expected %q got %q", msg, want, got)
			}
		case "frames":
			var frames []map[string]json.RawMessage
			if err := json.Unmarshal(val, &frames); err != nil {
				t.Fatalf("%s: invalid frames: %s", msg, err)
			}
			if len(frames) != len(img.extra_frames) {
				t.Errorf("%s number of frames: expected %d got %d", msg, len(frames), len(img.extra_frames))
				continue
			}
			for i, want := range frames {
				check_keys(t, fmt.Sprintf("%s frame %d", msg, i), toAnyMap(want), []string{"gap", "data"})
				f := &img.extra_frames[i]
				for k, v := range want {
					if k == "gap" {
						var gap uint32
						if err := json.Unmarshal(v, &gap); err != nil || gap != f.gap {
							t.Errorf("%s frame %d gap: expected %s got %d", msg, i, v, f.gap)
						}
						continue
					}
					var text string
					if err := json.Unmarshal(v, &text); err != nil {
						t.Fatalf("%s frame %d data: %s", msg, i, err)
					}
					if want, got := unescape_bytes(t, text), frame_data(f); !bytes.Equal(want, got) {
						t.Errorf("%s frame %d data: expected %q got %q", msg, i, want, got)
					}
				}
			}
		case "displayed_frame":
			got := -1
			for i, id := range frame_ids {
				if id == img.displayed_frame_id {
					got = i
				}
			}
			if string(val) != strconv.Itoa(got) {
				t.Errorf("%s displayed_frame: expected %s got %d", msg, val, got)
			}
		default:
			got, found := attributes[key]
			if !found {
				t.Fatalf("%s: unknown image key: %s", msg, key)
			}
			if !json_equal(t, got, val) {
				t.Errorf("%s %s: expected %s got %v", msg, key, val, got)
			}
		}
	}
}

func toAnyMap(x map[string]json.RawMessage) map[string]any {
	ans := make(map[string]any, len(x))
	for k, v := range x {
		ans[k] = v
	}
	return ans
}

// The layers check of the shared tests
func (st *screen_test_state) check_layers(expected []map[string]json.RawMessage, layers []image_render_data, msg string) {
	t := st.t
	t.Helper()
	if len(expected) != len(layers) {
		t.Errorf("%s: number of layers: expected %d got %d", msg, len(expected), len(layers))
		return
	}
	for i, want := range expected {
		got := layers[i]
		for key, raw := range want {
			// numbers are compared as float64, as JSON has no integers, so that 1 and 1.0 are equal as in Python
			var gotv any
			switch key {
			case "src_rect", "dest_rect", "sample_rect":
				var rect []float64
				if err := json.Unmarshal(raw, &rect); err != nil || len(rect) != 4 {
					t.Fatalf("%s: invalid %s: %s", msg, key, raw)
				}
				r := got.src_rect
				switch key {
				case "dest_rect":
					r = got.dest_rect
				case "sample_rect":
					r = got.sample_rect
				}
				for j, side := range []float32{r.left, r.top, r.right, r.bottom} {
					if math.Abs(rect[j]-float64(side)) > 0.0001 {
						t.Errorf("%s %d %s %s: expected %v got %v", msg, i, key, []string{"left", "top", "right", "bottom"}[j], rect[j], side)
					}
				}
				continue
			case "group_count":
				gotv = float64(got.group_count)
			case "z_index":
				gotv = float64(got.z_index)
			case "image_id":
				gotv = float64(got.image_id)
			case "ref_id":
				gotv = float64(got.ref_id)
			case "indexed_px_sz":
				gotv = float64(got.indexed_px_sz)
			case "is_unscaled":
				gotv = got.is_unscaled
			case "smooth_scroll_region":
				gotv = float64(got.smooth_scroll_region)
			case "sampling_mode":
				gotv = float64(got.sampling_mode)
			default:
				t.Fatalf("%s: unknown layer key: %s", msg, key)
			}
			var wantv any
			if err := json.Unmarshal(raw, &wantv); err != nil {
				t.Fatalf("%s: invalid %s: %s: %s", msg, key, raw, err)
			}
			if wantv != gotv {
				t.Errorf("%s %d %s: expected %v got %v", msg, i, key, wantv, gotv)
			}
		}
	}
}

// Whether images_by_client_id has exactly the images that have a client id
func check_client_id_index(t *testing.T, gm *graphics_manager, msg string) {
	t.Helper()
	num := 0
	for _, img := range gm.images {
		if img.client_id == 0 {
			continue
		}
		num++
		if gm.images_by_client_id[img.client_id] != img {
			t.Errorf("%s: client id index: image %d is not indexed", msg, img.client_id)
		}
	}
	if num != len(gm.images_by_client_id) {
		t.Errorf("%s: client id index: %d entries for %d images", msg, len(gm.images_by_client_id), num)
	}
}
