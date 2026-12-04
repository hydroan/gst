package requestctx

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestFromGinExtractsRequestFields(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// The route comes from gin's own route matching, so the request has to go
	// through a registered route rather than a bare test context.
	var meta Metadata
	router := gin.New()
	router.GET("/api/users/:id", func(ctx *gin.Context) {
		ctx.Set(KeyUsername, "admin")
		ctx.Set(KeyUserID, "user-1")
		ctx.Set(KeySessionID, "session-1")
		ctx.Set(KeyTenantID, "tenant-1")
		ctx.Set(KeyRequiresAuth, true)

		meta = FromGin(ctx)
	})
	request := httptest.NewRequest(http.MethodGet, "/api/users/42?tag=blue&tag=green&range=a[gte]", nil)
	request.RemoteAddr = "192.0.2.10:54321"
	request.Header.Set("User-Agent", "sample-agent/1.0")
	request.Header.Set("X-Forwarded-Proto", "https")
	router.ServeHTTP(httptest.NewRecorder(), request)

	require.Equal(t, "/api/users/:id", meta.Route())
	require.Equal(t, "/api/users/42", meta.Path())
	require.Equal(t, http.MethodGet, meta.Method())
	require.Equal(t, "admin", meta.Username())
	require.Equal(t, "user-1", meta.UserID())
	require.Equal(t, "session-1", meta.SessionID())
	require.Equal(t, "tenant-1", meta.TenantID())
	require.Equal(t, "42", meta.Param("id"))
	require.Equal(t, []string{"blue", "green"}, meta.Query()["tag"])
	// The raw query keeps key order and escaping exactly as sent, which
	// re-encoding the parsed values would not.
	require.Equal(t, "tag=blue&tag=green&range=a[gte]", meta.RawQuery())
	require.Equal(t, "/api/users/42?tag=blue&tag=green&range=a[gte]", meta.RequestURI())
	require.Equal(t, "192.0.2.10", meta.ClientIP())
	require.Equal(t, "sample-agent/1.0", meta.UserAgent())
	require.Equal(t, "example.com", meta.Host())
	require.True(t, meta.TLS(), "the proxy in front declared TLS")
	require.True(t, meta.RequiresAuth(), "the auth marker declared the route authenticated")
}

// TestFromGinReadsTLSFromConnectionOrProxyHeaders pins where the TLS flag
// comes from: the connection itself, or the headers a proxy terminating TLS in
// front sets, spelled in any case and with surrounding spaces.
func TestFromGinReadsTLSFromConnectionOrProxyHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name   string
		target string
		header http.Header
		want   bool
	}{
		{name: "plain connection", target: "http://example.com/api/records", want: false},
		{name: "tls connection", target: "https://example.com/api/records", want: true},
		{name: "x-forwarded-proto https", target: "http://example.com/api/records", header: http.Header{"X-Forwarded-Proto": {" HTTPS "}}, want: true},
		{name: "x-forwarded-proto http", target: "http://example.com/api/records", header: http.Header{"X-Forwarded-Proto": {"http"}}, want: false},
		{name: "x-forwarded-ssl on", target: "http://example.com/api/records", header: http.Header{"X-Forwarded-Ssl": {"on"}}, want: true},
		{name: "forwarded proto https", target: "http://example.com/api/records", header: http.Header{"Forwarded": {"for=203.0.113.5;proto=HTTPS"}}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodGet, tt.target, nil)
			maps.Copy(ctx.Request.Header, tt.header)

			require.Equal(t, tt.want, FromGin(ctx).TLS())
		})
	}
}

func TestMetadataRawQueryFallsBackToEncodedQuery(t *testing.T) {
	meta := New(Fields{
		Query: url.Values{
			"tag":  {"blue", "green"},
			"name": {"sample"},
		},
	})

	require.Equal(t, "name=sample&tag=blue&tag=green", meta.RawQuery())
	require.Empty(t, New(Fields{}).RawQuery())
}

func TestMetadataProtectsParamsAndQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/users/42?tag=blue", nil)
	ctx.Params = gin.Params{{Key: "id", Value: "42"}}

	meta := FromGin(ctx)

	params := meta.Params()
	params["id"] = "mutated"
	query := meta.Query()
	query["tag"][0] = "mutated"

	require.Equal(t, "42", meta.Param("id"))
	require.Equal(t, []string{"blue"}, meta.Query()["tag"])
}

// TestFromGinReadsIdentityFreshWhileQueryStaysMemoized pins the split the
// query memo is built on: identity fields are read from the gin context on
// every construction, so a construction that runs before the identity
// middleware never freezes empty identity into the constructions that follow
// it, while the parsed query is one shared parse for the whole request.
func TestFromGinReadsIdentityFreshWhileQueryStaysMemoized(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/users?tag=blue", nil)

	before := FromGin(ctx)
	require.Empty(t, before.Username(), "identity middleware has not run yet")
	require.Equal(t, []string{"blue"}, before.Query()["tag"])

	ctx.Set(KeyUsername, "admin")
	after := FromGin(ctx)
	require.Equal(t, "admin", after.Username(),
		"identity must be read fresh, not frozen by the first construction")
	require.Equal(t, []string{"blue"}, after.Query()["tag"])
}

// TestQueryValuesSharesTheMemoizedParse pins what QueryValues is for: the
// framework's read-only accessor returns the stored values without a clone,
// so every parser of one request reads the very same parse.
func TestQueryValuesSharesTheMemoizedParse(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ginCtx.Request = httptest.NewRequest(http.MethodGet, "/api/users?tag=blue&tag=green", nil)

	ctx := WithMetadata(context.Background(), FromGin(ginCtx))
	values := QueryValues(ctx)
	require.Equal(t, url.Values{"tag": {"blue", "green"}}, values)
	require.Equal(t, reflect.ValueOf(values).Pointer(), reflect.ValueOf(QueryValues(ctx)).Pointer(),
		"QueryValues must hand back the stored map, not a clone")
	require.Equal(t, reflect.ValueOf(values).Pointer(), reflect.ValueOf(GinQuery(ginCtx)).Pointer(),
		"every construction of one request must share one parse")
}

// TestGinQueryStrictMemoizesTheAuthoritativeParse pins the strict-query gate's
// contract with the memo: a successful parse is stored for GinQuery to
// reuse, and it overwrites whatever an earlier lenient parse may have stored,
// so everything after the gate reads the gate's own parse.
func TestGinQueryStrictMemoizesTheAuthoritativeParse(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ginCtx.Request = httptest.NewRequest(http.MethodGet, "/api/records?tag=blue", nil)

	// An earlier construction memoizes a lenient parse first.
	lenient := GinQuery(ginCtx)
	require.Equal(t, url.Values{"tag": {"blue"}}, lenient)

	parsed, err := GinQueryStrict(ginCtx)
	require.NoError(t, err)
	require.Equal(t, url.Values{"tag": {"blue"}}, parsed)
	require.NotEqual(t, reflect.ValueOf(lenient).Pointer(), reflect.ValueOf(parsed).Pointer(),
		"the gate parses unconditionally and overwrites the memo")
	require.Equal(t, reflect.ValueOf(parsed).Pointer(), reflect.ValueOf(GinQuery(ginCtx)).Pointer(),
		"everything after the gate must reuse the gate's parse")
}

// TestGinQueryStrictReportsMalformedWithoutMemoizing pins the failure side: the
// error url.URL.Query drops is surfaced, and no partial parse is stored.
func TestGinQueryStrictReportsMalformedWithoutMemoizing(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ginCtx.Request = httptest.NewRequest(http.MethodGet, "/api/records", nil)
	ginCtx.Request.URL.RawQuery = "a=%zz"

	_, err := GinQueryStrict(ginCtx)
	require.Error(t, err)
	_, stored := ginCtx.Get(keyGinQuery)
	require.False(t, stored, "a failed parse must not memoize a partial result")
}

