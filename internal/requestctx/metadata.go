package requestctx

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

// The keys the request's own fields are stored under on its gin context, and
// the log fields carrying the same values. KeyRoute names the matched route
// pattern ("/api/users/:id") and KeyPath the concrete request path
// ("/api/users/42"): both identify the same request, the pattern has low
// cardinality and groups every request of one endpoint together, the path pins
// down a single request, so log aggregation and alerting key on the route,
// never on the path. KeyMethod names the request verb, which separates the
// actions one route pattern serves; a gRPC call carries the route and verb of
// the action its rpc stands for, and the full method as its path. KeyParams
// carries the route's parameters as one object in the log, and KeyRequiresAuth
// whether the action requires authentication. KeyUsername, KeyUserID and
// KeySessionID name the authenticated caller and the session the request
// carries, and KeyTenantID the tenant the request acts in: whatever establishes
// the caller on the gin context writes them, and FromGin reads them as they
// stand into the Metadata the service context and the logs carry. KeyCloseCode
// holds the status the WebSocket connection of a stream closed with: the
// handler of the stream sets it on the gin context once the connection is
// closed, for the access log.
const (
	KeyRoute        = "route"
	KeyPath         = "path"
	KeyMethod       = "method"
	KeyParams       = "params"
	KeyRequiresAuth = "requires_auth"
	KeyUsername     = "username"
	KeyUserID       = "user_id"
	KeySessionID    = "session_id"
	KeyTenantID     = "tenant_id"
	KeyCloseCode    = "close_code"
)

// Metadata contains immutable request-scoped fields shared by logging and
// lower-level infrastructure.
//
// Route and path are two identities of the same request and both are kept: the
// route is the matched route pattern ("/api/users/:id") that groups every
// request of one endpoint together, the path is the concrete request path
// ("/api/users/42") that pins down a single request. Consumers aggregating
// requests must use the route; the path only locates one of them. The method is
// the request verb, which separates the actions one route pattern serves and
// neither of the other two distinguishes.
//
// A call over gRPC carries the same three: the route and method are the ones
// the registration described the call's action with, the route and HTTP method
// the action is served at over HTTP (STREAM for a Stream action), and the path
// is the full method of the call, its target on the wire, as is the request
// URI. A call whose method the registration did not describe carries the full
// method as its route and POST as its method.
//
// The client address, user agent, host and TLS flag describe the connection the
// request arrived on. They are carried here rather than read off the HTTP
// request on demand, so that a context built without an HTTP request -- one a
// transport other than HTTP constructs -- answers for them all the same. So is
// whether the action requires authentication, which the HTTP listener marks on
// the gin context and another transport knows from its own registration.
type Metadata struct {
	route      string
	path       string
	method     string
	username   string
	userID     string
	sessionID  string
	tenantID   string
	params     map[string]string
	query      url.Values
	rawQuery   string
	requestURI string
	clientIP   string
	userAgent  string
	host       string
	tls        bool

	requiresAuth bool
}

// Fields contains request metadata fields for non-gin callers and tests.
//
// RawQuery is optional: when it is empty and Query is not, New re-encodes
// Query to fill it.
type Fields struct {
	Route      string
	Path       string
	Method     string
	Username   string
	UserID     string
	SessionID  string
	TenantID   string
	Params     map[string]string
	Query      url.Values
	RawQuery   string
	RequestURI string
	ClientIP   string
	UserAgent  string
	Host       string
	TLS        bool

	RequiresAuth bool
}

// New creates Metadata from explicit fields.
func New(fields Fields) Metadata {
	return Metadata{
		route:      fields.Route,
		path:       fields.Path,
		method:     fields.Method,
		username:   fields.Username,
		userID:     fields.UserID,
		sessionID:  fields.SessionID,
		tenantID:   fields.TenantID,
		params:     cloneStringMap(fields.Params),
		query:      cloneURLValues(fields.Query),
		rawQuery:   rawQueryOf(fields.RawQuery, fields.Query),
		requestURI: fields.RequestURI,
		clientIP:   fields.ClientIP,
		userAgent:  fields.UserAgent,
		host:       fields.Host,
		tls:        fields.TLS,

		requiresAuth: fields.RequiresAuth,
	}
}

