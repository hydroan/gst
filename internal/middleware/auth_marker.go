package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/requestctx"
)

// authMarker returns the middleware that marks a request as one to a route
// requiring authentication, the flag requestctx.KeyRequiresAuth on its gin
// context. Attach mounts it on the authenticated group ahead of everything
// else.
func authMarker() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(requestctx.KeyRequiresAuth, true)
	}
}
