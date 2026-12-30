package clank_test

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"
)

func TestWithTimeout(t *testing.T) {
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(stop)

	for _, c := range []struct{ name, body, want string }{
		{"in time", `print(show(with-timeout(5000, fn() => 1 + 1)))`, "Some(2)"},
		{"too slow", `print(show(with-timeout(50, fn() => { sleep(20000) 1 })))`, "None"},
		{"no time at all", `print(show((with-timeout(0, fn() => 1), with-timeout(-5, fn() => 1))))`, "(None, None)"},
		{"a limit past what a clock can hold", `print(show(with-timeout(9000000000000000000, fn() => 1)))`, "Some(1)"},
		{"endless computation", `print(show(with-timeout(50, fn() => forever(0))))`, "None"},
		{"a request", `print(show(with-timeout(50, fn() => http.get("` + server.URL + `"))))`, "None"},
		{"a handler inside doesn't see it", `
  let r = with-timeout(50, fn() => handle { http.get("` + server.URL + `") "answer" } { return x -> x, raise _ resume _ -> "handled" })
  print(show(r))`, "None"},
		{"retrying forever inside", `print(show(with-timeout(50, fn() => insist("` + server.URL + `"))))`, "None"},
		{"a raise goes through", `print(handle show(with-timeout(5000, fn() => { raise("no") 1 })) { return x -> x, raise e resume _ -> e })`, "no"},
		{"goes on after it", `
  let ns = map([1, 60, 2], fn(n) => with-timeout(40, fn() => { let k = n * 10 for i in [1, 2] do sleep(if n > 9 then 9000 else 1) k }))
  print(show(ns))`, "[Some(10), None, Some(20)]"},
		{"the outer limit ends the inner one", `
  print(show(with-timeout(50, fn() => { with-timeout(20000, fn() => sleep(20000)) 1 })))
  print(show(with-timeout(5000, fn() => { let r = with-timeout(50, fn() => sleep(20000)) let p = (r, 1) p })))`, "None\nSome((None, 1))"},
		{"stops tasks started inside", `
  let hits = ref-new(0)
  let r = with-timeout(60, fn() => { spawn(fn() => { sleep(150) ref-write(hits, 1) }) sleep(20000) })
  sleep(250)
  print(show((r, ref-read(hits))))`, "(None, 0)"},
		{"stops a busy task it waits for", `print(show(with-timeout(50, fn() => await(spawn(fn() => forever(0))))))`, "None"},
		{"tasks stopped inside don't fail a group outside", `
  print(show(task-group(fn() => with-timeout(50, fn() => { spawn(fn() => sleep(20000)) sleep(20000) }))))`, "None"},
		{"a task may go on after a call in time", `
  let r = with-timeout(80, fn() => spawn(fn() => { sleep(200) 7 }))
  match r { Some(t) => print(show(await(t))), None => print("late") }`, "7"},
		{"par-map", `print(show(with-timeout(50, fn() => par-map([1, 2, 3], 3, fn(n) => sleep(20000)))))`, "None"},
		{"in par-map each call has its own", `print(show(par-map([1, 20000], 2, fn(n) => with-timeout(100, fn() => { sleep(n) n }))))`, "[Some(1), None]"},
		{"shield finishes first", `
  let done = ref-new(0)
  let r = with-timeout(50, fn() => { shield(fn() => { sleep(150) ref-write(done, 1) }) sleep(20000) })
  print(show((r, ref-read(done))))`, "(None, 1)"},
		{"channels", `
  let (tx, rx) = channel(0)
  print(show((with-timeout(30, fn() => recv(rx)), with-timeout(30, fn() => send(tx, 1)))))`, "(None, None)"},
		{"a ref stays usable", `
  let r = ref-new(1)
  print(show(with-timeout(50, fn() => ref-modify(r, fn(n) => { sleep(20000) n + 1 }))))
  print(show(ref-modify(r, fn(n) => n + 1)))`, "None\n2"},
		{"the group's own cancelling is no failure", `
  let v = task-group(fn() => {
    let (tx, rx) = channel(3)
    for n in [20000, 10, 20000] do spawn(fn() => { sleep(n) send(tx, n) })
    recv(rx)
  })
  print(show(v))`, "10"},
		{"waiting for a task started outside", `
  let t = spawn(fn() => { sleep(400) 7 })
  let r = with-timeout(50, fn() => await(t))
  print(show((r, await(t))))`, "(None, 7)"},
		{"a slow library call", `print(show(with-timeout(50, fn() => iter.count(iter.range(1, 2000000000)))))`, "None"},
		{"an iterator goes on after a pull ran out of time", `
  let (tx, rx) = channel(3)
  let it = iter-recv(rx)
  let r = with-timeout(50, fn() => iter.first(it))
  send(tx, 1)
  print(show((r, iter.first(it))))`, "(None, Some(1))"},
		{"an iterator another task is pulling", `
  let (tx, rx) = channel(3)
  let it = iter-recv(rx)
  let t = spawn(fn() => iter.first(it))
  sleep(30)
  let r = with-timeout(50, fn() => iter.first(it))
  send(tx, 1)
  print(show((r, await(t))))`, "(None, Some(1))"},
		{"a busy ref in a shield", `
  let r = ref-new(1)
  let t = spawn(fn() => ref-modify(r, fn(n) => { sleep(300) n + 1 }))
  sleep(30)
  print(show(await(spawn(fn() => shield(fn() => with-timeout(50, fn() => ref-write(r, 9)))))))
  await(t)
  print(show(ref-read(r)))`, "None\n2"},
		{"tasks from a shield stop once it is done", `
  let hits = ref-new(0)
  let r = with-timeout(60, fn() => {
    shield(fn() => spawn(fn() => { sleep(200) ref-write(hits, 1) }))
    sleep(20000)
  })
  sleep(300)
  print(show((r, ref-read(hits))))`, "(None, 0)"},
		{"a shield covers the tasks it waits for", `
  let done = ref-new(0)
  let r = with-timeout(50, fn() => shield(fn() => { par-map([1, 2], 2, fn(n) => { sleep(150) ref-modify(done, fn(d) => d + n) }) await(spawn(fn() => sleep(20))) }))
  print(show((r, ref-read(done))))`, "(None, 3)"},
		{"a failure in a shield still fails the group", `
  print(handle show(task-group(fn() => {
    spawn(fn() => shield(fn() => { sleep(60) raise("disk full") () }))
    sleep(20)
    5
  })) { return x -> x, raise e resume _ -> e })`, "disk full"},
		{"a failure before the limit still fails the group", `
  print(handle show(task-group(fn() => with-timeout(60, fn() => { spawn(fn() => raise("disk full")) sleep(20000) }))) { return x -> x, raise e resume _ -> e })`, "disk full"},
		{"requests a server is handling go on", `
  let s = srv.new() |> srv.get("/", fn(_) => { sleep(200) srv.res(200, "hi") }) |> srv.start(18944)
  let page = spawn(fn() => http.get("http://127.0.0.1:18944/"))
  let r = with-timeout(80, fn() => sleep(20000))
  print(show((r, await(page).body)))
  srv.stop(s)`, "(None, hi)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			start := time.Now()
			expectOutput(t, `
forever : (n: Int) -> <> Int = forever(n + 1)
insist : (url: Str) -> <io, async, exn> Str = handle { http.get(url) "answer" } { return x -> x, raise _ resume _ -> insist(url) }
main : () -> <io, async, exn> () = {
`+c.body+`
}
`, c.want)
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("took %v", d)
			}
		})
	}
}

// Killing a shell leaves the programs it started running, with its output.
func TestWithTimeoutStopsWaitingForPrograms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	for _, call := range []string{
		`proc.sh("sleep 6; echo done")`,
		`proc.run("sh", ["-c", "sleep 6; echo done"])`,
		`collect(proc.stream("echo one; sleep 6; echo done"))`,
	} {
		start := time.Now()
		expectOutput(t, `
main : () -> <io, async, exn> () = print(show(with-timeout(100, fn() => `+call+`)))
`, "None")
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("%s: took %v", call, d)
		}
	}
}
