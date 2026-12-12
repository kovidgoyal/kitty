// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package loop

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestOpenURLResponses(t *testing.T) {
	for raw, expected := range map[string]OpenURLResponse{
		"5525;i=q:p=?;k=m,s,t":        {Id: "q", IsQueryReply: true, SupportedKeys: []string{"m", "s", "t"}},
		"5525;i=q:p=?;x=new:k=s:junk": {Id: "q", IsQueryReply: true, SupportedKeys: []string{"s"}},
		"5525;i=q:p=?":                {Id: "q", IsQueryReply: true},
		"5525;i=r1:e=ENEW":            {Id: "r1", Error: "ENEW"},
		"5525;i=r1;ok":                {Id: "r1"},
		"5525;i=r1:x=new;ok":          {Id: "r1"},
		"5525;i=r1:e=ENOTFOCUSED":     {Id: "r1", Error: "ENOTFOCUSED"},
		"5525;i=r1:e=ENOINPUT;x":      {Id: "r1", Error: "ENOINPUT"},
	} {
		actual, ok := ParseOpenURLResponse([]byte(raw))
		if !ok {
			t.Fatalf("Valid response not parsed: %#v", raw)
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Incorrect parse of %#v:\n%s", raw, diff)
		}
	}
	for _, raw := range []string{"", "5525", "552;i=x;ok", "5525;ok", "5525;i=r1;", "5525;i=r1;no", "5525;i=q:p=?:e=EINVAL", "5525;junk;ok", "5524;i=r1;ok"} {
		if ans, ok := ParseOpenURLResponse([]byte(raw)); ok {
			t.Fatalf("Invalid response %#v parsed as: %#v", raw, ans)
		}
	}
}

func TestOpenURLRequests(t *testing.T) {
	r := OpenURLRequest{Id: "r1", Serial: 4711, URL: "https://kovidgoyal.net/kitty/"}
	ec, err := open_url_escape_code(r, "")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff("\x1b]5525;i=r1:s=4711;aHR0cHM6Ly9rb3ZpZGdveWFsLm5ldC9raXR0eS8=\x1b\\", ec); diff != "" {
		t.Fatalf("Incorrect escape code:\n%s", diff)
	}
	r.Text = "docs"
	if ec, err = open_url_escape_code(r, "1:ab"); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff("\x1b]5525;i=r1:s=4711:t=ZG9jcw==:m=MTphYg==;aHR0cHM6Ly9rb3ZpZGdveWFsLm5ldC9raXR0eS8=\x1b\\", ec); diff != "" {
		t.Fatalf("Incorrect escape code:\n%s", diff)
	}
	for _, bad := range []OpenURLRequest{{Id: "r1", URL: "x"}, {Id: "a b", Serial: 1, URL: "x"}, {Serial: 1, URL: "x"}} {
		if _, err := open_url_escape_code(bad, ""); err == nil {
			t.Fatalf("Invalid request did not fail: %#v", bad)
		}
	}
}
