package builtins

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nooga/paserati/pkg/runtime"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Priority constant for fetch
const PriorityFetch = 200 // After most builtins

// FetchResponseHeaderTimeout bounds how long fetch() waits for response
// headers to arrive before failing with a network error; it does not bound
// reading the body afterward (see doFetchRequestWithContext). Defaults to
// 30s. A host embedding this engine may set this (before any fetch() call -
// it is read fresh per-request, on the VM's goroutine) to match its own configurable timeout, or to 0 to
// disable the timeout entirely (#290).
var FetchResponseHeaderTimeout = 30 * time.Second

// FetchProxy selects the proxy to use for a given outbound fetch() request,
// in the same shape as http.Transport.Proxy. Defaults to
// http.ProxyFromEnvironment so the standard HTTP_PROXY/HTTPS_PROXY/NO_PROXY
// environment variables are respected without any host-side configuration -
// http.Transport's own zero value leaves this nil, which silently makes
// direct connections instead of erroring, so this default matters. A host
// may override it (e.g. to force a specific proxy, or nil to disable
// proxying) before any fetch() call (#290).
var FetchProxy func(*http.Request) (*url.URL, error) = http.ProxyFromEnvironment

// FetchRootCAs, if set, chooses the certificate authorities an https:
// fetch() accepts. It is asked once per request, on the VM's goroutine just
// before the request starts, so a host may answer differently for each VM
// and change its answer while scripts run; redirects of one request share
// the answer. Nothing is reused between requests, so an earlier, successful
// handshake cannot stand in for a check against the current list.
//
// Returning nil, like leaving FetchRootCAs nil, means the system's store.
// The returned pool replaces that store rather than adding to it: an empty
// pool (x509.NewCertPool()) refuses every server, and a host that wants
// both starts from x509.SystemCertPool(). The pool is copied, so the host may
// go on changing it.
//
// It is deliberately a list of authorities and not a *tls.Config: the chain,
// the validity period and the host name are always checked (#822).
var FetchRootCAs func(vmInstance *vm.VM) *x509.CertPool

// fetchTransport builds the transport of one request, from the settings as
// they are now. Call it on the VM's goroutine.
func fetchTransport(vmInstance *vm.VM) *http.Transport {
	transport := &http.Transport{
		Proxy:                 FetchProxy,
		ResponseHeaderTimeout: FetchResponseHeaderTimeout,
	}
	if FetchRootCAs != nil {
		if roots := FetchRootCAs(vmInstance); roots != nil {
			transport.TLSClientConfig = &tls.Config{RootCAs: roots.Clone()}
			// A transport with its own TLS settings is HTTP/1 only unless asked.
			transport.ForceAttemptHTTP2 = true
		}
	}
	return transport
}

type FetchInitializer struct{}

func (f *FetchInitializer) Name() string {
	return "fetch"
}

func (f *FetchInitializer) Priority() int {
	return PriorityFetch
}

