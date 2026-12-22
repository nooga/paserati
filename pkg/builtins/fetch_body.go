package builtins

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"

	"golang.org/x/text/encoding/unicode"

	"github.com/nooga/paserati/pkg/vm"
)

// Bodies of requests and responses
// (https://fetch.spec.whatwg.org/#body-mixin).

// fetchBody is the body of a Request or a Response; nil is a null body.
//
// The bytes come from source, or, for a body that a script gave as a
// ReadableStream, only from that stream. A body with a source gets its stream
// when a script asks for it, except that the stream of a response from the
// network is there from the start and is fed along with source.
type fetchBody struct {
	source *bodySource
	stream vm.Value
	state  *readableStreamState // of stream; nil until there is one
	used   bool                 // text() and the like took the bytes
}

// newFetchBody creates the body with the given bytes.
func newFetchBody(data []byte) *fetchBody {
	source := newBodySource()
	source.buf.Write(data)
	source.finish(nil)
	return &fetchBody{source: source}
}

// disturbed reports whether anything was read from b (bodyUsed).
func (b *fetchBody) disturbed() bool {
	return b != nil && (b.used || b.state != nil && b.state.disturbed)
}

// unusable reports whether b can no longer be read as a whole.
func (b *fetchBody) unusable() bool {
	return b.disturbed() || b != nil && b.state != nil && b.state.locked
}

// streamValue is the body attribute.
func (b *fetchBody) streamValue(vmi *vm.VM) vm.Value {
	if b == nil {
		return vm.Null
	}
	if b.state == nil {
		data, _ := b.source.wait() // final: a body still arriving has a stream
		stream, controller := NewHostFedReadableStream(vmi)
		if b.used {
			controller.state.lock()
		} else if len(data) > 0 {
			controller.EnqueueBytes(data)
		}
		controller.Close()
		b.stream, b.state = stream, controller.state
	}
	return b.stream
}

// take marks b as used and returns a body with its bytes for another owner.
func (b *fetchBody) take() *fetchBody {
	if b == nil {
		return nil
	}
	moved := *b
	b.used = true
	return &moved
}

// clone returns a second body with the same bytes. b must be usable.
func (b *fetchBody) clone(vmi *vm.VM) (*fetchBody, error) {
	if b == nil {
		return nil, nil
	}
	if b.state == nil {
		return &fetchBody{source: b.source}, nil
	}
	first, second, err := b.state.tee()
	if err != nil {
		return nil, err
	}
	object := func(state *readableStreamState) vm.Value {
		return createReadableStreamObject(vmi, state, vmi.ReadableStreamPrototype, vmi.ReadableStreamReaderPrototype)
	}
	b.stream, b.state = object(first), first
	return &fetchBody{source: b.source, stream: object(second), state: second}, nil
}

// collect passes all bytes of b to then, or else the reason why they cannot be
// had. It must be called, and calls then, on the VM's goroutine; if the bytes
// are known it does so before it returns.
func (b *fetchBody) collect(vmi *vm.VM, then func(data []byte, failure *vm.Value)) {
	if b == nil {
		then(nil, nil)
		return
	}
	if b.unusable() {
		reason := newTypeErrorValue(vmi, "Body is unusable: Body has already been read")
		then(nil, &reason)
		return
	}
	b.used = true
	if b.state != nil {
		b.state.lock()
	}
	if b.source == nil {
		b.collectStream(vmi, nil, then)
		return
	}
	settle := func() {
		data, err := b.source.wait()
		if err != nil {
			reason := newTypeErrorValue(vmi, err.Error())
			then(nil, &reason)
			return
		}
		then(data, nil)
	}
	if b.source.isDone() {
		settle()
		return
	}
	// Wait elsewhere, and queue the rest before EndExternalOp so that the
	// runtime cannot go idle between the two (#238).
	rt := vmi.GetAsyncRuntime()
	rt.BeginExternalOp()
	go func() {
		defer rt.EndExternalOp()
		_, _ = b.source.wait()
		rt.ScheduleMicrotask(settle)
	}()
}

