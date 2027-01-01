// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"container/list"
	"fmt"
	"sync"
)

var _ = fmt.Print

type lru_entry[K comparable, V any] struct {
	key K
	val V
}

type LRUCache[K comparable, V any] struct {
	data     map[K]*list.Element // values are *lru_entry[K, V]
	lock     sync.Mutex
	max_size int
	lru      *list.List // most recently used at the front
}

func NewLRUCache[K comparable, V any](max_size int) *LRUCache[K, V] {
	ans := LRUCache[K, V]{data: map[K]*list.Element{}, max_size: max_size, lru: list.New()}
	return &ans
}

func (self *LRUCache[K, V]) Clear() {
	self.lock.Lock()
	defer self.lock.Unlock()
	clear(self.data)
	self.lru.Init()
}

func (self *LRUCache[K, V]) Get(key K) (ans V, found bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	e, found := self.data[key]
	if found {
		self.lru.MoveToFront(e)
		ans = e.Value.(*lru_entry[K, V]).val
	}
	return
}

func (self *LRUCache[K, V]) Set(key K, val V) {
	self.lock.Lock()
	defer self.lock.Unlock()
	if e, found := self.data[key]; found {
		e.Value.(*lru_entry[K, V]).val = val
		self.lru.MoveToFront(e)
		return
	}
	self.data[key] = self.lru.PushFront(&lru_entry[K, V]{key, val})
	if self.max_size > 0 && self.lru.Len() > self.max_size {
		oldest := self.lru.Remove(self.lru.Back()).(*lru_entry[K, V])
		delete(self.data, oldest.key)
	}
}

func (self *LRUCache[K, V]) GetOrCreate(key K, create func(key K) (V, error)) (V, error) {
	if ans, found := self.Get(key); found {
		return ans, nil
	}
	// create is called without the lock held as it can be slow
	ans, err := create(key)
	if err == nil {
		self.Set(key, ans)
	}
	return ans, err
}

func (self *LRUCache[K, V]) MustGetOrCreate(key K, create func(key K) V) V {
	if ans, found := self.Get(key); found {
		return ans
	}
	ans := create(key)
	self.Set(key, ans)
	return ans
}