func (f *FetchInitializer) InitTypes(ctx *TypeContext) error {
	headersType, headersInitType := headersTypes()
	headersConstructorType := types.NewObjectType().
		WithConstructSignature(types.SigOptional([]types.Type{headersInitType}, headersType, []bool{true})).
		WithProperty("prototype", headersType)

	if err := ctx.DefineGlobal("Headers", headersConstructorType); err != nil {
		return err
	}

	// Response type with all standard properties and methods
	responseType := types.NewObjectType().
		WithProperty("ok", types.Boolean).
		WithProperty("status", types.Number).
		WithProperty("statusText", types.String).
		WithProperty("url", types.String).
		WithProperty("headers", headersType).
		WithProperty("body", types.Any). // ReadableStream or null (#205)
		WithProperty("bodyUsed", types.Boolean).
		WithProperty("redirected", types.Boolean).
		WithProperty("type", types.String).
		WithProperty("text", types.NewSimpleFunction([]types.Type{}, types.Any)).        // Returns Promise<string>
		WithProperty("json", types.NewSimpleFunction([]types.Type{}, types.Any)).        // Returns Promise<any>
		WithProperty("blob", types.NewSimpleFunction([]types.Type{}, types.Any)).        // Returns Promise<Blob>
		WithProperty("arrayBuffer", types.NewSimpleFunction([]types.Type{}, types.Any)). // Returns Promise<ArrayBuffer>
		WithProperty("bytes", types.NewSimpleFunction([]types.Type{}, types.Any)).       // Returns Promise<Uint8Array>
		WithProperty("formData", types.NewSimpleFunction([]types.Type{}, types.Any)).    // Returns Promise<FormData>
		WithProperty("clone", types.NewSimpleFunction([]types.Type{}, types.Any))        // Returns Response

	// ResponseInit type
	responseInitType := types.NewObjectType().
		WithOptionalProperty("status", types.Number).
		WithOptionalProperty("statusText", types.String).
		WithOptionalProperty("headers", headersInitType)

	// Response constructor type
	responseConstructorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{}, responseType).                            // Response()
		WithSimpleCallSignature([]types.Type{types.Any}, responseType).                   // Response(body)
		WithSimpleCallSignature([]types.Type{types.Any, responseInitType}, responseType). // Response(body, init)
		WithProperty("prototype", responseType).
		WithProperty("error", types.NewSimpleFunction([]types.Type{}, responseType)).                                                     // Response.error()
		WithProperty("redirect", types.NewOptionalFunction([]types.Type{types.String, types.Number}, responseType, []bool{false, true})). // Response.redirect(url, status?)
		WithProperty("json", types.NewOptionalFunction([]types.Type{types.Any, responseInitType}, responseType, []bool{false, true}))     // Response.json(data, init?)

	if err := ctx.DefineGlobal("Response", responseConstructorType); err != nil {
		return err
	}

	// RequestInit type with all standard options
	requestInitType := types.NewObjectType().
		WithOptionalProperty("method", types.String).
		WithOptionalProperty("headers", headersInitType).
		WithOptionalProperty("body", types.NewUnionType(types.String, types.NewObjectType(), types.Null)).
		WithOptionalProperty("signal", types.Any).         // AbortSignal
		WithOptionalProperty("redirect", types.String).    // "follow" | "error" | "manual"
		WithOptionalProperty("credentials", types.String). // "omit" | "same-origin" | "include"
		WithOptionalProperty("cache", types.String).       // cache mode
		WithOptionalProperty("mode", types.String).        // CORS mode
		WithOptionalProperty("referrer", types.String).
		WithOptionalProperty("referrerPolicy", types.String).
		WithOptionalProperty("integrity", types.String).
		WithOptionalProperty("keepalive", types.Boolean)

	// Request type with all standard properties and methods
	requestType := types.NewObjectType().
		WithProperty("method", types.String).
		WithProperty("url", types.String).
		WithProperty("headers", headersType).
		WithProperty("body", types.Any). // ReadableStream or null
		WithProperty("bodyUsed", types.Boolean).
		WithProperty("cache", types.String).
		WithProperty("credentials", types.String).
		WithProperty("destination", types.String).
		WithProperty("integrity", types.String).
		WithProperty("keepalive", types.Boolean).
		WithProperty("mode", types.String).
		WithProperty("redirect", types.String).
		WithProperty("referrer", types.String).
		WithProperty("referrerPolicy", types.String).
		WithProperty("signal", types.Any).                                               // AbortSignal
		WithProperty("clone", types.NewSimpleFunction([]types.Type{}, types.Any)).       // Returns Request
		WithProperty("arrayBuffer", types.NewSimpleFunction([]types.Type{}, types.Any)). // Returns Promise<ArrayBuffer>
		WithProperty("blob", types.NewSimpleFunction([]types.Type{}, types.Any)).        // Returns Promise<Blob>
		WithProperty("bytes", types.NewSimpleFunction([]types.Type{}, types.Any)).       // Returns Promise<Uint8Array>
		WithProperty("formData", types.NewSimpleFunction([]types.Type{}, types.Any)).    // Returns Promise<FormData>
		WithProperty("json", types.NewSimpleFunction([]types.Type{}, types.Any)).        // Returns Promise<any>
		WithProperty("text", types.NewSimpleFunction([]types.Type{}, types.Any))         // Returns Promise<string>

	_, urlType := urlTypes()
	stringOrURL := types.NewUnionType(types.String, urlType)

	// Request constructor type
	requestConstructorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{stringOrURL}, requestType).                  // Request(url)
		WithSimpleCallSignature([]types.Type{stringOrURL, requestInitType}, requestType). // Request(url, init)
		WithSimpleCallSignature([]types.Type{requestType}, requestType).                  // Request(request)
		WithSimpleCallSignature([]types.Type{requestType, requestInitType}, requestType). // Request(request, init)
		WithProperty("prototype", requestType)

	if err := ctx.DefineGlobal("Request", requestConstructorType); err != nil {
		return err
	}

	// fetch function type: (url: string | URL | Request, init?: RequestInit) => Promise<Response>
	// Second parameter is optional
	fetchType := types.NewOptionalFunction(
		[]types.Type{types.NewUnionType(types.String, urlType, requestType), requestInitType},
		types.Any,
		[]bool{false, true}, // url/request is required, init is optional
	)

	return ctx.DefineGlobal("fetch", fetchType)
}

