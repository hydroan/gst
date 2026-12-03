// Package middleware registers the application's custom HTTP middleware.
//
// middleware.Register applies to every API route; middleware.RegisterAuth
// applies only to the API routes behind authentication. Both take one or more
// gin.HandlerFunc and wrap each with tracing automatically.
//
// Example:
//
//	import (
//		"net/http"
//
//		"github.com/gin-gonic/gin"
//		"github.com/hydroan/gst"
//		"github.com/hydroan/gst/middleware"
//		"github.com/hydroan/gst/response"
//	)
//
//	func sample(c *gin.Context) {
//		// Runs before each handler and simply returns: gin carries the chain
//		// on by itself, and the tracing span wrapped around this middleware
//		// then covers only its own work. Call c.Next() only when code has to
//		// run after the handler, such as reading the response status; the
//		// span then covers the handler as well.
//		//
//		// Refuse a request with response.Abort: it answers in the API
//		// envelope every other response carries, so one client reads them
//		// all the same way and can quote back the trace id that explains
//		// this one.
//		if c.GetHeader("X-Sample") == "" {
//			response.Abort(c, gst.NewError(http.StatusForbidden, "sample header required"))
//			return
//		}
//	}
//
//	func init() {
//		middleware.Register(sample)
//	}
package middleware

import "github.com/hydroan/gst/middleware"

func init() {
	// The quota of the requests carrying an API key, ahead of the session
	// check: a request over it is refused before anything is read for it.
	middleware.Register(apiKeyQuota)
	// The session check of the iam module: every API route not declared
	// Public() names a session or is refused. Behind it the authorization
	// of the authz module decides, from the roles the session's user holds,
	// whether the route may be reached; the root account seeded at startup
	// holds the system role that reaches everything.
	middleware.RegisterAuth(middleware.IAMSession(), middleware.Authz())
}
