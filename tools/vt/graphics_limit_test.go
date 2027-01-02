package vt

import (
	"strings"
	"testing"
	"time"
)

// Failures to load with the unverified media are forgotten over time, until there are too many at once, and a screen
// restored from the state of one that blocks these media blocks them as well
func TestUnverifiedMediaLimit(t *testing.T) {
	now := time.Unix(1000, 0)
	orig := unverified_limit_now
	unverified_limit_now = func() time.Time { return now }
	t.Cleanup(func() { unverified_limit_now = orig })
	st := new_file_test_state(t)
	fail := func(n int, blocked bool) {
		t.Helper()
		for range n {
			if r := st.load('f', "/nonexistent/image", nil); r != generic_file_error {
				t.Fatalf("Unexpected response: %q", r)
			}
		}
		if got := st.s.UnverifiedImageMediaBlocked(); got != blocked {
			t.Fatalf("blocked: %v expected: %v", got, blocked)
		}
	}
	fail(unverified_failure_burst-1, false)
	// one is forgotten per interval
	now = now.Add(unverified_failure_interval)
	fail(1, false)
	now = now.Add(unverified_failure_interval - time.Second)
	for range 3 * unverified_failure_burst {
		now = now.Add(unverified_failure_interval)
		fail(1, false)
	}
	// and all of them eventually
	now = now.Add(time.Hour)
	fail(unverified_failure_burst-1, false)
	fail(1, true)
	// but not once blocked
	now = now.Add(24 * time.Hour)
	fail(1, true)

	state := st.s.WriteState(test_token)
	restored := new_file_test_state(t)
	p := new_test_parser(restored.s)
	p.Parse([]byte(state))
	if !restored.s.UnverifiedImageMediaBlocked() {
		t.Fatalf("Not blocked after restoring: %q", state)
	}
	restored.s.AllowUnverifiedImageMedia()
	if restored.s.UnverifiedImageMediaBlocked() || strings.Contains(restored.s.WriteState(test_token), "|x") {
		t.Fatal("Still blocked after the user allowed the media")
	}
}

// Data that the daemon of a domain read from a file arrives in chunks, only the first of which has the medium
func TestUnverifiedMediaLimitCountsChunkedFileData(t *testing.T) {
	st := new_file_test_state(t)
	p := new_test_parser(st.s)
	// two of the three bytes of the image, in two chunks
	failing := "\x1bP@kitty-image|" + test_token + "|f0123456789abcdef|a=q,i=1,t=f,f=24,s=1,v=1,m=1;YQ==\x1b\\" +
		"\x1bP@kitty-image|" + test_token + "|F0123456789abcdef|m=0;Yg==\x1b\\"
	for i := range unverified_failure_burst {
		if st.s.UnverifiedImageMediaBlocked() {
			t.Fatalf("Blocked after %d failures", i)
		}
		st.output.Reset()
		p.Parse([]byte(failing))
		if got := st.output.String(); got != generic_file_error {
			t.Fatalf("Unexpected response: %q", got)
		}
	}
	if !st.s.UnverifiedImageMediaBlocked() {
		t.Fatal("Not blocked")
	}
}