func (f *FetchInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	headersClass, err := installHeaders(ctx)
	if err != nil {
		return err
	}
	responseClass, err := installResponse(ctx, headersClass)
	if err != nil {
		return err
	}
	if err := installRequest(ctx, headersClass); err != nil {
		return err
	}

	// Create fetch function - truly async via goroutines
	fetchFn := vm.NewNativeFunction(2, false, "fetch", func(args []vm.Value) (vm.Value, error) {
		if len(args) < 1 {
			return vmInstance.NewRejectedPromise(newTypeErrorValue(vmInstance, missingArguments("fetch", 1, 0))), nil
		}
		// Reading the arguments can run script code (iterators, getters),
		// which the request goroutine below must not.
		request, err := newRequest(vmInstance, args)
		if err != nil {
			return settledPromise(vmInstance, vm.Undefined, err), nil
		}

		// Check for pre-aborted signal synchronously before spawning goroutine
		// This avoids race conditions with very fast abort checks
		var signalObj *vm.PlainObject
		if request.Signal.Type() == vm.TypeObject {
			signalObj = request.Signal.AsPlainObject()
			if aborted, exists := signalObj.GetOwn("aborted"); exists && aborted.IsBoolean() && aborted.AsBoolean() {
				reason := "signal is aborted without reason"
				if r, exists := signalObj.GetOwn("reason"); exists && r.Type() != vm.TypeUndefined {
					reason = reasonToMessage(r)
				}
				return vmInstance.NewRejectedPromise(newAbortErrorValue(vmInstance, reason)), nil
			}
		}

		// Create pending promise
		promise := vmInstance.NewPendingPromise()
		promiseObj := promise.AsPromise()

		// Get the async runtime to track external operations
		rt := vmInstance.GetAsyncRuntime()

		// Create a cancellable context for the request
		ctx, cancel := context.WithCancel(context.Background())

		// If we have a signal, cancel the request's context the moment it
		// fires "abort" - registered through the signal's own
		// addEventListener, the same path user code would use, right here
		// on this native call's own goroutine (fetch() itself always runs
		// on the VM's goroutine; only the request below is backgrounded).
		// abort() dispatches synchronously and always from that same VM
		// goroutine too - directly from a script's controller.abort() call,
		// or from a due timer's RunDueTimers callback (AbortSignal.timeout(),
		// #374) - so this callback firing, and the SetOwn writes it
		// triggers, never race this function's own background request
		// goroutine. That's why this isn't a 10ms-poll of signalObj's
		// properties from that goroutine like it used to be: GetOwn/SetOwn
		// aren't synchronized for concurrent access, and polling from a
		// second goroutine while abort() writes from this one was a real
		// (if narrow) data race - `go test -race` catches it as soon as an
		// abort can happen without user code on the VM goroutine ever
		// observing it first, which is exactly what an async timer fire
		// looks like.
		if signalObj != nil {
			if addListenerFn, exists := signalObj.GetOwn("addEventListener"); exists && addListenerFn.IsCallable() {
				onAbort := vm.NewNativeFunction(1, false, "", func(_ []vm.Value) (vm.Value, error) {
					cancel() // context.CancelFunc is idempotent; abort() itself only ever fires once anyway.
					return vm.Undefined, nil
				})
				_, _ = vmInstance.Call(addListenerFn, request.Signal, []vm.Value{vm.NewString("abort"), onAbort})
			}
		}

		// Perform HTTP request asynchronously in a goroutine. On a response
		// that streams (the common case, #205), cancel/rt outlive this
		// goroutine and are discharged later by the body-drain goroutine
		// doFetchRequestWithContext starts instead, *after* doFetchRequestWithContext
		// has already resolved promiseObj itself (#238); on an early-return
		// error, *this* goroutine owns them, and must discharge them only
		// after settling the promise below (#213 - see the doc comment on
		// doFetchRequestWithContext for why the order matters: cancel()/
		// rt.EndExternalOp() wake the driver's event-loop drain, and doing
		// that before the rejection is scheduled can make the drain exit
		// with the promise settled but its continuation never resumed).
		request.body.collect(vmInstance, func(data []byte, failure *vm.Value) {
			if failure != nil {
				cancel()
				vmInstance.RejectPromise(promiseObj, *failure)
				return
			}
			var body io.Reader
			if request.body != nil {
				body = bytes.NewReader(data)
			}
			transport := fetchTransport(vmInstance)
			// Mark that we're starting an external async operation
			rt.BeginExternalOp()
			go func() {
				err := doFetchRequestWithContext(ctx, cancel, rt, vmInstance, transport, promiseObj, responseClass, request, body)

				if err != nil {
					// Classify by the error type doFetchRequestWithContext
					// returned, *not* ctx.Err(): a naive post-hoc ctx.Err() ==
					// context.Canceled check can't tell a real abort from a
					// plain network error once cleanup (which cancels ctx) has
					// run - and per the above, cleanup must run before we reach
					// this line for the case that actually reached this code -
					// so this checks the error's own type instead (#213: this
					// branch used to be checked via ctx.Err(), which was always
					// true here, so every non-abort failure falsely rejected as
					// AbortError instead of the real error).
					if _, ok := errors.AsType[*AbortError](err); ok {
						reason := "The operation was aborted"
						if signalObj != nil {
							if r, exists := signalObj.GetOwn("reason"); exists && r.Type() != vm.TypeUndefined {
								reason = reasonToMessage(r)
							}
						}
						vmInstance.RejectPromise(promiseObj, newAbortErrorValue(vmInstance, reason))
					} else {
						vmInstance.RejectPromise(promiseObj, newTypeErrorValue(vmInstance, err.Error()))
					}
					// Settled above; safe to wake the driver's drain loop now.
					cancel()
					rt.EndExternalOp()
				}
				// Success: doFetchRequestWithContext already resolved promiseObj
				// and handed cancel/rt off to its own body-drain goroutine.
			}()
		})

		return promise, nil
	})

	return ctx.DefineGlobal("fetch", fetchFn)
}