// collectStream is collect for a body that is only a stream; data is what it
// gave so far.
func (b *fetchBody) collectStream(vmi *vm.VM, data []byte, then func(data []byte, failure *vm.Value)) {
	read := b.state.read()
	vmi.AddPromiseReaction(read, true, func(result vm.Value) {
		obj := result.AsPlainObject()
		if done, _ := obj.GetOwn("done"); done.IsBoolean() && done.AsBoolean() {
			then(data, nil)
			return
		}
		chunk, _ := obj.GetOwn("value")
		if chunk.Type() != vm.TypeTypedArray || chunk.AsTypedArray().GetElementType() != vm.TypedArrayUint8 {
			reason := newTypeErrorValue(vmi, "Received non-Uint8Array chunk")
			then(nil, &reason)
			return
		}
		more, _ := bufferSourceBytes(chunk)
		b.collectStream(vmi, append(data, more...), then)
	})
	vmi.AddPromiseReaction(read, false, func(reason vm.Value) { then(nil, &reason) })
}

// consume is the promise for what convert makes of the bytes of b. convert
// can create objects and run script code: it is only called on the VM's
// goroutine.
func (b *fetchBody) consume(vmi *vm.VM, convert func(data []byte) (vm.Value, error)) vm.Value {
	promise := vmi.NewPendingPromise()
	b.collect(vmi, func(data []byte, failure *vm.Value) {
		if failure != nil {
			vmi.RejectPromise(promise.AsPromise(), *failure)
			return
		}
		result, err := convert(data)
		if err != nil {
			vmi.RejectPromise(promise.AsPromise(), errorValueFromGoError(err))
			return
		}
		vmi.ResolvePromise(promise.AsPromise(), result)
	})
	return promise
}

// defineBodyMembers defines the members that Request and Response share. of
// returns the body and the headers of an instance.
func defineBodyMembers[S any](c *webClass[S], of func(s S) (*fetchBody, *FetchHeaders)) {
	vmi := c.vmi
	c.getter("body", func(s S) vm.Value {
		b, _ := of(s)
		return b.streamValue(vmi)
	})
	c.getter("bodyUsed", func(s S) vm.Value {
		b, _ := of(s)
		return vm.BooleanValue(b.disturbed())
	})
	reader := func(name string, convert func(data []byte, contentType string) (vm.Value, error)) {
		c.promiseMethod(name, func(s S) vm.Value {
			b, headers := of(s)
			contentType, _ := headers.get("Content-Type")
			return b.consume(vmi, func(data []byte) (vm.Value, error) { return convert(data, contentType) })
		})
	}
	reader("arrayBuffer", func(data []byte, _ string) (vm.Value, error) { return newArrayBufferValue(data), nil })
	reader("blob", func(data []byte, contentType string) (vm.Value, error) {
		return NewBlobValue(vmi, data, blobTypeFromContentType(contentType)), nil
	})
	reader("bytes", func(data []byte, _ string) (vm.Value, error) { return bytesToValue(data), nil })
	reader("formData", func(data []byte, contentType string) (vm.Value, error) {
		return parseFormData(vmi, contentType, data)
	})
	// The same result as JSON.parse(await r.text()) (paserati#522).
	reader("json", func(data []byte, _ string) (vm.Value, error) { return jsonParseText(vmi, decodeUTF8(data)) })
	reader("text", func(data []byte, _ string) (vm.Value, error) { return vm.NewString(decodeUTF8(data)), nil })
}

// extractBody makes a body of a BodyInit and returns it with the Content-Type
// that goes with it, or "". headers are those given with the body.
//
// Beyond the standard, an object without a string form of its own is sent as
// JSON, and so is an array if headers say that the body is JSON.
func extractBody(vmi *vm.VM, init vm.Value, headers *FetchHeaders) (*fetchBody, string, error) {
	if data, ok := bufferSourceBytes(init); ok {
		return newFetchBody(data), "", nil
	}
	if blob, ok := webState[*Blob](init); ok {
		return newFetchBody(blob.data), blob.mimeType, nil
	}
	if fd, ok := webState[*FormData](init); ok {
		data, contentType := encodeMultipart(fd)
		return newFetchBody(data), contentType, nil
	}
	if state, ok := webState[*readableStreamState](init); ok {
		if state.locked || state.disturbed {
			return nil, "", vmi.NewTypeError("Response body object should not be disturbed or locked")
		}
		return &fetchBody{stream: init, state: state}, "", nil
	}
	contentType := "text/plain;charset=UTF-8"
	if _, ok := webState[*searchParams](init); ok {
		contentType = formURLEncoded + ";charset=UTF-8"
	} else if init.IsObject() {
		// A host may have a URLSearchParams of its own.
		tag, err := vmi.ReflectGetSymbolProperty(init, SymbolToStringTag)
		if err != nil {
			return nil, "", err
		}
		if tag.IsString() && tag.ToString() == "URLSearchParams" {
			contentType = formURLEncoded + ";charset=UTF-8"
		}
		asJSON := false
		if init.Type() == vm.TypeArray {
			given, _ := headers.get("Content-Type")
			asJSON = strings.Contains(strings.ToLower(given), "application/json")
		} else {
			toString, err := vmi.GetProperty(init, "toString")
			if err != nil {
				return nil, "", err
			}
			ordinary, err := vmi.GetProperty(vmi.ObjectPrototype, "toString")
			if err != nil {
				return nil, "", err
			}
			asJSON = !toString.IsCallable() || toString.StrictlyEquals(ordinary)
		}
		if asJSON {
			text, err := jsonText(vmi, init)
			return newFetchBody([]byte(text)), contentType, err
		}
	}
	text, err := toUSVString(vmi, init)
	return newFetchBody([]byte(text)), contentType, err
}

