package vm

import (
	"hash/maphash"
	"math/bits"
	"slices"
	"sync/atomic"
)

// ── Dict ──

// Dict is an immutable map from Str or Int keys to values that remembers
// the order keys were first set in. It is a hash trie: a change copies only
// the few nodes on the path to its key, and shares the rest with the dict it
// was made from. The zero Dict is empty.
type Dict struct {
	root    dictNode
	len     int
	nextSeq int
	ordered atomic.Pointer[[]*dictEntry] // entries by age, once asked for
}

type dictKey struct {
	str   string
	num   int
	isStr bool
}

type dictEntry struct {
	key   dictKey
	value Value
	seq   int
}

// dictNode has a slot for each bit set in bitmap. Below the last bit of the
// hash, slots is a plain list of entries that share all of it.
type dictNode struct {
	bitmap uint32
	slots  []dictSlot
}

// dictSlot holds an entry or a node further down.
type dictSlot struct {
	entry *dictEntry
	node  *dictNode
}

const (
	dictBits    = 5
	dictHashLen = 64
)

var dictSeed = maphash.MakeSeed()

func (k dictKey) hash() uint64 {
	if k.isStr {
		return maphash.String(dictSeed, k.str)
	}
	// The splitmix64 finalizer, which spreads neighbouring numbers out.
	h := uint64(k.num) + 0x9e3779b97f4a7c15
	h = (h ^ h>>30) * 0xbf58476d1ce4e5b9
	h = (h ^ h>>27) * 0x94d049bb133111eb
	return h ^ h>>31
}

func (k dictKey) toValue() Value {
	if k.isStr {
		return ValStr(k.str)
	}
	return ValInt(k.num)
}

// dictKeyOf converts a value to a key; ok is false if it can't be one.
func dictKeyOf(v Value) (key dictKey, ok bool) {
	switch v.Tag {
	case TagSTR:
		return dictKey{str: v.StrVal, isStr: true}, true
	case TagINT:
		return dictKey{num: v.IntVal}, true
	}
	return dictKey{}, false
}

// find returns where the slot for a hash is, and whether it is there.
func (n *dictNode) find(hash uint64, shift int) (at int, bit uint32, ok bool) {
	bit = 1 << (hash >> shift & (1<<dictBits - 1))
	return bits.OnesCount32(n.bitmap & (bit - 1)), bit, n.bitmap&bit != 0
}

func (n *dictNode) indexOf(key dictKey) int {
	return slices.IndexFunc(n.slots, func(s dictSlot) bool { return s.entry.key == key })
}

func (d *Dict) get(key dictKey) (Value, bool) {
	hash, n := key.hash(), &d.root
	for shift := 0; shift < dictHashLen; shift += dictBits {
		at, _, ok := n.find(hash, shift)
		if !ok {
			return Value{}, false
		}
		if e := n.slots[at].entry; e != nil {
			if e.key != key {
				return Value{}, false
			}
			return e.value, true
		}
		n = n.slots[at].node
	}
	if at := n.indexOf(key); at >= 0 {
		return n.slots[at].entry.value, true
	}
	return Value{}, false
}

// set returns a dict with key set to value. A key that is already there
// keeps its place in the order.
func (d *Dict) set(key dictKey, value Value) *Dict {
	entry := &dictEntry{key: key, value: value, seq: d.nextSeq}
	root, added := d.root.set(entry, key.hash(), 0)
	next := &Dict{root: root, len: d.len, nextSeq: d.nextSeq + 1}
	if added {
		next.len++
	}
	return next
}

func (n *dictNode) set(entry *dictEntry, hash uint64, shift int) (result dictNode, added bool) {
	if shift >= dictHashLen {
		if at := n.indexOf(entry.key); at >= 0 {
			return n.with(at, entry.replacing(n.slots[at].entry)), false
		}
		return dictNode{slots: append(slices.Clip(n.slots), dictSlot{entry: entry})}, true
	}
	at, bit, ok := n.find(hash, shift)
	if !ok {
		return dictNode{bitmap: n.bitmap | bit, slots: slices.Insert(slices.Clip(n.slots), at, dictSlot{entry: entry})}, true
	}
	old := n.slots[at]
	if old.entry != nil && old.entry.key == entry.key {
		return n.with(at, entry.replacing(old.entry)), false
	}
	child := old.node
	if child == nil {
		// Two keys meet here: move the old one down.
		moved, _ := new(dictNode).set(old.entry, old.entry.key.hash(), shift+dictBits)
		child = &moved
	}
	next, added := child.set(entry, hash, shift+dictBits)
	return n.with(at, dictSlot{node: &next}), added
}

func (e *dictEntry) replacing(old *dictEntry) dictSlot {
	return dictSlot{entry: &dictEntry{key: old.key, value: e.value, seq: old.seq}}
}

func (n *dictNode) with(at int, slot dictSlot) dictNode {
	slots := slices.Clone(n.slots)
	slots[at] = slot
	return dictNode{bitmap: n.bitmap, slots: slots}
}

func (d *Dict) del(key dictKey) *Dict {
	root, removed := d.root.del(key, key.hash(), 0)
	if !removed {
		return d
	}
	return &Dict{root: root, len: d.len - 1, nextSeq: d.nextSeq}
}

func (n *dictNode) del(key dictKey, hash uint64, shift int) (result dictNode, removed bool) {
	var at int
	var bit uint32
	if shift >= dictHashLen {
		if at = n.indexOf(key); at < 0 {
			return *n, false
		}
	} else {
		var ok bool
		if at, bit, ok = n.find(hash, shift); !ok {
			return *n, false
		}
		if child := n.slots[at].node; child != nil {
			next, removed := child.del(key, hash, shift+dictBits)
			if !removed {
				return *n, false
			}
			if len(next.slots) > 0 {
				return n.with(at, dictSlot{node: &next}), true
			}
		} else if n.slots[at].entry.key != key {
			return *n, false
		}
	}
	return dictNode{bitmap: n.bitmap &^ bit, slots: slices.Delete(slices.Clone(n.slots), at, at+1)}, true
}

// entries returns the entries in the order their keys were first set. The
// result is shared and must not be changed.
func (d *Dict) entries() []*dictEntry {
	if known := d.ordered.Load(); known != nil {
		return *known
	}
	all := make([]*dictEntry, 0, d.len)
	var walk func(n *dictNode)
	walk = func(n *dictNode) {
		for _, s := range n.slots {
			if s.entry != nil {
				all = append(all, s.entry)
			} else {
				walk(s.node)
			}
		}
	}
	walk(&d.root)
	slices.SortFunc(all, func(a, b *dictEntry) int { return a.seq - b.seq })
	d.ordered.Store(&all)
	return all
}

// pairs lists the entries as (key, value) tuples.
func (d *Dict) pairs() []Value {
	pairs := make([]Value, 0, d.len)
	for _, e := range d.entries() {
		pairs = append(pairs, ValTuple([]Value{e.key.toValue(), e.value}))
	}
	return pairs
}

// fields returns the dict as the fields of a record.
func (d *Dict) fields() (fields map[string]Value, order []string) {
	fields = make(map[string]Value, d.len)
	for _, e := range d.entries() {
		name := ValueToString(e.key.toValue())
		fields[name] = e.value
		order = append(order, name)
	}
	return fields, order
}

// equal reports whether two dicts have the same keys with equal values,
// in any order.
func (d *Dict) equal(other *Dict) bool {
	if d.len != other.len {
		return false
	}
	for _, e := range d.entries() {
		if v, ok := other.get(e.key); !ok || !ValuesEqual(e.value, v) {
			return false
		}
	}
	return true
}