// newErrorValueWithPrototype builds an Error-shaped instance directly as
// data - NOT by calling the Error/TypeError constructor (vm.Call). fetch()'s
// completion runs on its own goroutine, off the VM's own goroutine, and
// vm.Call mutates shared VM fields (currentThis/currentNewTarget) around
// the native call with no synchronization against the main interpreter
// loop; building the instance by hand instead only touches data freshly
// allocated for this call, which is safe from any goroutine.
func newErrorValueWithPrototype(proto vm.Value, name, message string) vm.Value {
	errVal := vm.NewObject(proto)
	obj := errVal.AsPlainObject()
	obj.SetOwnNonEnumerable("name", vm.NewString(name))
	obj.SetOwnNonEnumerable("message", vm.NewString(message))
	return errVal
}

// reasonToMessage renders an AbortSignal's `reason` as a message string for
// fetch()'s own synthesized AbortError. Every call site here runs off the
// main VM goroutine (see newErrorValueWithPrototype above for why), which
// rules out invoking a JS-level toString() to stringify an arbitrary
// object reason - so an Error-shaped reason (an own "name"/"message" pair
// of *data* properties, exactly what newErrorValueWithPrototype itself
// builds - AbortController's default reason, AbortSignal.timeout()'s
// TimeoutError, etc.) is rendered the way Error.prototype.toString would
// ("name: message"), read directly via GetOwn rather than a getter call.
// A string reason is used as-is; anything else falls back to
// Value.ToString(), which degrades to "[object Object]" for an arbitrary
// non-Error object reason - the same unhelpful-but-harmless default a bare
// Error()'s toString would give for a message that isn't a string.
func reasonToMessage(reason vm.Value) string {
	if reason.Type() == vm.TypeObject {
		obj := reason.AsPlainObject()
		nameVal, hasName := obj.Get("name")
		msgVal, hasMsg := obj.Get("message")
		if hasName || hasMsg {
			name := "Error"
			if hasName && nameVal.Type() == vm.TypeString {
				name = nameVal.ToString()
			}
			if hasMsg && msgVal.Type() == vm.TypeString && msgVal.ToString() != "" {
				return name + ": " + msgVal.ToString()
			}
			return name
		}
	}
	return reason.ToString()
}