// jsonText is JSON.stringify(v), with a TypeError if that is undefined.
func jsonText(vmi *vm.VM, v vm.Value) (string, error) {
	holder := vm.NewObject(vmi.ObjectPrototype)
	holder.AsPlainObject().SetOwn("", v)
	text, err := stringifyValueToJSONWithVisited(vmi, v, make(map[uintptr]bool), "", "", "", holder, vm.Undefined, nil)
	if err == nil && text == "" {
		err = vmi.NewTypeError("Value is not JSON serializable")
	}
	return text, err
}

const formURLEncoded = "application/x-www-form-urlencoded"

// encodeMultipart is fd as a multipart/form-data message, and its
// Content-Type.
func encodeMultipart(fd *FormData) (data []byte, contentType string) {
	boundary := fmt.Sprintf("----formdata-paserati-%012d", rand.Int64N(1e12))
	crlf := func(s string) string {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
		return strings.ReplaceAll(s, "\n", "\r\n")
	}
	quote := strings.NewReplacer("\n", "%0A", "\r", "%0D", `"`, "%22").Replace
	var out bytes.Buffer
	for _, entry := range fd.entries {
		fmt.Fprintf(&out, "--%s\r\nContent-Disposition: form-data; name=\"%s\"", boundary, quote(crlf(entry.name)))
		if blob, ok := webState[*Blob](entry.value); ok {
			mimeType := blob.mimeType
			if mimeType == "" {
				mimeType = "application/octet-stream"
			}
			fmt.Fprintf(&out, "; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n", quote(entry.filename), mimeType)
			out.Write(blob.data)
		} else {
			fmt.Fprintf(&out, "\r\n\r\n%s", crlf(entry.value.ToString()))
		}
		out.WriteString("\r\n")
	}
	fmt.Fprintf(&out, "--%s--\r\n", boundary)
	return out.Bytes(), "multipart/form-data; boundary=" + boundary
}

// parseFormData reads a body as the form its Content-Type says it is.
func parseFormData(vmi *vm.VM, contentType string, data []byte) (vm.Value, error) {
	if blobTypeFromContentType(contentType) != formURLEncoded {
		return parseMultipartFormData(vmi, contentType, data)
	}
	var pairs searchParams
	pairs.parseForm(string(data))
	fd := &FormData{}
	for _, p := range pairs.pairs {
		fd.entries = append(fd.entries, FormDataEntry{name: p[0], value: vm.NewString(p[1])})
	}
	return NewFormDataValue(vmi, fd), nil
}

// decodeUTF8 is "UTF-8 decode": without a byte order mark, and with U+FFFD for
// what is not UTF-8.
func decodeUTF8(data []byte) string {
	out, err := unicode.UTF8BOM.NewDecoder().Bytes(data)
	if err != nil {
		return string(data) // the decoder has no errors
	}
	return string(out)
}

// bodySource holds the bytes of a body as they become known: at once, or bit
// by bit as they arrive from the network. doneCh is closed when the bytes are
// final, after a clean end or an error.
type bodySource struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	err    error
	doneCh chan struct{}
}

func newBodySource() *bodySource { return &bodySource{doneCh: make(chan struct{})} }

// appendChunk adds bytes. It is safe on any goroutine.
func (b *bodySource) appendChunk(chunk []byte) {
	b.mu.Lock()
	b.buf.Write(chunk)
	b.mu.Unlock()
}

