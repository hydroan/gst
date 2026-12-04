package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/execctx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// Do sends one request on ctx and parses the response envelope. It is the
// non-generic floor under the verb functions: use it when the caller needs
// envelope details such as TraceID or Cookies instead of a decoded payload.
//
// ctx is the context of the call — in a service, the service context itself.
// Its deadline and its cancellation end the request, the reading of the
// response included, and the request then fails with the context's error. A
// nil ctx is refused.
//
// The request carries the trace ctx belongs to: the W3C trace context of the
// span open on it, and the framework's own X-Trace-ID header with the trace
// id the work runs under — a request's, a cron round's, a leader tenure's.
// The upstream continues that trace, so its access log, its statement
// comments and the trace_id of its answer all name the caller's trace id. A
// context that belongs to no trace sends neither header.
func (c *Client) Do(ctx context.Context, method, path string, payload any, opts ...RequestOption) (*Envelope, error) {
	req, err := c.newRequest(ctx, method, path, payload, opts)
	if err != nil {
		return nil, err
	}
	return c.roundTrip(req)
}

// newRequest builds the HTTP request on ctx: URL from the service address
// plus path and encoded query parameters, body from payload, headers and
// credentials from the client, and the trace headers of ctx.
func (c *Client) newRequest(ctx context.Context, method, path string, payload any, opts []RequestOption) (*http.Request, error) {
	encoded, err := newRequestConfig(opts).encode()
	if err != nil {
		return nil, errors.Wrap(err, "failed to encode the query parameters")
	}
	url := c.addr
	if path != "" {
		url = c.addr + "/" + strings.TrimLeft(path, "/")
	}
	if encoded != "" {
		url += "?" + encoded
	}

	var reader io.Reader
	if payload != nil {
		switch v := payload.(type) {
		case []byte:
			reader = bytes.NewReader(v)
		default:
			data, marshalErr := json.Marshal(v)
			if marshalErr != nil {
				return nil, errors.Wrap(marshalErr, "failed to marshal the payload")
			}
			reader = bytes.NewReader(data)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create the request")
	}
	if len(c.username) > 0 {
		req.SetBasicAuth(c.username, c.password)
	}
	if len(c.token) > 0 {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	maps.Copy(req.Header, c.header)

	// The trace is carried the two ways the framework's own server reads it:
	// the W3C headers of the span open on ctx, which the propagator writes
	// only when the caller runs with OpenTelemetry, and the framework's trace
	// id header, which the server falls back to when the W3C headers are
	// absent or it runs without OpenTelemetry. A context that belongs to no
	// trace gets neither: the client invents no identity of its own.
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
	if traceID := execctx.FromContext(ctx).TraceID; traceID != "" {
		req.Header.Set(execctx.HeaderTraceID, traceID)
	}
	return req, nil
}

// sendRequest hands req to the client's http.Client and returns what it
// answers, the request recorded in requestDuration as one that took from here
// to the headers of its answer and counted by the breaker of the client; a
// request the breaker drops is not sent, and the call fails with
// ErrCircuitBreakerOpen.
func (c *Client) sendRequest(req *http.Request) (*http.Response, error) {
	if err := c.breaker.Allow(); err != nil {
		return nil, err
	}
	begin := time.Now()
	rsp, err := c.httpClient.Do(req)
	observeRequest(req, rsp, err, time.Since(begin))
	c.markRequest(rsp, err)
	return rsp, err
}

// markRequest counts in the breaker of the client the request that ended
// with rsp and err. The server accepted it when it answered with a status
// under 500, and did not when it answered with 500 or more or when no answer
// came, the request timing out or the server unreachable; a request its
// caller canceled says nothing of the server and counts for nothing.
func (c *Client) markRequest(rsp *http.Response, err error) {
	switch {
	case c.breaker == nil, rsp == nil && errors.Is(err, context.Canceled):
	case rsp != nil && rsp.StatusCode < http.StatusInternalServerError, rsp == nil && err == nil:
		c.breaker.MarkSuccess()
	default:
		c.breaker.MarkFailed()
	}
}

// roundTrip sends the request and parses the envelope.
func (c *Client) roundTrip(req *http.Request) (*Envelope, error) {
	if c.debug {
		if dump, err := httputil.DumpRequest(req, true); err == nil {
			c.logger.Debugz(string(dump))
		}
	}

	httpRsp, err := c.sendRequest(req)
	if err != nil {
		return nil, errors.Wrap(err, "failed to send the request")
	}
	defer httpRsp.Body.Close()

	body, err := io.ReadAll(httpRsp.Body)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read the response body")
	}
	if c.debug {
		if dump, err := httputil.DumpResponse(httpRsp, false); err == nil {
			c.logger.Debugz(string(dump) + string(body))
		}
	}
	return parseEnvelope(httpRsp, body)
}

// parseEnvelope turns one HTTP response into an Envelope, or an *Error when
// the server rejected the request with a non-2xx status, carrying the fields
// the rejection names in the error member of its envelope. The envelope
// decode is best-effort so a non-JSON error page still produces an *Error
// carrying the raw body.
func parseEnvelope(httpRsp *http.Response, body []byte) (*Envelope, error) {
	res := new(Envelope)
	if len(body) > 0 {
		_ = json.Unmarshal(body, res)
	}

	if httpRsp.StatusCode < 200 || httpRsp.StatusCode >= 300 {
		// A rejection naming fields lists them in the error member of its
		// envelope; one carrying no such member names none.
		var refused struct {
			Error struct {
				FieldViolations []FieldViolation `json:"field_violations"`
			} `json:"error"`
		}
		if len(body) > 0 {
			_ = json.Unmarshal(body, &refused)
		}
		return nil, &Error{
			StatusCode:      httpRsp.StatusCode,
			Msg:             res.Msg,
			TraceID:         res.TraceID,
			FieldViolations: refused.Error.FieldViolations,
			Body:            body,
		}
	}

	res.Cookies = httpRsp.Cookies()
	return res, nil
}
