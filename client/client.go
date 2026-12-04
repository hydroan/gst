package client

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/transport/circuitbreaker"
	"github.com/hydroan/gst/internal/transport/inflight"
)

// Client is a service-level HTTP client for one gst backend: it carries the
// base address, the connection with its cookie jar, credentials and shared
// headers. Per-request state — the context the call runs under, the path,
// the payload and the query parameters — is passed per call, so one client
// serves every endpoint of the service and can be reused across requests
// safely.
type Client struct {
	addr       string
	httpClient *http.Client
	timeout    time.Duration // applied by New, see WithTimeout
	username   string
	password   string
	token      string

	header http.Header
	debug  bool

	logger gst.Logger

	circuitBreaker bool                    // set by WithCircuitBreaker
	breaker        *circuitbreaker.Breaker // built by New, see WithCircuitBreaker
}

// New creates a new client instance with given service base address and
// options. The address must start with "http://" or "https://". The client owns
// an isolated http.Client with its own cookie jar, so a login response cookie
// is carried on every later request automatically. With WithCircuitBreaker,
// New reads the server the breaker counts its drops by from the address as
// well, and fails on an address that is no URL.
func New(addr string, opts ...Option) (*Client, error) {
	addr = strings.TrimRight(addr, "/")
	if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
		return nil, errors.New("addr must start with http:// or https://")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create the cookie jar")
	}
	client := &Client{
		httpClient: &http.Client{Jar: jar},
		header:     http.Header{},
		addr:       addr,
		logger:     logger.New(""),
	}
	client.header.Set("User-Agent", gst.FrameworkName)
	client.header.Set("Content-Type", "application/json")

	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(client)
	}
	if client.timeout > 0 {
		httpClient := *client.httpClient
		httpClient.Timeout = client.timeout
		client.httpClient = &httpClient
	}
	if client.circuitBreaker {
		server, err := url.Parse(addr)
		if err != nil {
			return nil, errors.Wrap(err, "failed to parse the address")
		}
		client.breaker = circuitbreaker.New(inflight.TransportHTTP, server.Hostname(), serverPort(server))
	}

	return client, nil
}