// finish marks the bytes as final. It must be called exactly once.
func (b *bodySource) finish(err error) {
	b.mu.Lock()
	b.err = err
	b.mu.Unlock()
	close(b.doneCh)
}

// wait blocks until the bytes are final and returns them, or the error. While
// they are not, never call this on the VM's goroutine: they can take forever.
// The caller must not change the bytes.
func (b *bodySource) wait() ([]byte, error) {
	<-b.doneCh
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Bytes(), b.err
}

// isDone reports whether the bytes are final.
func (b *bodySource) isDone() bool {
	select {
	case <-b.doneCh:
		return true
	default:
		return false
	}
}

// FetchResponse is the state of a Response.
type FetchResponse struct {
	Status     int
	StatusText string
	URL        string
	Headers    *FetchHeaders
	headersObj vm.Value // the Headers object for Headers, once asked for
	body       *fetchBody
	Redirected bool   // whether this is the result of a redirect
	Type       string // "basic", "cors", "default", "error", "opaque" or "opaqueredirect"
}

// newResponse creates the state of a response made by a script from init, a
// ResponseInit, and bodyOf, which returns the body and its Content-Type.
func newResponse(vmi *vm.VM, init vm.Value, bodyOf func(headers *FetchHeaders) (*fetchBody, string, error)) (*FetchResponse, error) {
	r := &FetchResponse{Status: 200, Headers: newFetchHeaders(), Type: "default"}
	if !init.IsUndefined() && init.Type() != vm.TypeNull && !isObjectValue(init) {
		return nil, vmi.NewTypeError("Response constructor: Argument 2 cannot be converted to a dictionary.")
	}
	headers, err := headersOfInit(vmi, init)
	if err != nil {
		return nil, err
	}
	if headers != nil {
		r.Headers = headers
	}
	status, err := initMember(vmi, init, "status")
	if err != nil {
		return nil, err
	}
	if !status.IsUndefined() {
		n, err := toIntegerOrInfinityFloat(vmi, status)
		if err != nil {
			return nil, err
		}
		if n < 200 || n > 599 {
			return nil, vmi.NewRangeError(`init["status"] must be in the range of 200 to 599, inclusive.`)
		}
		r.Status = int(n)
	}
	statusText, err := initMember(vmi, init, "statusText")
	if err != nil {
		return nil, err
	}
	if !statusText.IsUndefined() {
		if r.StatusText, err = toByteString(vmi, statusText); err != nil {
			return nil, err
		}
		if strings.ContainsFunc(r.StatusText, func(c rune) bool { return c < ' ' && c != '\t' || c == 0x7F }) {
			return nil, vmi.NewTypeError("Invalid statusText")
		}
	}
	body, contentType, err := bodyOf(r.Headers)
	if err != nil {
		return nil, err
	}
	if body != nil {
		r.body = body
		switch r.Status {
		case http.StatusNoContent, http.StatusResetContent, http.StatusNotModified:
			return nil, vmi.NewTypeError(fmt.Sprintf("Response constructor: Invalid response status code %d", r.Status))
		}
		r.Headers.setDefaultContentType(contentType)
	}
	return r, nil
}

// initMember is the member name of init, a dictionary that can be left out.
func initMember(vmi *vm.VM, init vm.Value, name string) (vm.Value, error) {
	if !isObjectValue(init) {
		return vm.Undefined, nil
	}
	return vmi.GetProperty(init, name)
}

func (h *FetchHeaders) setDefaultContentType(contentType string) {
	if _, ok := h.get("Content-Type"); !ok && contentType != "" {
		h.set("Content-Type", contentType)
	}
}

