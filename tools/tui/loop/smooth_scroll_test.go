// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package loop

import (
	"math"
	"testing"
)

func TestIsSmoothScrollQueryResponse(t *testing.T) {
	for raw, expected := range map[string]bool{
		"2254;a=q:e=s:P=0": true,
		"2254;a=q:P=0:e=s": true,
		// supports only scrolling by amounts
		"2254;a=q:e=s": false,
		// replies to other queries
		"2254;a=q:n=4":                 false,
		"2254;a=q:i=1:P=0:r=0:b=0:f=0": false,
		"2254;a=q:e=d:P=0":             false,
		"2254;a=q:e=s:P=00":            false,
		"2253;a=q:e=s:P=0":             false,
		"2254;a=qx:e=s:P=0":            false,
	} {
		if actual := IsSmoothScrollQueryResponse([]byte(raw)); actual != expected {
			t.Fatalf("IsSmoothScrollQueryResponse(%#v) = %v != %v", raw, actual, expected)
		}
	}
}

func TestIsHorizontalSmoothScrollQueryResponse(t *testing.T) {
	for raw, expected := range map[string]bool{
		"2254;a=q:e=d:o=h": true,
		"2254;a=q:o=h:e=d": true,
		// does not support horizontal regions
		"2254;a=q:e=d": false,
		// replies to other queries
		"2254;a=q:e=s:P=0": false,
		"2254;a=q:n=4":     false,
	} {
		if actual := IsHorizontalSmoothScrollQueryResponse([]byte(raw)); actual != expected {
			t.Fatalf("IsHorizontalSmoothScrollQueryResponse(%#v) = %v != %v", raw, actual, expected)
		}
	}
}

func TestParseSmoothScrollRegionReply(t *testing.T) {
	for raw, expected := range map[string]SmoothScrollRegionState{
		"2254;a=q:i=1:P=-25:r=15:b=2:f=0":        {Id: 1, Exists: true, Position: -25, Offset: 15, KeptBefore: 2},
		"2254;a=q:f=3:b=1:r=-2:P=4294967296:i=7": {Id: 7, Exists: true, Position: 1 << 32, Offset: -2, KeptBefore: 1, KeptAfter: 3},
		"2254;a=q:i=9":                           {Id: 9},
	} {
		actual, ok := ParseSmoothScrollRegionReply([]byte(raw))
		if !ok || actual != expected {
			t.Fatalf("ParseSmoothScrollRegionReply(%#v) = %#v, %v != %#v", raw, actual, ok, expected)
		}
	}
	for _, raw := range []string{"2254;a=q:n=4", "2254;a=q:e=s:P=0", "2254;a=q:i=1:P=3", "2254;a=q:i=x", "2254;a=q:", "2253;a=q:i=1", "2254;a=q:i=1:P"} {
		if _, ok := ParseSmoothScrollRegionReply([]byte(raw)); ok {
			t.Fatalf("ParseSmoothScrollRegionReply(%#v) succeeded", raw)
		}
	}
	if ClampSmoothScrollPosition(math.MaxInt) != MAX_SMOOTH_SCROLL_POSITION || ClampSmoothScrollPosition(math.MinInt) != -MAX_SMOOTH_SCROLL_POSITION || ClampSmoothScrollPosition(-5) != -5 {
		t.Fatalf("ClampSmoothScrollPosition() failed")
	}
}
