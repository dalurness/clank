package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ── HTTP client (http.*) ──

func (vm *VM) builtinHttpRequest(method string) error {
	var bodyStr string
	if method == "POST" || method == "PUT" {
		b, err := vm.popStr()
		if err != nil {
			return err
		}
		bodyStr = b
	}
	url, err := vm.popStr()
	if err != nil {
		return err
	}

	result, err := vm.httpDo("http."+strings.ToLower(method), httpRequest{method: method, url: url, body: bodyStr})
	if err != nil {
		return err
	}
	vm.push(result)
	return nil
}

type httpRequest struct {
	method, url, body string
	headers           [][2]string
	timeout           time.Duration // 0 = the one http.set-timeout gave
}

func (vm *VM) httpDo(name string, r httpRequest) (Value, error) {
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	req, reqErr := http.NewRequestWithContext(vm.ctx, r.method, r.url, body)
	if reqErr != nil {
		return Value{}, vm.raise("E904", fmt.Sprintf("%s: %v", name, reqErr))
	}
	for _, h := range r.headers {
		if strings.EqualFold(h[0], "Host") {
			req.Host = h[1]
		} else {
			req.Header.Add(h[0], h[1])
		}
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	timeout := r.timeout
	if timeout == 0 {
		timeout = 30 * time.Second
		root := vm.root()
		root.mu.Lock()
		if root.httpTimeout > 0 {
			timeout = time.Duration(root.httpTimeout) * time.Millisecond
		}
		root.mu.Unlock()
	}
	client := &http.Client{Timeout: timeout}
	resp, doErr := client.Do(req)
	if doErr != nil {
		if errors.Is(doErr, context.Canceled) {
			return Value{}, vm.trap("E011", "task cancelled")
		}
		return Value{}, vm.raise("E904", fmt.Sprintf("%s: %v", name, doErr))
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return Value{}, vm.raise("E904", fmt.Sprintf("%s: reading response: %v", name, readErr))
	}

	// Build header list as [(Str, Str)]
	var headers []Value
	for k, vals := range resp.Header {
		for _, v := range vals {
			headers = append(headers, ValTuple([]Value{ValStr(k), ValStr(v)}))
		}
	}

	fields := map[string]Value{
		"status":  ValInt(resp.StatusCode),
		"body":    ValStr(string(respBody)),
		"headers": ValList(headers),
	}
	return ValRecord(fields, []string{"status", "body", "headers"}), nil
}

// httpReq is http.req({url, method, headers, body, timeout}); all but the
// url may be left out.
func (vm *VM) httpReq(opts Value) (Value, error) {
	if opts.Tag != TagHEAP || opts.Heap.Kind != KindRecord {
		return Value{}, vm.trap("E002", "http.req: expected a record such as {url: \"...\"}, got "+vm.runtimeTypeTag(opts))
	}
	r := httpRequest{method: "GET"}
	var err error
	for _, field := range opts.Heap.FieldOrder {
		v, name := opts.Heap.Fields[field], "http.req: "+field
		switch field {
		case "url":
			r.url, err = vm.strArg(name, v)
		case "method":
			r.method, err = vm.strArg(name, v)
			r.method = strings.ToUpper(r.method)
		case "body":
			r.body, err = vm.strArg(name, v)
		case "timeout":
			var ms int
			if ms, err = vm.intArg(name, v); err == nil && ms < 1 {
				err = vm.trap("E002", "http.req: timeout must be at least 1 ms")
			}
			r.timeout = time.Duration(ms) * time.Millisecond
		case "headers":
			r.headers, err = vm.headerArg(name, v)
		default:
			err = vm.trap("E002", "http.req: unknown field "+field)
		}
		if err != nil {
			return Value{}, err
		}
	}
	if r.url == "" {
		return Value{}, vm.trap("E002", "http.req: no url")
	}
	return vm.httpDo("http.req", r)
}

// headerArg reads headers given as pairs, like those of a response, or as
// a dict.
func (vm *VM) headerArg(name string, v Value) ([][2]string, error) {
	if v.Tag == TagHEAP && v.Heap.Kind == KindDict {
		v = ValList(v.Heap.Dict.pairs())
	}
	items, err := vm.listArg(name, v)
	if err != nil {
		return nil, err
	}
	headers := make([][2]string, len(items))
	for i, item := range items {
		if item.Tag != TagHEAP || item.Heap.Kind != KindTuple || len(item.Heap.Items) != 2 ||
			item.Heap.Items[0].Tag != TagSTR || item.Heap.Items[1].Tag != TagSTR {
			return nil, vm.trap("E002", name+": expected (name, value) pairs of Str")
		}
		headers[i] = [2]string{item.Heap.Items[0].StrVal, item.Heap.Items[1].StrVal}
	}
	return headers, nil
}

// ── Sleep (async-aware) ──

func (vm *VM) builtinSleep() error {
	ms, err := vm.pop()
	if err != nil {
		return err
	}
	duration := 0
	if ms.Tag == TagINT {
		duration = ms.IntVal
	} else if ms.Tag == TagRAT {
		duration = int(ms.RatVal)
	}
	if duration > 0 {
		timer := time.NewTimer(time.Duration(duration) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			// normal completion
		case <-vm.ctx.Done():
			return vm.trap("E011", "task cancelled")
		}
	}
	vm.push(ValUnit())
	return nil
}