// installResponse defines the Response global.
func installResponse(ctx *RuntimeContext, headers *webClass[*FetchHeaders]) (*webClass[*FetchResponse], error) {
	vmi := ctx.VM
	c := newWebClass(vmi, "Response", 0, func(args []vm.Value) (*FetchResponse, error) {
		init := vm.Undefined
		if len(args) > 1 {
			init = args[1]
		}
		return newResponse(vmi, init, func(headers *FetchHeaders) (*fetchBody, string, error) {
			if len(args) == 0 || args[0].IsUndefined() || args[0].Type() == vm.TypeNull {
				return nil, "", nil
			}
			return extractBody(vmi, args[0], headers)
		})
	})

	c.getter("type", func(r *FetchResponse) vm.Value { return vm.NewString(r.Type) })
	c.getter("url", func(r *FetchResponse) vm.Value { return vm.NewString(r.URL) })
	c.getter("redirected", func(r *FetchResponse) vm.Value { return vm.BooleanValue(r.Redirected) })
	c.getter("status", func(r *FetchResponse) vm.Value { return vm.NumberValue(float64(r.Status)) })
	c.getter("ok", func(r *FetchResponse) vm.Value { return vm.BooleanValue(r.Status >= 200 && r.Status < 300) })
	c.getter("statusText", func(r *FetchResponse) vm.Value { return vm.NewString(r.StatusText) })
	c.getter("headers", func(r *FetchResponse) vm.Value {
		if !r.headersObj.IsObject() {
			r.headersObj = headers.object(r.Headers)
		}
		return r.headersObj
	})
	c.method("clone", 0, func(r *FetchResponse, _ []vm.Value) (vm.Value, error) {
		if r.body.unusable() {
			return vm.Undefined, vmi.NewTypeError("Response.clone: Body has already been consumed.")
		}
		body, err := r.body.clone(vmi)
		if err != nil {
			return vm.Undefined, err
		}
		copied := *r
		copied.body, copied.headersObj = body, vm.Undefined
		copied.Headers = r.Headers.clone()
		copied.Headers.immutable = r.Headers.immutable
		return c.object(&copied), nil
	})
	defineBodyMembers(c, func(r *FetchResponse) (*fetchBody, *FetchHeaders) { return r.body, r.Headers })

	c.static("error", 0, func([]vm.Value) (vm.Value, error) {
		h := newFetchHeaders()
		h.immutable = true
		return c.object(&FetchResponse{Headers: h, Type: "error"}), nil
	})
	c.static("json", 1, func(args []vm.Value) (vm.Value, error) {
		text, err := jsonText(vmi, args[0])
		if err != nil {
			return vm.Undefined, err
		}
		init := vm.Undefined
		if len(args) > 1 {
			init = args[1]
		}
		r, err := newResponse(vmi, init, func(*FetchHeaders) (*fetchBody, string, error) {
			return newFetchBody([]byte(text)), "application/json", nil
		})
		if err != nil {
			return vm.Undefined, err
		}
		return c.object(r), nil
	})
	c.static("redirect", 1, func(args []vm.Value) (vm.Value, error) {
		location, err := toUSVString(vmi, args[0])
		if err != nil {
			return vm.Undefined, err
		}
		status := 302.0
		if len(args) > 1 && !args[1].IsUndefined() {
			if status, err = toIntegerOrInfinityFloat(vmi, args[1]); err != nil {
				return vm.Undefined, err
			}
		}
		switch status {
		case 301, 302, 303, 307, 308:
		default:
			return vm.Undefined, vmi.NewRangeError("Invalid status code " + vm.NumberValue(status).ToString())
		}
		h := newFetchHeaders()
		h.set("Location", location)
		h.immutable = true
		return c.object(&FetchResponse{Status: int(status), Headers: h, Type: "default"}), nil
	})
	return c, ctx.DefineGlobal("Response", c.ctor)
}

// FetchRequest is the state of a Request.
type FetchRequest struct {
	Method         string
	URL            string
	Headers        *FetchHeaders
	headersObj     vm.Value // the Headers object for Headers, once asked for
	body           *fetchBody
	Cache          string
	Credentials    string
	Destination    string
	Integrity      string
	Keepalive      bool
	Mode           string
	Redirect       string
	Referrer       string
	ReferrerPolicy string
	Signal         vm.Value
}

