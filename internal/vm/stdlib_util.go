package vm

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/dalurness/clank/internal/compiler"
)

// ── Numbers, text encodings, paths, sorting by key, bounded parallelism ──

var utilBuiltins = map[string]NativeFunc{
	"eprint": func(vm *VM, args []Value) (Value, error) {
		s, err := vm.strArg("eprint", args[0])
		if err != nil {
			return Value{}, err
		}
		fmt.Fprintln(os.Stderr, s)
		return ValUnit(), nil
	},

	"math.round": func(vm *VM, args []Value) (Value, error) {
		if args[0].Tag == TagINT {
			return args[0], nil
		}
		n, err := vm.numArg("math.round", args[0])
		if err != nil {
			return Value{}, err
		}
		r := math.Round(n)
		if !(r >= math.MinInt64 && r < math.MaxInt64) {
			return Value{}, vm.trap("E003", fmt.Sprintf("math.round: %g does not fit an Int", n))
		}
		return ValInt(int(r)), nil
	},
	"math.pow": func(vm *VM, args []Value) (Value, error) {
		base, exp := args[0], args[1]
		if base.Tag == TagINT && exp.Tag == TagINT {
			return vm.intPow(base, exp.IntVal)
		}
		b, err := vm.numArg("math.pow", base)
		if err != nil {
			return Value{}, err
		}
		e, err := vm.numArg("math.pow", exp)
		if err != nil {
			return Value{}, err
		}
		r := math.Pow(b, e)
		if math.IsNaN(r) || math.IsInf(r, 0) {
			return Value{}, vm.trap("E003", fmt.Sprintf("math.pow(%g, %g) is not a finite number", b, e))
		}
		return ValRat(r), nil
	},
	"str.fixed": func(vm *VM, args []Value) (Value, error) {
		n, err := vm.numArg("str.fixed", args[0])
		if err != nil {
			return Value{}, err
		}
		digits, err := vm.intArg("str.fixed", args[1])
		if err != nil {
			return Value{}, err
		}
		if digits < 0 || digits > 100 {
			return Value{}, vm.trap("E002", fmt.Sprintf("str.fixed: digits must be from 0 to 100, got %d", digits))
		}
		if args[0].Tag == TagINT { // exact beyond 2^53
			s := strconv.Itoa(args[0].IntVal)
			if digits > 0 {
				s += "." + strings.Repeat("0", digits)
			}
			return ValStr(s), nil
		}
		s := strconv.FormatFloat(n, 'f', digits, 64)
		if exact := new(big.Rat).SetFloat64(n); exact != nil {
			s = exact.FloatString(digits) // halves away from zero, as math.round
		}
		if strings.Trim(s, "-0.") == "" {
			s = strings.TrimPrefix(s, "-") // no negative zero
		}
		return ValStr(s), nil
	},
	"rand.int": func(vm *VM, args []Value) (Value, error) {
		lo, err := vm.intArg("rand.int", args[0])
		if err != nil {
			return Value{}, err
		}
		hi, err := vm.intArg("rand.int", args[1])
		if err != nil {
			return Value{}, err
		}
		if lo > hi {
			return Value{}, vm.trap("E002", fmt.Sprintf("rand.int: no number from %d to %d", lo, hi))
		}
		span := uint64(hi) - uint64(lo) + 1
		if span == 0 { // every Int
			return ValInt(int(rand.Uint64())), nil
		}
		return ValInt(int(uint64(lo) + rand.Uint64N(span))), nil
	},

	"hash.sha256": onStr("hash.sha256", func(s string) Value {
		sum := sha256.Sum256([]byte(s))
		return ValStr(hex.EncodeToString(sum[:]))
	}),
	"str.b64": onStr("str.b64", func(s string) Value { return ValStr(base64.StdEncoding.EncodeToString([]byte(s))) }),
	"str.unb64": func(vm *VM, args []Value) (Value, error) {
		s, err := vm.strArg("str.unb64", args[0])
		if err != nil {
			return Value{}, err
		}
		// Take the URL-safe alphabet and missing padding too.
		plain := strings.TrimRight(strings.NewReplacer("-", "+", "_", "/", "\n", "", "\r", "").Replace(s), "=")
		data, decErr := base64.RawStdEncoding.DecodeString(plain)
		if decErr != nil {
			return Value{}, vm.raise("E901", "str.unb64: not valid base64")
		}
		return ValStr(string(data)), nil
	},
	// Everything but letters, digits and -_.~ is escaped, spaces as %20, so
	// the result fits anywhere in a URL.
	"str.url-enc": onStr("str.url-enc", func(s string) Value { return ValStr(strings.ReplaceAll(url.QueryEscape(s), "+", "%20")) }),
	"str.url-dec": func(vm *VM, args []Value) (Value, error) {
		s, err := vm.strArg("str.url-dec", args[0])
		if err != nil {
			return Value{}, err
		}
		plain, decErr := url.QueryUnescape(s)
		if decErr != nil {
			return Value{}, vm.raise("E901", fmt.Sprintf("str.url-dec: %v", decErr))
		}
		return ValStr(plain), nil
	},

	"path.base": onStr("path.base", func(s string) Value { return ValStr(filepath.Base(s)) }),
	"path.dir":  onStr("path.dir", func(s string) Value { return ValStr(filepath.Dir(s)) }),
	"path.ext":  onStr("path.ext", func(s string) Value { return ValStr(filepath.Ext(s)) }),
	"path.join": func(vm *VM, args []Value) (Value, error) {
		a, err := vm.strArg("path.join", args[0])
		if err != nil {
			return Value{}, err
		}
		b, err := vm.strArg("path.join", args[1])
		if err != nil {
			return Value{}, err
		}
		return ValStr(filepath.Join(a, b)), nil
	},

	"col.sort-by": func(vm *VM, args []Value) (Value, error) {
		items, err := vm.listArg("col.sort-by", args[0])
		if err != nil {
			return Value{}, err
		}
		type keyed struct{ key, item Value }
		pairs := make([]keyed, len(items))
		for i, item := range items {
			key, err := vm.callBuiltinFn(args[1], []Value{item})
			if err != nil {
				return Value{}, err
			}
			pairs[i] = keyed{key, item}
		}
		var sortErr error
		slices.SortStableFunc(pairs, func(a, b keyed) int {
			if sortErr != nil {
				return 0
			}
			c, err := vm.compareValues(a.key, b.key)
			sortErr = err
			return c
		})
		if sortErr != nil {
			return Value{}, sortErr
		}
		sorted := make([]Value, len(pairs))
		for i, p := range pairs {
			sorted[i] = p.item
		}
		return ValList(sorted), nil
	},

	"with-timeout": func(vm *VM, args []Value) (Value, error) {
		ms, err := vm.intArg("with-timeout", args[0])
		if err != nil {
			return Value{}, err
		}
		return vm.withTimeout(ms, args[1])
	},
	"par-map": func(vm *VM, args []Value) (Value, error) {
		items, err := vm.listArg("par-map", args[0])
		if err != nil {
			return Value{}, err
		}
		limit, err := vm.intArg("par-map", args[1])
		if err != nil {
			return Value{}, err
		}
		if limit < 1 {
			return Value{}, vm.trap("E002", fmt.Sprintf("par-map: the limit must be at least 1, got %d", limit))
		}
		return vm.parMap(items, limit, args[2])
	},
}