// newAbortErrorValue builds a real Error instance (name "AbortError") so a
// fetch() abort rejects with an actual Error object rather than a bare
// string (#214) - there is no DOMException in this runtime to construct
// instead.
func newAbortErrorValue(vmInstance *vm.VM, message string) vm.Value {
	return newErrorValueWithPrototype(vmInstance.ErrorPrototype, "AbortError", message)
}

// newTypeErrorValue builds a real TypeError instance - what a network
// failure rejects fetch() with per spec - instead of a bare string (#214).
// Safe to call from any goroutine; see newErrorValueWithPrototype.
func newTypeErrorValue(vmInstance *vm.VM, message string) vm.Value {
	return newErrorValueWithPrototype(vmInstance.TypeErrorPrototype, "TypeError", message)
}

// bytesToValue creates a Uint8Array with a copy of data.
func bytesToValue(data []byte) vm.Value {
	return vm.NewTypedArray(vm.TypedArrayUint8, newArrayBufferValue(data).AsArrayBuffer(), 0, -1)
}

// blobTypeFromContentType approximates the Fetch spec's Body.blob() "get the
// MIME type" step: the MIME essence - type/subtype, without any
// ";charset=..." parameters - lowercased, or "" if the header is absent.
// Unlike the spec, this doesn't validate the essence as a real MIME type
// (e.g. a garbage header like "not-a-mime-type" passes through unchanged
// instead of yielding ""); good enough for undici's instanceof-based
// Blob-shape checks without a full MIME parser.
func blobTypeFromContentType(contentType string) string {
	essence := strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0])
	return strings.ToLower(essence)
}

