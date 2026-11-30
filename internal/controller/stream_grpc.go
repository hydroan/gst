package controller

import (
	"context"
	"fmt"
	"io"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/grpcserver"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// This file holds the calls of a Stream action, the counterparts of
// ServiceCall for the three kinds of stream: ServerStreamCall for an action
// declaring a Payload and a StreamingResult, ClientStreamCall for a
// StreamingPayload and a Result, BidiStreamCall for both streaming. Each
// builds the stream its service reads and writes on the functions the
// generated handler hands it, which move the messages of the transport's
// stream converted to the action's types, and runs the service's Stream
// method in its service span on a service context answering the route
// parameters and the caller, the way ServiceCall runs a method: the
// parameters come with the call, read off the request message of a server
// stream or the first message of the other two by the handler. A request
// is normalized and validated the way ServiceCall validates a payload, each
// one of a request stream as it is read. The service is the one registered
// for the route and the Stream phase, and it must implement the Stream
// method of the action's kind (see gst.ServerStreamer and its kind),
// which the generated service file declares; a call finding none answers
// Unimplemented. A stream ends the way the client ends it as well: once the
// call's context is canceled or past its deadline, or the stream reported
// the client gone ahead of the context (see call.streamErr), whatever the
// service returns answers the status of that ending (see finishStream and
// failService), a Recv waiting on the client returning with the context
// too, the listener seeing to it, and a stream the listener's stop ended
// the same way is answered Unavailable by the listener in its place (see
// grpcserver).

// ServerStreamCall returns the call of the Stream action on route whose
// response is streamed: given the route parameters, the request the message
// decoded into and the function sending one response, it runs the service's
// Stream method with a ServerStream sending through the function, and
// answers with nil once the stream is over, with the status a failure maps
// to (see grpcserver.StatusError), or with the context's once the client
// ended the stream (see finishStream).
func ServerStreamCall[M gst.Model, REQ gst.Request, RSP gst.Response](route string) func(ctx context.Context, params map[string]string, req REQ, send func(RSP) error) error {
	a := newAction[M, REQ, RSP](route, apiaction.Stream)
	return func(ctx context.Context, params map[string]string, req REQ, send func(RSP) error) error {
		c, err := a.beginCall(ctx, params, nil)
		defer c.end()
		if err != nil {
			return c.invalid(err)
		}
		svc, ok := a.service().(gst.ServerStreamer[REQ, RSP])
		if !ok {
			return a.unimplemented(c, route)
		}
		a.normalizeRequest(&req)
		if err = validateRequest(req); err != nil {
			return c.invalidMessage(err)
		}
		_ = a.recordOperation(c.ctx, "", func(ctx context.Context, _ *audit.Entry) error {
			_, err = a.traceServiceOperation(ctx, apiaction.Stream, func(spanCtx context.Context) (RSP, error) {
				var zero RSP
				return zero, svc.Stream(c.serviceContext(spanCtx, apiaction.Stream), req, gst.NewServerStream(func(rsp RSP) error { return c.streamErr(send(rsp)) }))
			})
			return c.streamOutcome(nil, err)
		})
		if err != nil {
			return c.failService(err)
		}
		return c.finishStream()
	}
}

// ClientStreamCall returns the call of the Stream action on route whose
// request is streamed: given the route parameters and the function
// receiving the next request, io.EOF once the client finished, it runs the
// service's Stream method with a ClientStream reading through the function,
// and answers with the response, with the status a failure maps to, or with
// the context's once the client ended the stream.
func ClientStreamCall[M gst.Model, REQ gst.Request, RSP gst.Response](route string) func(ctx context.Context, params map[string]string, recv func() (REQ, error)) (RSP, error) {
	a := newAction[M, REQ, RSP](route, apiaction.Stream)
	return func(ctx context.Context, params map[string]string, recv func() (REQ, error)) (RSP, error) {
		var zero RSP
		c, err := a.beginCall(ctx, params, nil)
		defer c.end()
		if err != nil {
			return zero, c.invalid(err)
		}
		svc, ok := a.service().(gst.ClientStreamer[REQ, RSP])
		if !ok {
			return zero, a.unimplemented(c, route)
		}
		in := a.requests(c, recv)
		var rsp RSP
		_ = a.recordOperation(c.ctx, "", func(ctx context.Context, _ *audit.Entry) error {
			rsp, err = a.traceServiceOperation(ctx, apiaction.Stream, func(spanCtx context.Context) (RSP, error) {
				return svc.Stream(c.serviceContext(spanCtx, apiaction.Stream), gst.NewClientStream(in.recv))
			})
			return c.streamOutcome(in.refusal(), err)
		})
		if refused := in.refusal(); refused != nil {
			return zero, refused
		}
		if err != nil {
			return zero, c.failService(err)
		}
		if err = c.finishStream(); err != nil {
			return zero, err
		}
		return rsp, nil
	}
}

// BidiStreamCall returns the call of the Stream action on route streaming
// both ways: given the route parameters, the function receiving the next
// request and the function sending one response, it runs the service's
// Stream method with a BidiStream on the two, and answers with nil once the
// stream is over, with the status a failure maps to, or with the context's
// once the client ended the stream.
func BidiStreamCall[M gst.Model, REQ gst.Request, RSP gst.Response](route string) func(ctx context.Context, params map[string]string, recv func() (REQ, error), send func(RSP) error) error {
	a := newAction[M, REQ, RSP](route, apiaction.Stream)
	return func(ctx context.Context, params map[string]string, recv func() (REQ, error), send func(RSP) error) error {
		c, err := a.beginCall(ctx, params, nil)
		defer c.end()
		if err != nil {
			return c.invalid(err)
		}
		svc, ok := a.service().(gst.BidiStreamer[REQ, RSP])
		if !ok {
			return a.unimplemented(c, route)
		}
		in := a.requests(c, recv)
		_ = a.recordOperation(c.ctx, "", func(ctx context.Context, _ *audit.Entry) error {
			_, err = a.traceServiceOperation(ctx, apiaction.Stream, func(spanCtx context.Context) (RSP, error) {
				var zero RSP
				return zero, svc.Stream(c.serviceContext(spanCtx, apiaction.Stream), gst.NewBidiStream(in.recv, func(rsp RSP) error { return c.streamErr(send(rsp)) }))
			})
			return c.streamOutcome(in.refusal(), err)
		})
		if refused := in.refusal(); refused != nil {
			return refused
		}
		if err != nil {
			return c.failService(err)
		}
		return c.finishStream()
	}
}

// streamOutcome returns the failure the operation log records of a stream
// call whose service returned err, nil for none, refused being the refusal of
// a request the stream read, nil for none (see requests): the refusal, as
// the 400 it is answered as; none for a stream the client ended, canceled or
// gone (see ended), which is how streams end, whatever the service returned
// beside it; the answer of a deadline that passed (see endedAnswer); the
// error the service returned; and, for a service that returned none, the
// method it called that only an HTTP request can serve (see misuse).
func (c *call) streamOutcome(refused, err error) error {
	if refused != nil {
		return badRequest(status.Convert(refused).Message())
	}
	switch status.Code(c.ended()) {
	case codes.Canceled:
		return nil
	case codes.DeadlineExceeded:
		return endedAnswer(context.DeadlineExceeded, err)
	}
	if err != nil {
		return err
	}
	return c.misuse()
}

// finishStream ends a stream call whose service returned without an error:
// once the call's context ended, the client having canceled the stream or
// its deadline having passed, as the context's status, the way a stream
// ends whatever its service returns (see failService), and otherwise as
// finish does. A watch returning once its context is done thus ends
// Canceled, as it does when it returns the send the client cut short; and
// so does a stream that reported the client gone ahead of its context (see
// streamErr), which answers the status of that ending.
func (c *call) finishStream() error {
	if err := c.ctx.Err(); err != nil {
		return c.failService(err)
	}
	if ended := c.ended(); ended != nil {
		return ended
	}
	return c.finish()
}

// FirstMessage returns the first message of a request stream read through
// recv, the Recv of the transport's stream: what the generated handler of a
// client or bidirectional stream on a route with parameters reads ahead of
// the call, the parameters being carried by that message. A stream the
// client ended before sending one (io.EOF) is refused with InvalidArgument
// and firstMessageMsg — the client broke the contract, and the transport's
// own answer to the EOF, Unknown, would say nothing of why — and any other
// error is returned as it is. The public grpc.FirstMessage forwards to it.
func FirstMessage[T any](recv func() (T, error)) (T, error) {
	first, err := recv()
	if errors.Is(err, io.EOF) {
		return first, status.Error(codes.InvalidArgument, i18n.Translate(firstMessageMsg))
	}
	return first, err
}

// SameParams holds the route parameters msgParams of the message at index
// i of a request stream, the first message being 1, to params, the
// parameters the first message carried and the call runs under: what the
// generated handler of a client or bidirectional stream on a route with
// parameters reads every message after the first through. A parameter the
// message leaves empty or names as the first did agrees; one it names
// otherwise is refused with InvalidArgument naming the message, the way
// PatchItem refuses an item of a batch contradicting its request. The
// public grpc.SameParams forwards to it.
func SameParams(i int, params, msgParams map[string]string) error {
	if name, value, differs := disagreeingParam(params, msgParams); differs {
		return grpcserver.StatusError(badRequest(fmt.Sprintf("message %d names the %s parameter %q, the first names %q", i, name, value, params[name])))
	}
	return nil
}

// requests builds the requests of the call c read through recv.
func (a *action[M, REQ, RSP]) requests(c *call, recv func() (REQ, error)) *requests[REQ] {
	r := &requests[REQ]{}
	r.recv = func() (REQ, error) {
		req, err := recv()
		if err != nil {
			// An InvalidArgument is the decoding refusing the message, a
			// value a field cannot hold (see grpc.Narrow): the transport's
			// own errors, the stream ending or failing, never carry that
			// code. It is answered as the refusal it is, whatever the
			// service makes of the error its Recv gave it, and reported as
			// the 400 it stands for: a status error carries no service
			// error for the report to read the client's failure from (see
			// reportFailure).
			if status.Code(err) == codes.InvalidArgument {
				_ = reportFailure(c.log, c.span, "request message rejected", err, invalidArgument(err))
				r.refuse(err)
			}
			return req, c.streamErr(err)
		}
		a.normalizeRequest(&req)
		if err := validateRequest(req); err != nil {
			refused := c.invalidMessage(err)
			r.refuse(refused)
			return req, refused
		}
		return req, nil
	}
	return r
}

// unimplemented answers a Stream call whose service has no Stream method of
// the kind the action declares (see unserved) with Unimplemented and
// unimplementedMsg: the transport's own refusal of a call nothing serves.
func (a *action[M, REQ, RSP]) unimplemented(c *call, route string) error {
	return reportFailure(c.log, c.span, "service operation failed", a.unserved(route), status.Error(codes.Unimplemented, i18n.Translate(unimplementedMsg)))
}
