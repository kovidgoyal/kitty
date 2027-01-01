// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"testing"
)

func TestLRUCacheClearResetsOrder(t *testing.T) {
	c := NewLRUCache[string, int](2)
	if _, err := c.GetOrCreate("a", func(string) (int, error) { return 1, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetOrCreate("b", func(string) (int, error) { return 2, nil }); err != nil {
		t.Fatal(err)
	}
	c.Clear()
	// Re-inserting an old key after Clear must not immediately evict it.
	if _, err := c.GetOrCreate("a", func(string) (int, error) { return 10, nil }); err != nil {
		t.Fatal(err)
	}
	if v, ok := c.Get("a"); !ok || v != 10 {
		t.Fatalf("expected key a=10 after Clear and insert, got %d, %v", v, ok)
	}
	if c.lru.Len() != 1 {
		t.Fatalf("expected lru list len 1 after Clear and one insert, got %d", c.lru.Len())
	}
}

func TestLRUCacheMustGetOrCreateRespectsMaxSize(t *testing.T) {
	c := NewLRUCache[string, int](2)
	c.MustGetOrCreate("a", func(string) int { return 1 })
	c.MustGetOrCreate("b", func(string) int { return 2 })
	c.MustGetOrCreate("c", func(string) int { return 3 })
	if _, ok := c.Get("a"); ok {
		t.Fatalf("expected oldest key a to be evicted when max_size is 2")
	}
	if v, ok := c.Get("b"); !ok || v != 2 {
		t.Fatalf("expected key b=2 to remain cached, got %d, %v", v, ok)
	}
	if v, ok := c.Get("c"); !ok || v != 3 {
		t.Fatalf("expected key c=3 to remain cached, got %d, %v", v, ok)
	}
}

func TestLRUCacheSetRespectsMaxSize(t *testing.T) {
	c := NewLRUCache[string, int](2)
	c.Set("a", 1)
	c.Set("b", 2)
	c.Set("c", 3)
	if _, ok := c.Get("a"); ok {
		t.Fatalf("expected oldest key a to be evicted when max_size is 2")
	}
	if v, ok := c.Get("b"); !ok || v != 2 {
		t.Fatalf("expected key b=2 to remain cached, got %d, %v", v, ok)
	}
	if v, ok := c.Get("c"); !ok || v != 3 {
		t.Fatalf("expected key c=3 to remain cached, got %d, %v", v, ok)
	}
}

func TestLRUCacheOverwriteDoesNotDuplicateOrder(t *testing.T) {
	c := NewLRUCache[string, int](2)
	c.Set("a", 1)
	c.Set("a", 2)
	c.Set("b", 3)
	if v, ok := c.Get("a"); !ok || v != 2 {
		t.Fatalf("expected key a=2 to remain cached after overwrite and second key, got %d, %v", v, ok)
	}
	if c.lru.Len() != 2 {
		t.Fatalf("expected lru list len 2, got %d", c.lru.Len())
	}
}

func TestLRUCacheUseRefreshesEntry(t *testing.T) {
	c := NewLRUCache[string, int](2)
	c.Set("a", 1)
	c.Set("b", 2)
	c.Get("a")
	c.Set("c", 3) // evicts b
	c.Set("a", 4)
	c.Set("d", 5) // evicts c
	if v, ok := c.Get("a"); !ok || v != 4 {
		t.Fatalf("expected recently used key a=4 to remain cached, got %d, %v", v, ok)
	}
	for _, key := range []string{"b", "c"} {
		if _, ok := c.Get(key); ok {
			t.Fatalf("expected least recently used key %s to be evicted", key)
		}
	}
}