func (vm *VM) intPow(base Value, exp int) (Value, error) {
	if exp < 0 {
		return Value{}, vm.trap("E003", "math.pow: a negative power of an Int is not an Int; write the base as a Rat, such as 2.0")
	}
	result := ValInt(1)
	for exp > 0 {
		var err error
		if exp&1 == 1 {
			if result, err = vm.arith('*', result, base); err != nil {
				return Value{}, err
			}
		}
		if exp >>= 1; exp > 0 {
			if base, err = vm.arith('*', base, base); err != nil {
				return Value{}, err
			}
		}
	}
	return result, nil
}

// parMap runs fn on every item in tasks, at most limit at a time. When one
// fails, the others are cancelled and the failure is raised here.
func (vm *VM) parMap(items []Value, limit int, fn Value) (Value, error) {
	if err := vm.checkCancellation(); err != nil {
		return Value{}, err
	}
	root := vm.root()
	results := make([]Value, len(items))
	tasks := make([]*taskState, min(limit, len(items)))
	stopped := make(chan struct{})
	var failure error
	var once sync.Once
	// stop cancels the tasks, as task-group does, for the first failure or
	// when this task itself is cancelled.
	stop := func(err error) {
		once.Do(func() {
			failure = err
			root.mu.Lock()
			for _, t := range tasks {
				t.cancelFlag = true
				if t.shieldDepth == 0 {
					t.cancel()
				}
			}
			root.mu.Unlock()
			close(stopped)
		})
	}
	root.mu.Lock()
	root.asyncMode = true
	for i := range tasks {
		ctx, cancel := context.WithCancel(vm.ctx)
		tasks[i] = &taskState{
			id: root.nextTaskID, status: "running", parentID: vm.currentTaskID,
			resultCh: make(chan taskResult, 1), ctx: ctx, cancel: cancel, limit: vm.limit,
			currentWord: &compiler.BytecodeWord{Name: "par-map", WordID: -1, Code: []byte{compiler.OpNOP}},
			topFrame:    &CallFrame{Locals: []Value{ValUnit()}},
		}
		root.nextTaskID++
		root.tasks[tasks[i].id] = tasks[i]
	}
	root.mu.Unlock()
	ctx := vm.ctx // it may be another one when the function runs
	defer context.AfterFunc(ctx, func() { stop(ctx.Err()) })()

	next := make(chan int)
	var workers sync.WaitGroup
	for _, task := range tasks {
		child := vm.spawnTaskVM(task)
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range next {
				v, err := child.callBuiltinFn(fn, []Value{items[i]})
				if err != nil {
					stop(err)
					return
				}
				results[i] = v
			}
		}()
	}
feed:
	for i := range items {
		select {
		case next <- i:
		case <-stopped:
			break feed
		}
	}
	close(next)
	workers.Wait()
	root.mu.Lock()
	for _, t := range tasks {
		delete(root.tasks, t.id)
	}
	root.mu.Unlock()

	if ex := root.exit.Load(); ex != nil {
		return Value{}, ex
	}
	if vm.ctx.Err() != nil {
		return Value{}, vm.trap("E011", "task cancelled")
	}
	once.Do(func() {}) // no stop from here on; makes failure safe to read
	if failure != nil {
		if vm.doRaise(raisedMessage(failure)) {
			return Value{}, errTransfer
		}
		return Value{}, failure
	}
	return ValList(results), nil
}
