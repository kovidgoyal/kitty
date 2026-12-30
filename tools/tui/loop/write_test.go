package loop

import (
	"math/rand"
	"strings"
	"testing"
)

func TestCombiningWrites(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	buf := make([]byte, 0, 64)
	for range 1000 {
		ch := make(chan write_msg, 64)
		expected := strings.Builder{}
		num := 1 + r.Intn(cap(ch))
		for i := range num {
			data := strings.Repeat(string(rune('a'+i%26)), r.Intn(4))
			if r.Intn(10) == 0 {
				data = strings.Repeat(data, 1+r.Intn(100))
			}
			expected.WriteString(data)
			msg := write_msg{id: IdType(i + 1), str: data}
			if r.Intn(2) == 0 {
				msg = write_msg{id: IdType(i + 1), bytes: []byte(data)}
			}
			ch <- msg
		}
		if r.Intn(2) == 0 {
			close(ch)
		}
		actual := strings.Builder{}
		var last IdType
		reported := 0
		lp := Loop{OnWriteComplete: func(id IdType, _ bool) error {
			if reported++; int(id) != reported {
				t.Fatalf("Incorrect id reported: %d != %d", id, reported)
			}
			return nil
		}}
		for next, has_next := <-ch, true; has_next; {
			var msg write_msg
			first := next
			msg, next, has_next = combine_writes(next, ch, buf)
			if first.id != last+1 || msg.id < first.id {
				t.Fatalf("Incorrect ids: %d to %d after %d", first.id, msg.id, last)
			}
			if msg.size() > max(cap(buf), first.size()) {
				t.Fatalf("Combined message too large: %d", msg.size())
			}
			if has_next && next.id != msg.id+1 {
				t.Fatalf("Incorrect next message: %d after %d", next.id, msg.id)
			}
			last = msg.id
			_ = lp.on_write_complete(msg.id)
			actual.WriteString(msg.str)
			actual.Write(msg.bytes)
			if !has_next && len(ch) > 0 {
				t.Fatal("Available messages were not read")
			}
		}
		if len(ch) > 0 || reported != num || last != IdType(num) || actual.String() != expected.String() {
			t.Fatalf("Incorrect data written: %#v != %#v", actual.String(), expected.String())
		}
	}
}