// FromGin extracts Metadata from gin.Context.
//
// Route, path and the route's parameters are read straight off the gin context
// instead of through context keys another middleware has to set first, so
// metadata is complete no matter where in the handler chain it is taken. The
// route is empty for requests gin did not match to a registered route (NoRoute,
// NoMethod); the path stays populated in those cases and identifies the request
// on its own.
//
// Metadata is constructed several times per request — the controller span,
// every service context, and every database handle each build one — so the
// expensive parts, parsing the query string, building the route parameter map
// and resolving the connection fields, are memoized on the gin context by
// GinQuery, ginParams and ginConnection.
// Identity fields are deliberately read fresh on every call, and so is the
// authentication requirement the auth marker middleware sets: they are cheap
// context lookups, and re-reading them keeps a construction that runs before
// the identity middleware from freezing empty identity into the constructions
// that follow it.
//
// The struct is built without New: New defensively clones the params and query
// maps of its caller, while both maps here are the package's own memoized
// values, which nothing writes after they are stored.
func FromGin(c *gin.Context) Metadata {
	if c == nil {
		return Metadata{}
	}

	var method, path, rawQuery, requestURI string
	if c.Request != nil {
		method = c.Request.Method
		requestURI = c.Request.RequestURI
		if c.Request.URL != nil {
			path = c.Request.URL.Path
			rawQuery = c.Request.URL.RawQuery
		}
	}
	conn := ginConnection(c)

	return Metadata{
		route:      c.FullPath(),
		path:       path,
		method:     method,
		username:   c.GetString(KeyUsername),
		userID:     c.GetString(KeyUserID),
		sessionID:  c.GetString(KeySessionID),
		tenantID:   c.GetString(KeyTenantID),
		params:     ginParams(c),
		query:      GinQuery(c),
		rawQuery:   rawQuery,
		requestURI: requestURI,
		clientIP:   conn.clientIP,
		userAgent:  conn.userAgent,
		host:       conn.host,
		tls:        conn.tls,

		requiresAuth: c.GetBool(KeyRequiresAuth),
	}
}

// keyGinQuery keys the request's parsed query values on the gin context.
const keyGinQuery = "gst/requestctx/query"

// GinQuery returns the request's parsed query parameters, parsing them
// on the first call and reusing that result for the rest of the request.
//
// url.URL.Query re-parses the raw query string on every call. Only the parsed
// values are memoized, nothing else: they derive from the request URL alone,
// which cannot change for the lifetime of a request, so the memo is correct
// no matter where in the middleware chain the first call happens.
//
// The returned map is owned by this package and never written after it is
// stored. Metadata getters hand out clones, so callers of the public API
// cannot reach it; framework code reading it directly must treat it as
// read-only.
func GinQuery(c *gin.Context) url.Values {
	if c == nil {
		return nil
	}
	if cached, ok := c.Get(keyGinQuery); ok {
		if query, ok := cached.(url.Values); ok {
			return query
		}
	}
	if c.Request == nil || c.Request.URL == nil {
		return nil
	}
	query := c.Request.URL.Query()
	c.Set(keyGinQuery, query)
	return query
}

// GinQueryStrict parses the request's query string with the error url.URL.Query
// silently drops, and memoizes the parsed values on the gin context for
// GinQuery and everything built on it to reuse.
//
// It exists for the strict-query gate: the gate must see the parse error to
// reject malformed input, while every consumer after it should reuse the parse
// instead of paying for another one. The memo is written unconditionally — the
// gate runs before anything else parses the query, and overwriting with the
// authoritative parse keeps a memo an earlier lenient parse may have stored
// from surviving past the gate.
func GinQueryStrict(c *gin.Context) (url.Values, error) {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		// Nothing to parse and nothing to memoize; empty values keep the
		// no-request construction paths of tests working like GinQuery.
		return url.Values{}, nil
	}

	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	c.Set(keyGinQuery, query)

	return query, nil
}

// keyGinParams keys the request's route parameters on the gin context.
const keyGinParams = "gst/requestctx/params"

