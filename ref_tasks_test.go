package clank_test

import "testing"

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
  let t = spawn(fn() => ref-modify(r, fn(n) => { sleep(300) n + 1 }))
  sleep(30)
  print(handle show(par-map([1, 2], 2, fn(x) => if x == 1 then { sleep(30) raise("stop") } else ref-modify(r, fn(n) => n + 100))) { return x -> x, raise e resume _ -> e })
  await(t)
  print(show(ref-read(r)))`, "stop\n2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			expectOutput(t, `
bump : (r: Ref<Int>) -> <> () = {
  let old = ref-read(r)
  match ref-cas(r, old, old + 1) { (done, _) => if done then () else bump(r) }
}
main : () -> <io, async, exn> () = {`+c.body+`
}
`, c.want)
		})
	}
}
