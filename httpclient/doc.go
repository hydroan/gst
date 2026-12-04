// Package httpclient is the official HTTP client for gst backends, designed as
// the client-side pairing of the framework's DSL: every HTTP interface shape
// a model's Design() can declare has a first-class counterpart here. The gRPC
// listener of a gst backend is called through NewClient of the framework's
// grpc package instead.
//
//	DSL declaration                       httpclient entry
//	-----------------------------------   ------------------------------------------
//	Create/Update/Patch/Delete/Get/List   verb methods (Post/Put/Patch/Delete/Get)
//	Payload[*XxxReq]()                    the verb method payload argument
//	Result[*XxxRsp]()                     the RSP type parameter, decoded from data
//	Route("xxx/:id/action")               method + path composition
//	batch actions (items/ids bodies)      verbs + BatchItems/BatchIDs on /batch
//	Export()                              Download
//	Import()                              Upload
//	SSE()                                 SSE
//	Stream() with a StreamingResult       ServerStream
//	Stream() with a StreamingPayload      ClientStream
//	Stream() with both                    BidiStream
//	paging, model.Query, model.Cursor     WithPage/WithSortBy/WithExpand/WithCursor
//	envelope (msg/data/trace_id)          Envelope on success, *Error on rejection
//
// Evolution rule: whenever the DSL grows a new HTTP action or protocol shape,
// this package must grow the matching entry in the same change; a DSL
// capability without a client counterpart is an incomplete feature.
//
// API shape: every entry is a method on Client and takes the context of the
// call first — in a service, the service context itself — whose deadline and
// cancellation bound the request. The verbs whose result needs a type
// parameter (Get/Post/Put/Patch/Delete) are parameterized methods, so a call
// reads cli.Get[XxxRsp](ctx, path), and so are the three that open a stream
// (ServerStream/ClientStream/BidiStream); entries that need no type parameter
// (Do, Download, Upload, SSE) are plain methods.
//
// Circuit breaker: a client built with WithCircuitBreaker drops requests on
// its own side while its server fails them, and a call whose request it
// dropped fails with an error ErrCircuitBreakerOpen is found in; a client
// built without it sends every request.
//
// Metrics: every request a client sends is timed on the default Prometheus
// registry under http_client_request_duration_seconds, by method, by the
// server it was sent to and by what answered it, from its sending to the
// headers of its answer; the requests a breaker dropped are counted under
// gst_client_circuit_breaker_rejected_total, by the transport, http, and the
// server they were meant for.
package httpclient
