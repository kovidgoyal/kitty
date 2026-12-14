// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/json"
	"slices"
	"strconv"
)

// The smooth_scroll_regions, smooth_scroll_region_count and smooth_scroll_overflow checks of the shared tests
func (st *screen_test_state) check_smooth_scroll(step screen_test_step) {
	t, s, msg := st.t, st.s, st.msg
	t.Helper()
	regions := s.SmoothScrollRegions()
	if step.Smooth_scroll_region_count != nil && len(regions) != *step.Smooth_scroll_region_count {
		t.Errorf("%s smooth_scroll_region_count: expected %d got %d", msg, *step.Smooth_scroll_region_count, len(regions))
	}
	id_of := func(ident string) uint32 {
		n, err := strconv.ParseUint(ident, 10, 32)
		if err != nil {
			t.Fatalf("%s: invalid smooth scroll region id: %s", msg, ident)
		}
		return uint32(n)
	}
	for ident, expected := range step.Smooth_scroll_regions {
		id := id_of(ident)
		idx := slices.IndexFunc(regions, func(r SmoothScrollRegion) bool { return r.Id == id })
		if idx < 0 {
			t.Errorf("%s smooth_scroll_regions: no region with id: %d", msg, id)
			continue
		}
		r := regions[idx]
		attributes := map[string]any{
			"left": r.Left, "top": r.Top, "right": r.Right, "bottom": r.Bottom, "capacity": r.Capacity, "offset": r.Offset,
			"num_before": r.NumBefore, "num_after": r.NumAfter, "private_overflow": r.PrivateOverflow, "uses_history": r.UsesHistory,
			"horizontal": r.Horizontal, "position": r.Position, "first_row": r.FirstRow,
		}
		for key, want := range expected {
			got, found := attributes[key]
			if !found {
				t.Fatalf("%s smooth_scroll_regions: unknown attribute: %s", msg, key)
			}
			if !json_equal(t, got, want) {
				t.Errorf("%s smooth_scroll_regions: %d %s: expected %s got %v", msg, id, key, want, got)
			}
		}
	}
	for ident, sides := range step.Smooth_scroll_overflow {
		id := id_of(ident)
		for side, want := range sides {
			if side != "before" && side != "after" {
				t.Fatalf("%s: invalid smooth_scroll_overflow side: %s", msg, side)
			}
			got, ok := s.SmoothScrollOverflow(id, side == "before")
			if !ok {
				t.Errorf("%s smooth_scroll_overflow: no region with id: %d", msg, id)
			} else if !slices.Equal(got, want) {
				w, _ := json.Marshal(want)
				g, _ := json.Marshal(got)
				t.Errorf("%s smooth_scroll_overflow: %d %s: expected %s got %s", msg, id, side, w, g)
			}
		}
	}
}