// ginParams returns the request's route parameters, the ones gin's route
// matching left on the context (gin.Context.Params), building them into a map
// on the first call and reusing that map for the rest of the request.
//
// Building them costs a map allocation, and Metadata is constructed several
// times per request. The values come from route matching, which cannot change
// for the lifetime of a request, so the memo is correct no matter where in the
// middleware chain the first call happens. Routes with no parameters are the
// common case and memoize a nil map: it keeps a map out of their requests
// entirely and still spares the later constructions the check that proved the
// route has none.
//
// The parameters are written from the last to the first, so a name a route
// repeats ("/records/:id/items/:id") holds its first value, the one gin's own
// c.Param answers.
//
// The returned map is owned by this package and never written after it is
// stored. Metadata getters hand out clones, so callers of the public API
// cannot reach it; framework code reading it directly must treat it as
// read-only.
func ginParams(c *gin.Context) map[string]string {
	if c == nil {
		return nil
	}
	if cached, ok := c.Get(keyGinParams); ok {
		if params, ok := cached.(map[string]string); ok {
			return params
		}
	}

	var params map[string]string
	if len(c.Params) > 0 {
		params = make(map[string]string, len(c.Params))
		for _, param := range slices.Backward(c.Params) {
			params[param.Key] = param.Value
		}
	}
	c.Set(keyGinParams, params)
	return params
}

// keyGinConnection keys the request's resolved connection fields on the gin
// context.
const keyGinConnection = "gst/requestctx/connection"

// connection holds the fields describing the connection a request arrived on,
// resolved once per request by ginConnection.
type connection struct {
	clientIP  string
	userAgent string
	host      string
	tls       bool
}

// ginConnection returns the connection fields of the request, resolving them
// on the first call and reusing that result for the rest of the request.
//
// gin.Context.ClientIP re-resolves the address on every call: it splits the
// host off RemoteAddr, parses it into a net.IP, matches that against the
// trusted proxy list and formats it back into a string, allocating twice every
// time. The answer derives from the connection, the forwarding headers and the
// engine's trusted proxies, none of which change for the lifetime of a
// request, so the memo is correct no matter where in the middleware chain the
// first call happens. The user agent, host and TLS flag are header and field
// reads, cheap on their own but repeated by every construction of the
// request's metadata, so they ride along in the same memo.
func ginConnection(c *gin.Context) connection {
	if c == nil {
		return connection{}
	}
	if cached, ok := c.Get(keyGinConnection); ok {
		if conn, ok := cached.(connection); ok {
			return conn
		}
	}
	// ClientIP dereferences the request; without one there is no connection
	// to describe and nothing worth memoizing.
	if c.Request == nil {
		return connection{}
	}
	conn := connection{
		clientIP:  c.ClientIP(),
		userAgent: c.Request.UserAgent(),
		host:      c.Request.Host,
		tls:       requestTLS(c.Request),
	}
	c.Set(keyGinConnection, conn)
	return conn
}

// GinClientIP returns the client address gin resolved for the request,
// forwarding headers included, from the request's memoized connection fields.
func GinClientIP(c *gin.Context) string { return ginConnection(c).clientIP }

// GinTLS reports whether the request arrived over TLS, directly or as the
// forwarding headers of a proxy in front declare (see requestTLS), from the
// request's memoized connection fields.
func GinTLS(c *gin.Context) bool { return ginConnection(c).tls }

// requestTLS reports whether r arrived over TLS, either directly or as the
// forwarding headers of a proxy in front declare.
func requestTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Ssl")), "on") {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Forwarded")), "proto=https")
}

func (m Metadata) Route() string     { return m.route }
func (m Metadata) Path() string      { return m.path }
func (m Metadata) Method() string    { return m.method }
func (m Metadata) Username() string  { return m.username }
func (m Metadata) UserID() string    { return m.userID }
func (m Metadata) SessionID() string { return m.sessionID }
func (m Metadata) TenantID() string  { return m.tenantID }

// ClientIP, UserAgent, Host and TLS describe the connection the request
// arrived on: the client address gin resolved, forwarding headers included;
// the User-Agent header; the host the request was addressed to; and whether it
// arrived over TLS, directly or as the forwarding headers of a proxy in front
// declare.
func (m Metadata) ClientIP() string  { return m.clientIP }
func (m Metadata) UserAgent() string { return m.userAgent }
func (m Metadata) Host() string      { return m.host }
func (m Metadata) TLS() bool         { return m.tls }