// newRequest creates a request from the arguments of new Request() or
// fetch(): a URL or another request, whose body moves to the new one, and a
// RequestInit.
func newRequest(vmi *vm.VM, args []vm.Value) (*FetchRequest, error) {
	req := &FetchRequest{
		Method:      http.MethodGet,
		Headers:     newFetchHeaders(),
		Cache:       "default",
		Credentials: "same-origin",
		Mode:        "cors",
		Redirect:    "follow",
		Referrer:    "about:client",
		Signal:      vm.Undefined,
	}
	input, isRequest := webState[*FetchRequest](args[0])
	if isRequest {
		*req = *input
		req.Headers, req.headersObj = input.Headers.clone(), vm.Undefined
	} else {
		u, err := toUSVString(vmi, args[0])
		if err != nil {
			return nil, err
		}
		req.URL = u
	}
	init := vm.Undefined
	if len(args) > 1 {
		init = args[1]
	}
	if !init.IsUndefined() && init.Type() != vm.TypeNull && !isObjectValue(init) {
		return nil, vmi.NewTypeError("Request constructor: Argument 2 cannot be converted to a dictionary.")
	}

	for _, member := range []struct {
		name string
		to   *string
	}{
		{"method", &req.Method}, {"cache", &req.Cache}, {"credentials", &req.Credentials},
		{"integrity", &req.Integrity}, {"mode", &req.Mode}, {"redirect", &req.Redirect},
		{"referrer", &req.Referrer}, {"referrerPolicy", &req.ReferrerPolicy},
	} {
		v, err := initMember(vmi, init, member.name)
		if err != nil {
			return nil, err
		}
		if v.IsUndefined() {
			continue
		}
		if *member.to, err = toUSVString(vmi, v); err != nil {
			return nil, err
		}
	}
	if !isHTTPToken(req.Method) {
		return nil, vmi.NewTypeError(fmt.Sprintf("'%s' is not a valid HTTP method.", req.Method))
	}
	req.Method = strings.ToUpper(req.Method)
	keepalive, err := initMember(vmi, init, "keepalive")
	if err != nil {
		return nil, err
	}
	if !keepalive.IsUndefined() {
		req.Keepalive = keepalive.IsTruthy()
	}
	signal, err := initMember(vmi, init, "signal")
	if err != nil {
		return nil, err
	}
	if signal.Type() == vm.TypeNull {
		req.Signal = vm.Undefined
	} else if !signal.IsUndefined() {
		req.Signal = signal
	}
	headers, err := headersOfInit(vmi, init)
	if err != nil {
		return nil, err
	}
	if headers != nil {
		req.Headers = headers
	}

	body, err := initMember(vmi, init, "body")
	if err != nil {
		return nil, err
	}
	if !body.IsUndefined() && body.Type() != vm.TypeNull {
		extracted, contentType, err := extractBody(vmi, body, req.Headers)
		if err != nil {
			return nil, err
		}
		req.body = extracted
		req.Headers.setDefaultContentType(contentType)
	} else if isRequest {
		if input.body.unusable() {
			return nil, vmi.NewTypeError("Cannot construct a Request with a Request object that has already been used.")
		}
		req.body = input.body.take()
	}
	return req, nil
}

// installRequest defines the Request global.
func installRequest(ctx *RuntimeContext, headers *webClass[*FetchHeaders]) error {
	vmi := ctx.VM
	c := newWebClass(vmi, "Request", 1, func(args []vm.Value) (*FetchRequest, error) { return newRequest(vmi, args) })

	str := func(name string, of func(r *FetchRequest) string) {
		c.getter(name, func(r *FetchRequest) vm.Value { return vm.NewString(of(r)) })
	}
	str("method", func(r *FetchRequest) string { return r.Method })
	str("url", func(r *FetchRequest) string { return r.URL })
	c.getter("headers", func(r *FetchRequest) vm.Value {
		if !r.headersObj.IsObject() {
			r.headersObj = headers.object(r.Headers)
		}
		return r.headersObj
	})
	str("destination", func(r *FetchRequest) string { return r.Destination })
	str("referrer", func(r *FetchRequest) string { return r.Referrer })
	str("referrerPolicy", func(r *FetchRequest) string { return r.ReferrerPolicy })
	str("mode", func(r *FetchRequest) string { return r.Mode })
	str("credentials", func(r *FetchRequest) string { return r.Credentials })
	str("cache", func(r *FetchRequest) string { return r.Cache })
	str("redirect", func(r *FetchRequest) string { return r.Redirect })
	str("integrity", func(r *FetchRequest) string { return r.Integrity })
	c.getter("keepalive", func(r *FetchRequest) vm.Value { return vm.BooleanValue(r.Keepalive) })
	c.getter("signal", func(r *FetchRequest) vm.Value { return r.Signal })
	c.method("clone", 0, func(r *FetchRequest, _ []vm.Value) (vm.Value, error) {
		if r.body.unusable() {
			return vm.Undefined, vmi.NewTypeError("unusable")
		}
		body, err := r.body.clone(vmi)
		if err != nil {
			return vm.Undefined, err
		}
		copied := *r
		copied.body, copied.headersObj = body, vm.Undefined
		copied.Headers = r.Headers.clone()
		return c.object(&copied), nil
	})
	defineBodyMembers(c, func(r *FetchRequest) (*fetchBody, *FetchHeaders) { return r.body, r.Headers })
	return ctx.DefineGlobal("Request", c.ctor)
}
