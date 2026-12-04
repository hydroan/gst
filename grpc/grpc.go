// Package grpc is the gRPC listener's API for a project's own code. The
// generated pb package registers the services of the models declaring
// GRPC() with Register and runs their actions through the call functions,
// CreateCall and its kind for the standard actions, ServiceCall for the
// actions with a payload or result of their own (see call.go) and
// ServerStreamCall and its kind for the Stream actions (see stream.go); the
// context functions read and establish what a call carries — its credential,
// its caller and the HTTP action it maps to (see context.go) — and StatusError
// maps a failure to the status the call answers with (see status.go). The
// listener itself and its chain of interceptors are the framework's own; the
// interceptors a project mounts are registered through package interceptor, the
// counterpart of package middleware. NewClient opens the connection a project
// calls another gst service on (see client.go).
package grpc

import (
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/grpcserver"
	"github.com/hydroan/gst/internal/interceptor"
	"google.golang.org/grpc"
)

// Interceptor is an interceptor mounted through interceptor.Register or
// interceptor.RegisterAuth: it reads what the call carries, its metadata,
// its caller (see CallerOf) and the action it maps to (see Route), and
// returns the context the call goes on with, the caller established on it
// (see WithCaller), or the error refusing the call: a status error answers
// as it is, a gst.Error with the code its HTTP status maps to and its
// client-safe message (see StatusError), any other error as Internal with
// the server failure message. The one form serves a unary call and a
// stream alike, an authentication running once, ahead of the first
// message.
type Interceptor = interceptor.Interceptor

// MethodStream is what the registration describes the rpc of a Stream
// action with in place of an HTTP method, Route answering it for such a
// call, and so the action word an authorization policy grants a stream by,
// on both listeners: router.Route answers it for the request opening the
// connection of the same action over HTTP.
const MethodStream = apiaction.MethodStream

// Method describes one rpc of a registered service the way the generated
// registration file declares it: its full name, whether its action declares
// Public(), and the HTTP method and route the same action is served at over
// HTTP, which Route answers for a call of the rpc.
type Method = interceptor.Method

// Register queues the service server serves to be registered on the
// listener through register, the RegisterXxxServiceServer function the
// protobuf plugin generated for it, the way the generated pb.gen.go of
// every package under pb/ registers the services of the models declaring
// GRPC(), each through the type serving it:
//
//	grpc.Register[NoteServiceServer](RegisterNoteServiceServer, noteService{},
//		grpc.Method{Name: NoteService_CreateNote_FullMethodName, HTTPMethod: http.MethodPost, Route: "/api/notes"},
//		grpc.Method{Name: NoteService_GetNote_FullMethodName, HTTPMethod: http.MethodGet, Route: "/api/notes/:id"},
//	)
//
// S is the server interface the plugin generated, spelled out because the
// value registered is of the type serving it, which inference cannot tell
// apart from the interface. methods describe the service's rpcs. It runs
// at package initialization, before bootstrap starts the listeners, and
// panics once the listener runs.
func Register[S any](register func(grpc.ServiceRegistrar, S), server S, methods ...Method) {
	grpcserver.Register(func(r grpc.ServiceRegistrar) { register(r, server) }, methods...)
}