// doFetchRequestWithContext performs the HTTP request with context support
// for cancellation. On any early return (parse error, network error, no
// response) it leaves cancel/rt untouched and the promise unsettled - the
// caller must reject the promise with the returned error and only then
// discharge cancel/rt itself: cancel()/rt.EndExternalOp() wake the driver's
// event-loop drain immediately, and if that happened before the promise
// reaction is scheduled, the drain can see nothing pending and return,
// leaving the promise settled but its `await`/`.then()` continuation never
// resumed (previously masked by #213, which made this path effectively dead
// code - see the fetchFn caller for where settlement happens first). On
// success (#205) the response resolves as soon as headers arrive - real
// fetch()/spec semantics, and required so an SSE body that never EOFs
// doesn't block the fetch() promise forever - and this function resolves
// promiseObj itself, synchronously, *before* spawning the goroutine that
// streams the body into a ReadableStream and only then discharges cancel/rt.
// That ordering is required, not cosmetic (#238): the body-drain goroutine
// can finish arbitrarily fast (an empty or already-buffered body EOFs
// immediately) and its rt.EndExternalOp() can otherwise race the promise
// settlement on a completely unsynchronized goroutine - if the external-op
// count reaches zero before the promise is actually resolved, a top-level
// await polling in the gap between those two events sees no pending
// microtasks, no pending external ops, and a still-pending promise, and
// falsely reports deadlock even though the promise was about to settle.
// Resolving here, strictly before the `go func(){...}()` below even starts,
// makes that ordering impossible instead of merely unlikely. The caller
// must NOT resolve/reject promiseObj again in the success case.
//
// It does not look at the request's signal: this is a goroutine of its own,
// and reading the signal here would race with abort(). A signal that was
// already aborted is caught before the goroutine starts, and a later abort
// cancels ctx (#374).
func doFetchRequestWithContext(ctx context.Context, cancel context.CancelFunc, rt runtime.AsyncRuntime, vmInstance *vm.VM, transport *http.Transport, promiseObj *vm.PromiseObject, responses *webClass[*FetchResponse], request *FetchRequest, body io.Reader) error {
	// Track if we were redirected
	redirected := false

	// Create HTTP client with a timeout on getting a response at all, but not
	// on reading the body afterward - a real (e.g. SSE) stream can run far
	// longer than 30s and must not be killed mid-read (#205).
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 0 {
				redirected = true
			}
			switch request.Redirect {
			case "error":
				return errors.New("fetch redirect not allowed")
			case "manual":
				return http.ErrUseLastResponse
			default: // "follow"
				if len(via) >= 20 {
					return errors.New("too many redirects")
				}
				return nil
			}
		},
	}

	// Create request with context for cancellation support
	req, err := http.NewRequestWithContext(ctx, request.Method, request.URL, body)
	if err != nil {
		return err
	}

	// Set headers
	req.Header = request.Headers.wire()

	// Perform request - blocks until headers arrive (or ResponseHeaderTimeout
	// fires), not until the body is fully read.
	resp, err := client.Do(req)
	if err != nil {
		// A canceled ctx here means the abort-signal poller genuinely fired
		// cancel() concurrently (this function no longer cancels ctx itself
		// before returning - see the doc comment above, #213) - so this
		// correctly distinguishes a real abort from a plain network error.
		if ctx.Err() == context.Canceled {
			return &AbortError{Message: "The operation was aborted"}
		}
		return err
	}

	// Create response headers
	responseHeaders := headersFromWire(resp.Header)
	responseHeaders.immutable = true

	// Determine response type
	responseType := "basic"
	respURL := resp.Request.URL.String()
	if respURL != request.URL {
		// Different origin after redirect
		responseType = "cors"
	}

	// Headers are in hand: hand off cancel/rt to the body-drain goroutine
	// below instead of discharging them when this function returns.
	bodyStream, controller := NewHostFedReadableStream(vmInstance)
	source := newBodySource()

	response := &FetchResponse{
		Status:     resp.StatusCode,
		StatusText: strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode))),
		URL:        respURL,
		Headers:    responseHeaders,
		body:       &fetchBody{source: source, stream: bodyStream, state: controller.state},
		Redirected: redirected,
		Type:       responseType,
	}

	// Resolve the promise now, strictly before spawning the body-drain
	// goroutine below - see the doc comment above (#238) for why the order
	// matters: this must happen-before that goroutine's rt.EndExternalOp()
	// can possibly run, which is only guaranteed if it has not even been
	// spawned yet.
	vmInstance.ResolvePromise(promiseObj, responses.object(response))

	// Stream the body in off the VM goroutine: enqueue each chunk on the
	// ReadableStream as it arrives (for consumers reading response.body
	// directly) and accumulate it in source (for text()/json()/etc,
	// which still want the whole thing at once). ctx/cancel/resp.Body and
	// the external op all now live for exactly this goroutine's lifetime.
	go func() {
		defer cancel()
		defer rt.EndExternalOp()
		defer resp.Body.Close()

		buf := make([]byte, 32*1024)
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				controller.EnqueueBytes(chunk)
				source.appendChunk(chunk)
			}
			if readErr != nil {
				if readErr == io.EOF {
					controller.Close()
					source.finish(nil)
				} else {
					controller.Error(vm.NewString(readErr.Error()))
					source.finish(readErr)
				}
				return
			}
		}
	}()

	return nil
}
