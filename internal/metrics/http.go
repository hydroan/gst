package metrics

import "net/http"

// The labels the metrics of HTTP requests carry, the requests the process
// serves and the ones it sends alike: the attributes of the conventions
// written the way Prometheus writes a name.
const (
	// LabelHTTPRequestMethod labels a series with the method of the requests it
	// counts, the conventions' http.request.method (see HTTPRequestMethod).
	LabelHTTPRequestMethod = "http_request_method"
	// LabelHTTPResponseStatusCode labels a series with the status the
	// requests it counts were answered with, the conventions'
	// http.response.status_code.
	LabelHTTPResponseStatusCode = "http_response_status_code"
	// LabelNetworkProtocolVersion labels a series with the version of HTTP the
	// requests it counts spoke, the conventions' network.protocol.version (see
	// NetworkProtocolVersion).
	LabelNetworkProtocolVersion = "network_protocol_version"
)

// methodQuery is the QUERY method, the one method the conventions know that
// net/http names no constant for.
const methodQuery = "QUERY"

// HTTPRequestMethod returns the value http_request_method takes for a
// request of method: method itself when it is one the conventions know — the
// methods of RFC 9110, PATCH and QUERY — and _OTHER for any other. The method
// of a request is whatever its client wrote, and a label taking it as it
// comes would let a client grow the series without bound.
func HTTPRequestMethod(method string) string {
	switch method {
	case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace, methodQuery:
		return method
	}
	return valueOther
}

// NetworkProtocolVersion returns the value network_protocol_version takes
// for a message of HTTP major.minor, the version the way the conventions
// write one — 1.0, 1.1, 2 or 3 — and nothing for a version that is none of
// them.
func NetworkProtocolVersion(major, minor int) string {
	switch major {
	case 1:
		if minor == 0 {
			return "1.0"
		}
		return "1.1"
	case 2:
		return "2"
	case 3:
		return "3"
	}
	return ""
}
