package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
)

// Builtin returns the middleware chain router.Init mounts ahead of every
// route, in mounting order. The chain is the framework's own and is not a
// menu: projects never mount these pieces themselves — mounting one twice
// double-counts metrics, double-writes logs or answers CORS twice — so the
// individual constructors are unexported and the loggers they write to are
// the ones the logger package builds rather than knobs. The same holds for
// what the framework mounts on the groups of the API routes alone (see
// Attach): every middleware of the framework's own is unexported, and an
// exported one is for a project to register (see Register and RegisterAuth).
//
// Order carries the semantics: the stage that ends the connection of an
// interrupted response is first, so that it acts once everything behind it is
// done (see abortInterrupted); tracing and the access logger follow so every
// refusal downstream still carries a trace id and an access-log line, recovery
// turns panics from anything after it into enveloped responses, CORS sets the
// headers a browser reads a cross-origin answer by and answers a preflight, the
// strict-query gate parses the query string — nothing before it does, so the
// gate's parse is the request's first and, through the memo it fills, its only
// one — and the deadline comes last: from there on the request is held to
// server.write_timeout, whatever a project mounts and the handler running
// inside it, and the 504 it answers a request out of time with (see deadline)
// keeps what the chain set on the response ahead of it, the CORS headers among
// it. A write timeout of zero or less mounts no deadline, the way it sets the
// server none on its writes.
func Builtin() []gin.HandlerFunc {
	chain := []gin.HandlerFunc{
		abortInterrupted(),
		requestTrace(),
		accessLogger(),
		bodyLogger(),
		recovery(),
		cors(),
		strictQuery(),
	}
	if timeout := config.App.Server.WriteTimeout; timeout > 0 {
		chain = append(chain, deadline(timeout))
	}
	return chain
}