// TestGinParamsHoldTheParametersOfTheMatchedRoute pins where the parameters
// come from: the ones gin's route matching left on the context, on whatever
// route of the engine the request matched, each name holding what gin's own
// c.Param answers for it — the rest of the path for a catch-all, the first
// value for a name the route repeats.
func TestGinParamsHoldTheParametersOfTheMatchedRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name   string
		route  string
		target string
		want   map[string]string
	}{
		{name: "several parameters", route: "/records/:id/items/:item", target: "/records/42/items/7", want: map[string]string{"id": "42", "item": "7"}},
		{name: "catch-all", route: "/files/*path", target: "/files/a/b.txt", want: map[string]string{"path": "/a/b.txt"}},
		{name: "repeated name", route: "/records/:id/items/:id", target: "/records/42/items/7", want: map[string]string{"id": "42"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ran bool
			router := gin.New()
			router.GET(tt.route, func(ctx *gin.Context) {
				ran = true
				params := ginParams(ctx)
				require.Equal(t, tt.want, params)
				for key, value := range params {
					require.Equal(t, ctx.Param(key), value, "parameter %q", key)
				}
			})
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tt.target, nil))
			require.True(t, ran, "the assertions live in the handler, so it must have run")
		})
	}
}

// TestGinParamsMemoizesTheRouteParameters pins what the memo is for: the
// parameter map is built once and every later construction of one request
// reads that same map instead of allocating another.
func TestGinParamsMemoizesTheRouteParameters(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var ran bool
	router := gin.New()
	router.GET("/api/records/:id", func(ctx *gin.Context) {
		ran = true

		params := ginParams(ctx)
		require.Equal(t, map[string]string{"id": "42"}, params)
		require.Equal(t, reflect.ValueOf(params).Pointer(), reflect.ValueOf(ginParams(ctx)).Pointer(),
			"every construction of one request must share one map")

		// Rewriting what the map was built from proves the second call reuses
		// the stored map rather than building another.
		ctx.Params = gin.Params{{Key: "id", Value: "99"}}
		require.Equal(t, map[string]string{"id": "42"}, ginParams(ctx))
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/records/42", nil))
	require.True(t, ran, "the assertions live in the handler, so it must have run")
}

// TestGinParamsMemoizesTheAbsenceOfParameters pins the common case: a route
// declaring no parameters stores a nil map, which keeps a map out of its
// requests and still spares the later constructions the lookup that proved the
// route has none.
func TestGinParamsMemoizesTheAbsenceOfParameters(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var ran bool
	router := gin.New()
	router.GET("/api/records", func(ctx *gin.Context) {
		ran = true
		require.Nil(t, ginParams(ctx))

		cached, stored := ctx.Get(keyGinParams)
		require.True(t, stored, "the absence of parameters must be memoized too")
		require.Nil(t, cached)
		require.Nil(t, ginParams(ctx))
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/records", nil))
	require.True(t, ran, "the assertions live in the handler, so it must have run")
}

// TestFromGinSharesTheMemoizedParams pins the reason the memo exists at all:
// Metadata is constructed several times per request, and building the map in
// each construction cost one allocation per construction.
func TestFromGinSharesTheMemoizedParams(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var ran bool
	router := gin.New()
	router.GET("/api/records/:id", func(ctx *gin.Context) {
		ran = true

		first, second := FromGin(ctx), FromGin(ctx)
		require.Equal(t, "42", first.Param("id"))
		require.Equal(t, "42", second.Param("id"))
		require.Equal(t, reflect.ValueOf(first.params).Pointer(), reflect.ValueOf(second.params).Pointer(),
			"every construction of one request must share one map")
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/records/42", nil))
	require.True(t, ran, "the assertions live in the handler, so it must have run")
}

// TestGinConnectionMemoizesTheResolvedFields pins what the memo is for: gin
// resolves the address once, forwarding headers included, the other connection
// fields are read alongside it, and every later call of one request reads that
// answer instead of resolving it again.
func TestGinConnectionMemoizesTheResolvedFields(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ginCtx.Request = httptest.NewRequest(http.MethodGet, "/api/records", nil)
	ginCtx.Request.RemoteAddr = "192.0.2.10:54321"
	ginCtx.Request.Header.Set("X-Forwarded-For", "203.0.113.5")
	ginCtx.Request.Header.Set("X-Forwarded-Proto", "https")
	ginCtx.Request.Header.Set("User-Agent", "sample-agent/1.0")

	require.Equal(t, "203.0.113.5", GinClientIP(ginCtx),
		"the resolution must be gin's own, forwarding headers included")
	require.True(t, GinTLS(ginCtx), "the proxy in front declared TLS")

	stored, ok := ginCtx.Get(keyGinConnection)
	require.True(t, ok, "the resolved fields must be memoized for the rest of the request")
	require.Equal(t, connection{
		clientIP:  "203.0.113.5",
		userAgent: "sample-agent/1.0",
		host:      "example.com",
		tls:       true,
	}, stored)

	// Rewriting what the fields were resolved from proves the second call
	// reuses the stored answer rather than resolving again.
	ginCtx.Request.Header.Set("X-Forwarded-For", "198.51.100.7")
	ginCtx.Request.Header.Set("X-Forwarded-Proto", "http")
	ginCtx.Request.Header.Set("User-Agent", "other-agent/2.0")
	require.Equal(t, "203.0.113.5", GinClientIP(ginCtx))
	require.True(t, GinTLS(ginCtx))
	require.Equal(t, "sample-agent/1.0", FromGin(ginCtx).UserAgent())
}

// TestGinConnectionWithoutRequestMemoizesNothing pins the construction paths
// that have no request behind them: they read empty fields and leave the memo
// untouched, so a later call that does have a request still resolves them.
func TestGinConnectionWithoutRequestMemoizesNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)

	require.Empty(t, GinClientIP(nil))
	require.False(t, GinTLS(nil))

	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.Empty(t, GinClientIP(ginCtx))
	_, stored := ginCtx.Get(keyGinConnection)
	require.False(t, stored, "without a request there is nothing to memoize")

	ginCtx.Request = httptest.NewRequest(http.MethodGet, "/api/records", nil)
	ginCtx.Request.RemoteAddr = "192.0.2.10:54321"
	require.Equal(t, "192.0.2.10", GinClientIP(ginCtx))
	require.False(t, GinTLS(ginCtx), "a plain connection with no forwarding header is not TLS")
}

func TestMetadataContextRoundTrip(t *testing.T) {
	meta := New(Fields{
		Route:    "/api/users/:id",
		Path:     "/api/users/42",
		Username: "admin",
		UserID:   "user-1",
		TenantID: "tenant-1",
		Params: map[string]string{
			"id": "42",
		},
		Query: map[string][]string{
			"tag": {"blue", "green"},
		},
		RawQuery:     "tag=blue&tag=green",
		RequestURI:   "/api/users/42?tag=blue&tag=green",
		ClientIP:     "203.0.113.5",
		UserAgent:    "sample-agent/1.0",
		Host:         "example.com",
		TLS:          true,
		RequiresAuth: true,
	})

	ctx := WithMetadata(context.Background(), meta)
	got := FromContext(ctx)

	require.Equal(t, "/api/users/:id", got.Route())
	require.Equal(t, "/api/users/42", got.Path())
	require.Equal(t, "admin", got.Username())
	require.Equal(t, "user-1", got.UserID())
	require.Equal(t, "tenant-1", got.TenantID())
	require.Equal(t, "42", got.Param("id"))
	require.Equal(t, []string{"blue", "green"}, got.Query()["tag"])
	require.Equal(t, "tag=blue&tag=green", got.RawQuery())
	require.Equal(t, "/api/users/42?tag=blue&tag=green", got.RequestURI())
	require.Equal(t, "203.0.113.5", got.ClientIP())
	require.Equal(t, "sample-agent/1.0", got.UserAgent())
	require.Equal(t, "example.com", got.Host())
	require.True(t, got.TLS())
	require.True(t, got.RequiresAuth())
}
