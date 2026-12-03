package config

import (
	"time"

	"github.com/spf13/viper"
)

type (
	// Mode is the deployment environment label of the process, shown by the
	// version endpoint, the startup log and the otel resource. Any text is
	// accepted; the constants below are the conventional values.
	Mode string
)

// The conventional values of Mode.
const (
	Prod  = "prod"
	Stg   = "stg"
	Pre   = "pre"
	Test  = "test"
	Dev   = "dev"
	Local = "local"
)

const (
	SERVER_DOMAIN = "SERVER_DOMAIN"
	SERVER_MODE   = "SERVER_MODE"
	SERVER_LISTEN = "SERVER_LISTEN"
	SERVER_PORT   = "SERVER_PORT"

	SERVER_TRUSTED_PROXIES = "SERVER_TRUSTED_PROXIES"

	SERVER_WEBSOCKET_ORIGINS = "SERVER_WEBSOCKET_ORIGINS"

	SERVER_SHUTDOWN_DELAY = "SERVER_SHUTDOWN_DELAY"

	SERVER_READ_TIMEOUT  = "SERVER_READ_TIMEOUT"
	SERVER_WRITE_TIMEOUT = "SERVER_WRITE_TIMEOUT"
	SERVER_IDLE_TIMEOUT  = "SERVER_IDLE_TIMEOUT"

	SERVER_MAX_IN_FLIGHT_REQUESTS = "SERVER_MAX_IN_FLIGHT_REQUESTS"
)

type Server struct {
	Mode   Mode   `json:"mode" mapstructure:"mode" ini:"mode" yaml:"mode"`
	Listen string `json:"listen" mapstructure:"listen" ini:"listen" yaml:"listen"`
	Port   int    `json:"port" mapstructure:"port" ini:"port" yaml:"port"`
	Domain string `json:"domain" mapstructure:"domain" ini:"domain" yaml:"domain"`

	// TrustedProxies lists the CIDR blocks, or lone addresses, of the
	// proxies allowed to report a client address through X-Forwarded-For or
	// X-Real-IP, to the HTTP and the gRPC listener alike.
	//
	// It is empty by default, and an empty list trusts no peer: the client
	// address is then read off the connection, which the caller cannot
	// rewrite. A deployment behind a load balancer or ingress names that
	// network here — until it does, the client address it records, logs and
	// limits by is that of the proxy, the same for every client.
	TrustedProxies []string `json:"trusted_proxies" mapstructure:"trusted_proxies" ini:"trusted_proxies" yaml:"trusted_proxies"`

	// WebSocketOrigins lists the origins, beside the host a request is sent
	// to, whose pages may open a WebSocket connection: host patterns as
	// path.Match reads them, app.example.com or *.example.com, matched
	// without regard to case against the host of the handshake's Origin
	// header, or against its scheme and host, https://app.example.com, when
	// the pattern carries a scheme.
	//
	// It is empty by default, which admits the pages of the host the request
	// is sent to and no others. A browser sends its cookies with a handshake
	// whichever page opens it, so a script of every origin listed here acts
	// with the session of the user signed in. A handshake carrying no Origin
	// header, which a browser always sends, is not held to the list.
	WebSocketOrigins []string `json:"websocket_origins" mapstructure:"websocket_origins" ini:"websocket_origins" yaml:"websocket_origins"`

	// ShutdownDelay is how long the process keeps serving after it is asked
	// to stop, before the listener starts draining.
	//
	// It is zero by default, which begins the drain at once. A deployment
	// whose load balancer routes by readiness sets it to that balancer's
	// polling interval plus a margin: readiness starts failing the moment the
	// process is told to stop — by a signal, or by a listener or a component
	// that failed — and this window is what the balancer needs to notice and
	// stop opening new connections here. Without it the process can refuse
	// connections the balancer is still sending. A second signal ends the
	// wait, and a process that must not wait on anything — work that will not
	// stop once its lease is lost — skips it.
	ShutdownDelay time.Duration `json:"shutdown_delay" mapstructure:"shutdown_delay" ini:"shutdown_delay" yaml:"shutdown_delay"`

	ReadTimeout time.Duration `json:"read_timeout" mapstructure:"read_timeout" ini:"read_timeout" yaml:"read_timeout"`
	// WriteTimeout is the time a request is given to be answered in, on both
	// listeners, 15 seconds by default: the context of the request ends
	// then, stopping the work that honors it, and an HTTP request whose
	// response has not started is answered 504, a unary gRPC call
	// DeadlineExceeded. The HTTP connection is given a tenth more for its
	// writes, the room that 504 goes out in. A stream is held to no such
	// time, Server-Sent Events, a WebSocket connection and a streaming rpc
	// alike, and zero or less holds no request to any.
	WriteTimeout time.Duration `json:"write_timeout" mapstructure:"write_timeout" ini:"write_timeout" yaml:"write_timeout"`
	IdleTimeout  time.Duration `json:"idle_timeout" mapstructure:"idle_timeout" ini:"idle_timeout" yaml:"idle_timeout"`

	// MaxInFlightRequests is the most requests the process answers at once,
	// over both listeners together, 1000 by default: one that arrives while
	// that many are being answered is refused at once, an HTTP request with
	// 503 and a Retry-After of one second, a unary gRPC call with
	// Unavailable and a grpc-retry-pushback-ms trailer of one second, and
	// counted in gst_requests_rejected_total. A stream takes no place among
	// them, Server-Sent Events, a WebSocket connection and a streaming rpc
	// alike, nor does what the listeners serve of their own: the probes, the
	// metrics and the documentation of the HTTP listener, the health and the
	// reflection service of the gRPC server. Zero or less refuses no request.
	//
	// Once the limit is reached, a request taken spends on average the limit
	// over the requests the process finishes a second in it, and the slowest
	// several times that: the requests waiting on a connection of a pool are
	// not served in the order they arrived (STRESS.md, scenario 10, has the
	// measurements). A process sets the limit lower when several times that
	// average comes near the time server.write_timeout gives a request.
	MaxInFlightRequests int `json:"max_in_flight_requests" mapstructure:"max_in_flight_requests" ini:"max_in_flight_requests" yaml:"max_in_flight_requests"`
}

func (*Server) setDefaults(v *viper.Viper) {
	v.SetDefault("server.mode", Dev)
	v.SetDefault("server.listen", "")
	v.SetDefault("server.port", 8080)
	v.SetDefault("server.domain", "")
	v.SetDefault("server.trusted_proxies", []string{})
	v.SetDefault("server.websocket_origins", []string{})
	v.SetDefault("server.shutdown_delay", 0)
	v.SetDefault("server.read_timeout", 15*time.Second)
	v.SetDefault("server.write_timeout", 15*time.Second)
	v.SetDefault("server.idle_timeout", 60*time.Second)
	v.SetDefault("server.max_in_flight_requests", 1000)
}
