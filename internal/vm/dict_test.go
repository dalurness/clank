package vm

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The trie is compared with a map and a list of keys over random changes;
// every dict on the way must stay as it was.
func TestDictAgainstModel(t *testing.T) {
	type state struct {
		dict  *Dict
		model map[int]int
		order []int
	}
	check := func(s state) {
		t.Helper()
		entries := s.dict.entries()
		if s.dict.len != len(s.order) || len(entries) != len(s.order) {
			t.Fatalf("len %d, %d entries, want %d", s.dict.len, len(entries), len(s.order))
		}
		for i, e := range entries {
			v, ok := s.dict.get(e.key)
			if e.key.num != s.order[i] || e.value.IntVal != s.model[e.key.num] || !ok || v.IntVal != e.value.IntVal {
				t.Fatalf("entry %d is %v: %v", i, e.key, e.value)
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	cur := state{dict: &Dict{}, model: map[int]int{}}
	var kept []state
	for i := range 20000 {
		k := r.IntN(2000)
		_, had := cur.model[k]
		if i%500 == 0 {
			saved := state{cur.dict, map[int]int{}, slices.Clone(cur.order)}
			for k, v := range cur.model {
				saved.model[k] = v
			}
			kept = append(kept, saved)
		}
		if r.IntN(5) < 2 {
			cur.dict = cur.dict.del(dictKey{num: k})
			delete(cur.model, k)
			if had {
				cur.order = slices.Delete(cur.order, slices.Index(cur.order, k), slices.Index(cur.order, k)+1)
			}
		} else {
			cur.dict = cur.dict.set(dictKey{num: k}, ValInt(i))
			cur.model[k] = i
			if !had {
				cur.order = append(cur.order, k)
			}
		}
	}
	for _, s := range append(kept, cur) {
		check(s)
	}
}

// Keys whose hashes are the same in every bit still work.
func TestDictHashCollision(t *testing.T) {
	entry := func(k int) *dictEntry { return &dictEntry{key: dictKey{num: k}, value: ValInt(k), seq: k} }
	var root dictNode
	for k := range 3 {
		root, _ = root.set(entry(k), 0, dictHashLen)
	}
	root, removed := root.del(dictKey{num: 1}, 0, dictHashLen)
	if !removed || len(root.slots) != 2 || root.indexOf(dictKey{num: 2}) != 1 || root.indexOf(dictKey{num: 1}) != -1 {
		t.Fatalf("removed %v, slots %v", removed, root.slots)
	}
}
