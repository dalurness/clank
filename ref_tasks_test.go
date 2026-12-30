package clank_test

import (
	"strings"
	"testing"
)

func TestRefsAcrossTasks(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"modify", `
  let r = ref-new((1000, 0))
  par-map(1..=1000, 16, fn(_) => ref-modify(r, fn(p) => (fst(p) - 1, snd(p) + 1)))
  print(show(ref-read(r)))`, "(0, 1000)"},
		{"cas", `
  let r = ref-new(0)
  par-map(1..=1000, 16, fn(_) => bump(r))
  print(show(ref-read(r)))`, "1000"},
		{"swap hands every value on once", `
  let r = ref-new(0)
  let olds = par-map(1..=1000, 16, fn(n) => ref-swap(r, n))
  print(show(col.sum(olds) + ref-read(r)))`, "500500"},
		{"write during a modify is not lost", `
  let r = ref-new(1)
  let t = spawn(fn() => ref-modify(r, fn(n) => { sleep(100) n + 1 }))
  sleep(30)
  print(show(ref-read(r)))
  ref-write(r, 50)
  await(t)
  print(show(ref-read(r)))`, "1\n50"},
		{"modify inside modify", `
  let r = ref-new(1)
  print(show(ref-modify(r, fn(n) => n + ref-modify(r, fn(m) => m * 10))))`, "11"},
		{"a raise leaves the value and frees the ref", `
  let r = ref-new(1)
  print(handle show(ref-modify(r, fn(n) => if n == 1 then raise("no") else n)) { return x -> x, raise e resume _ -> e })
  ref-write(r, ref-read(r) + 1)
  print(show(ref-read(r)))`, "no\n2"},
		{"cancellation ends the wait", `
  let r = ref-new(1)
  let t = spawn(fn() => ref-modify(r, fn(n) => { sleep(1200) n + 1 }))
  sleep(30)
  print(handle show(par-map([1, 2], 2, fn(x) => if x == 1 then { sleep(30) raise("stop") } else ref-modify(r, fn(n) => n + 100))) { return x -> x, raise e resume _ -> e })
  await(t)
  print(show(ref-read(r)))`, "stop\n2"},
		{"a cancelled task can still clean up", `
  let r = ref-new(0)
  let v = task-group(fn() => {
    for i in 1..=50 do spawn(fn() => { spin(20000) shield(fn() => ref-modify(r, fn(n) => n + 1)) })
    sleep(5)
    5
  })
  print(show((v, ref-read(r))))`, "(5, 50)"},
		{"a cancelled task gets its turn at a busy ref", `
  let r = ref-new(0)
  let v = task-group(fn() => {
    for i in 1..=16 do spawn(fn() => { spin(20000) ref-modify(r, fn(n) => n + 1) })
    sleep(5)
    5
  })
  print(show((v, ref-read(r))))`, "(5, 16)"},
		{"a shielded change waits even when cancelled", `
  let r = ref-new(1)
  let t = spawn(fn() => ref-modify(r, fn(n) => { sleep(800) n + 1 }))
  sleep(30)
  task-group(fn() => { spawn(fn() => shield(fn() => ref-modify(r, fn(n) => n * 10))) sleep(20) })
  await(t)
  print(show(ref-read(r)))`, "20"},
	} {
		t.Run(c.name, func(t *testing.T) {
			expectOutput(t, `
bump : (r: Ref<Int>) -> <> () = {
  let old = ref-read(r)
  match ref-cas(r, old, old + 1) { (done, _) => if done then () else bump(r) }
}
spin : (n: Int) -> <> Int = if n == 0 then 0 else spin(n - 1)
main : () -> <io, async, exn> () = {`+c.body+`
}
`, c.want)
		})
	}
}

func TestRefsChangedInOppositeOrder(t *testing.T) {
	_, err := runProgram(`
main : () -> <io, async, exn> () = {
  let a = ref-new(1)
  let b = ref-new(1)
  let t = spawn(fn() => ref-modify(a, fn(n) => { sleep(50) n + ref-modify(b, fn(m) => m + 1) }))
  ref-modify(b, fn(n) => { sleep(50) n + ref-modify(a, fn(m) => m + 1) })
  await(t)
  print("done")
}
`, "")
	if err == nil || !strings.Contains(err.Error(), "tasks wait for each other") {
		t.Fatalf("expected the circle to be reported, got %v", err)
	}
}
