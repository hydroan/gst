// Package interceptor registers the application's gRPC interceptors, the
// counterpart of middleware for the gRPC listener, each in a file of its
// own: interceptor.Register applies to every call, interceptor.RegisterAuth
// to the calls of methods not declared Public(). The quota of the calls
// carrying an API key is mounted ahead of the session check, as middleware
// mounts it for the HTTP routes, right behind the header naming the replica.
// The session check of the iam module is mounted here the way middleware
// mounts it for the HTTP routes: a call names its session in the
// authorization metadata or is refused.
package interceptor

import "github.com/hydroan/gst/interceptor"

func init() {
	interceptor.Register(servedBy, apiKeyQuota)
	// The session check, then the authorization, the way middleware mounts
	// them for the HTTP routes: one policy decides for both listeners.
	interceptor.RegisterAuth(interceptor.IAMSession(), interceptor.Authz())
}
