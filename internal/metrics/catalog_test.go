package metrics_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	_ "github.com/hydroan/gst/authz/rbac"
	_ "github.com/hydroan/gst/cronjob"
	_ "github.com/hydroan/gst/dcache"
	_ "github.com/hydroan/gst/httpclient"
	_ "github.com/hydroan/gst/internal/audit"
	_ "github.com/hydroan/gst/internal/cache/registry"
	_ "github.com/hydroan/gst/internal/grpcclient"
	_ "github.com/hydroan/gst/internal/interceptor"
	_ "github.com/hydroan/gst/internal/lease"
	_ "github.com/hydroan/gst/internal/logger"
	_ "github.com/hydroan/gst/internal/middleware"
	_ "github.com/hydroan/gst/internal/router"
	_ "github.com/hydroan/gst/internal/sse"
	_ "github.com/hydroan/gst/internal/transport/inflight"
	_ "github.com/hydroan/gst/internal/transport/ratelimit"
	_ "github.com/hydroan/gst/leader"
	_ "github.com/hydroan/gst/lock"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// described reads the name and the labels of a metric out of what its
// descriptor prints. A descriptor keeps both to itself, and a metric with
// labels is gathered only once it has a series, so the descriptors the
// registry hands out are the one view there is of every metric registered.
var described = regexp.MustCompile(`fqName: "([^"]+)".*variableLabels: \{([^}]*)\}`)

// TestTheMetricsOfTheFramework pins the metrics the packages imported above
// register on the default registry, the one the metrics endpoint serves, by
// name and by label: what the OpenTelemetry semantic conventions name under
// the conventions' names and attributes, and what only the framework has
// under gst_. A metric one of them adds, renames or relabels shows up here,
// beside the list README.md gives. The test sees the packages it imports and
// no others: a package that begins to register metrics joins the imports.
func TestTheMetricsOfTheFramework(t *testing.T) {
	registry, ok := prometheus.DefaultRegisterer.(*prometheus.Registry)
	require.True(t, ok, "the default registerer is the default registry")
	descs := make(chan *prometheus.Desc)
	go func() {
		registry.Describe(descs)
		close(descs)
	}()
	registered := map[string][]string{}
	for desc := range descs {
		found := described.FindStringSubmatch(desc.String())
		require.NotNil(t, found, desc.String())
		name := found[1]
		if !slices.ContainsFunc(
			[]string{"gst_", "http_server_", "http_client_", "rpc_server_", "rpc_client_", "db_client_"},
			func(prefix string) bool { return strings.HasPrefix(name, prefix) },
		) {
			continue
		}
		labels := []string{}
		if found[2] != "" {
			labels = strings.Split(found[2], ",")
		}
		registered[name] = labels
	}

	require.Equal(t, map[string][]string{
		"http_server_request_duration_seconds": {
			"http_request_method", "url_scheme", "http_route", "http_response_status_code", "error_type", "network_protocol_version",
		},
		"http_server_active_requests": {"http_request_method", "url_scheme"},
		"http_client_request_duration_seconds": {
			"http_request_method", "server_address", "server_port", "http_response_status_code", "error_type", "network_protocol_version",
		},
		"rpc_server_call_duration_seconds": {"rpc_system_name", "rpc_method", "rpc_status_code", "error_type"},
		"rpc_client_call_duration_seconds": {
			"rpc_system_name", "rpc_method", "rpc_status_code", "error_type", "server_address", "server_port",
		},
		"db_client_operation_duration_seconds": {
			"db_system_name", "db_namespace", "db_collection_name", "db_operation_name",
			"db_response_status_code", "error_type", "server_address", "server_port",
		},
		"gst_stream_active_connections":              {"transport"},
		"gst_stream_connection_duration_seconds":     {"transport", "status"},
		"gst_panics_recovered_total":                 {"kind"},
		"gst_requests_rejected_total":                {"transport"},
		"gst_ratelimit_rejected_total":               {"transport"},
		"gst_ratelimit_fallback_total":               {"transport"},
		"gst_client_circuit_breaker_rejected_total":  {"transport", "server_address", "server_port"},
		"gst_sse_events_published_total":             {},
		"gst_sse_events_dropped_total":               {},
		"gst_cache_gets_total":                       {"cache", "result"},
		"gst_cache_evictions_total":                  {"cache"},
		"gst_cache_entries":                          {"cache"},
		"gst_dcache_events_dropped_total":            {"cache"},
		"gst_dcache_events_failed_total":             {"cache"},
		"gst_cronjob_run_duration_seconds":           {"name", "outcome"},
		"gst_cronjob_last_success_timestamp_seconds": {"name"},
		"gst_cronjob_active_runs":                    {"name"},
		"gst_cronjob_skipped_instants_total":         {"name"},
		"gst_leader_is_leader":                       {"name"},
		"gst_lease_lost_total":                       {"name"},
		"gst_lock_tries_total":                       {"name", "outcome"},
		"gst_authz_decisions_total":                  {"effect", "allowed_by", "denied_by"},
		"gst_authz_policy_diverged":                  {},
		"gst_audit_write_failures_total":             {},
		"gst_log_messages_total":                     {"level"},
		"gst_build_info":                             {"version", "revision", "branch", "goversion", "goos", "goarch", "tags"},
	}, registered)
}