// RequiresAuth reports whether the action the request is for requires
// authentication: over HTTP a route outside the public group, which the auth
// marker middleware flags on the gin context; over gRPC a method not
// described as public. It is what ServiceContext.RequiresAuth answers.
func (m Metadata) RequiresAuth() bool { return m.requiresAuth }

func (m Metadata) Param(key string) string   { return m.params[key] }
func (m Metadata) Params() map[string]string { return cloneStringMap(m.params) }
func (m Metadata) Query() url.Values         { return cloneURLValues(m.query) }

// RawQuery returns the query string as the client sent it ("a=1&b=2").
//
// Request handling wants the query parsed into url.Values; logging wants the
// opposite. Logged as structured key-value pairs, every query key any client
// ever sends becomes a field in the log storage's mapping, and query keys are
// caller-controlled and unbounded: a misspelled parameter, a bracketed filter
// syntax and a scanner sending random parameters each add a permanent field,
// until the index reaches its field limit and silently rejects further
// entries. One raw string keeps the mapping at exactly one field, and keeps
// what was actually sent visible instead of a normalized reconstruction.
func (m Metadata) RawQuery() string { return m.rawQuery }

// RequestURI returns the request target as the client sent it, path and query
// string together and undecoded ("/api/users/42?tag=blue"). Path and RawQuery
// are its two parsed halves; this is the request line's own text, which the
// operation log keeps.
func (m Metadata) RequestURI() string { return m.requestURI }

type metadataContextKey struct{}

// WithMetadata returns a context carrying immutable request metadata.
//
// The metadata is stored as given rather than rebuilt from its own getters.
// Metadata is immutable: its fields are unexported, nothing writes them after
// construction, and the two getters exposing maps hand out clones, so no
// caller can reach the stored maps to change them. Rebuilding here would clone
// those maps twice more on every request to produce a copy nothing could tell
// apart from the original.
func WithMetadata(ctx context.Context, meta Metadata) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	return context.WithValue(ctx, metadataContextKey{}, meta)
}

// FromContext extracts request metadata from ctx.
func FromContext(ctx context.Context) Metadata {
	if ctx == nil {
		return Metadata{}
	}

	meta, ok := ctx.Value(metadataContextKey{}).(Metadata)
	if !ok {
		return Metadata{}
	}
	return meta
}

// QueryValues returns the request's parsed query parameters for read-only
// framework use, without the defensive copy Metadata.Query makes for
// arbitrary callers.
//
// The framework's own query parsers only read the values, and several of them
// run on every list request — one per query argument a database query is
// built from — so each paying for a deep clone would multiply the very cost
// the memoized parse removes. Callers must not modify the returned map; code
// outside the framework goes through Metadata.Query and gets a clone.
func QueryValues(ctx context.Context) url.Values {
	return FromContext(ctx).query
}

// rawQueryOf resolves the raw query string, re-encoding the parsed values for
// callers that only carry url.Values. Encoding normalizes key order and
// escaping, so gin-built metadata passes the original string instead.
func rawQueryOf(rawQuery string, query url.Values) string {
	if len(rawQuery) > 0 || len(query) == 0 {
		return rawQuery
	}
	return query.Encode()
}

// cloneStringMap copies src, returning nil when there is nothing to copy.
//
// The clone exists so callers cannot reach the metadata's own map. An empty
// source has nothing to protect, while allocating a map to hand back costs one
// allocation per request on the routes that declare no parameters — the common
// case. Nil is not a new state for readers to handle: metadata built outside a
// request carries nil here already, so every reader tolerates it. Reads on a
// nil map are well defined, and these clones are handed out to be read.
func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}

	dst := make(map[string]string, len(src))
	maps.Copy(dst, src)
	return dst
}

// cloneURLValues copies src, returning nil when there is nothing to copy, for
// the reasons given on cloneStringMap.
func cloneURLValues(src url.Values) url.Values {
	if len(src) == 0 {
		return nil
	}

	dst := make(url.Values, len(src))
	for key, values := range src {
		dst[key] = append([]string(nil), values...)
	}
	return dst
}
