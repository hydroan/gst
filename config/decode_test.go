package config_test

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/stretchr/testify/require"
)

// nestedDefaults is registered the way a project registers a section: from an
// init function, before any Init.
func init() {
	config.Register[nestedDefaults]()
}

// TestEnvironmentCarriesATimeAndAMap pins the two kinds of value an
// environment variable could not carry: the framework's own build time, and
// the tag map of the metrics client. Both are ordinary configuration keys, so
// a deployment that configures everything through the environment — a
// container, a k8s pod — must be able to set them there.
func TestEnvironmentCarriesATimeAndAMap(t *testing.T) {
	t.Setenv(config.APP_BUILD_TIME, "2026-07-01T08:30:15+08:00")
	t.Setenv(config.INFLUXDB_DEFAULT_TAGS, "env=prod, region=cn-south")

	filename := filepath.Join(t.TempDir(), "config.ini")
	requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
	config.SetConfigFile(filename)
	require.NoError(t, config.Init())

	require.Equal(t,
		time.Date(2026, 7, 1, 8, 30, 15, 0, time.FixedZone("UTC+8", 8*3600)).UTC(),
		config.App.AppInfo.BuildTime.UTC(),
		"a time arrives in RFC 3339, the one format the framework reads from outside")
	require.Equal(t, map[string]string{"env": "prod", "region": "cn-south"}, config.App.Influxdb.DefaultTags,
		"a map arrives as key=value pairs, the one spelling a single variable can carry")
}

// TestMalformedMapEnvironmentValueNamesTheVariable pins the other half: a
// value that is not a map fails at startup naming the variable, instead of
// reaching the client as an empty tag set.
func TestMalformedMapEnvironmentValueNamesTheVariable(t *testing.T) {
	t.Setenv(config.INFLUXDB_DEFAULT_TAGS, "env:prod")

	filename := filepath.Join(t.TempDir(), "config.ini")
	requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
	config.SetConfigFile(filename)
	err := config.Init()
	require.ErrorContains(t, err, config.INFLUXDB_DEFAULT_TAGS)
}

// nestedDefaults is a section whose values sit behind a pointer, the shape a
// project reaches for when a group of settings is optional.
type nestedDefaults struct {
	Endpoint string       `json:"endpoint" mapstructure:"endpoint" default:"127.0.0.1:9000"`
	TLS      *nestedTLS   `json:"tls" mapstructure:"tls"`
	Retry    *nestedRetry `json:"retry" mapstructure:"retry"`
}

type nestedTLS struct {
	CertFile string `json:"cert_file" mapstructure:"cert_file" default:"/etc/gst/tls.crt"`
	Enabled  bool   `json:"enabled" mapstructure:"enabled" default:"true"`
}

type nestedRetry struct {
	Attempts int           `json:"attempts" mapstructure:"attempts" default:"3"`
	Interval time.Duration `json:"interval" mapstructure:"interval" default:"2s"`
}

// TestSectionDefaultsReachBehindNilPointers pins that a default tag means the
// same wherever the field sits. Skipping the tags behind a nil pointer would
// bring a section declaring values up with zeros, and the project would only
// find out when the empty value reached whatever reads it.
func TestSectionDefaultsReachBehindNilPointers(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "config.ini")
	requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
	config.SetConfigFile(filename)
	require.NoError(t, config.Init())

	section := config.Get[*nestedDefaults]()
	require.Equal(t, "127.0.0.1:9000", section.Endpoint)
	require.NotNil(t, section.TLS, "a nil pointer is filled in, not left for the reader to check")
	require.Equal(t, "/etc/gst/tls.crt", section.TLS.CertFile)
	require.True(t, section.TLS.Enabled)
	require.NotNil(t, section.Retry)
	require.Equal(t, 3, section.Retry.Attempts)
	require.Equal(t, 2*time.Second, section.Retry.Interval)
}

// TestDurationWrittenAsANumberIsRefused pins that a duration needs its unit in
// every file format: a bare number in YAML, JSON or TOML arrives as a number,
// which would otherwise decode as nanoseconds and leave a timeout of "15" at
// fifteen nanoseconds without a word; an INI file hands the same text over as
// a string, which the string hook refuses already. Zero alone carries no unit.
func TestDurationWrittenAsANumberIsRefused(t *testing.T) {
	clearConfigEnvForTest(t)
	for _, tt := range []struct {
		format string
		bare   string
		unit   string
		zero   string
	}{
		{format: "yaml", bare: "server:\n  read_timeout: 15\n", unit: "server:\n  read_timeout: 15s\n", zero: "server:\n  read_timeout: 0\n"},
		{format: "json", bare: `{"server": {"read_timeout": 15}}`, unit: `{"server": {"read_timeout": "15s"}}`, zero: `{"server": {"read_timeout": 0}}`},
		{format: "toml", bare: "[server]\nread_timeout = 15\n", unit: "[server]\nread_timeout = \"15s\"\n", zero: "[server]\nread_timeout = 0\n"},
		{format: "ini", bare: "[server]\nread_timeout = 15\n", unit: "[server]\nread_timeout = 15s\n", zero: "[server]\nread_timeout = 0\n"},
	} {
		t.Run(tt.format, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "config."+tt.format)
			config.SetConfigFile(filename)

			requireWriteConfigFile(t, filename, tt.bare)
			err := config.Init()
			require.Error(t, err, "a duration without a unit must be refused, not read as nanoseconds")
			require.ErrorContains(t, err, "read_timeout", "the refusal names the key")
			require.ErrorContains(t, err, "unit")

			requireWriteConfigFile(t, filename, tt.unit)
			require.NoError(t, config.Init())
			require.Equal(t, 15*time.Second, config.App.Server.ReadTimeout)

			requireWriteConfigFile(t, filename, tt.zero)
			require.NoError(t, config.Init(), "zero carries no unit, as it carries none in time.ParseDuration")
			require.Equal(t, time.Duration(0), config.App.Server.ReadTimeout)
		})
	}
}

// TestValueOutsideItsSetIsRefused pins the decode of every configuration
// value whose type admits a fixed set of spellings, the closed-set types of
// the framework's sections: text outside the set fails Init naming the key
// and quoting the text, from the environment and from a file alike, and text
// inside the set is read as the spelling the type writes, whatever its letter
// case and surrounding space. Every section gets the same refusal; none reads
// a default of its own in place of text it does not know.
func TestValueOutsideItsSetIsRefused(t *testing.T) {
	cases := []struct {
		variable string
		key      string
		outside  string
		inside   string
		want     string
		read     func() string
	}{
		{config.DATABASE_TYPE, "database.type", "oracle", " MySQL ", "mysql", func() string { return string(config.App.Database.Type) }},
		{config.LOGGER_OUTPUT, "logger.output", "syslog", "File", "file", func() string { return string(config.App.Logger.Output) }},
		{config.LOGGER_LEVEL, "logger.level", "verbose", " WARNING ", "warn", func() string { return string(config.App.Logger.Level) }},
		{config.LOGGER_FORMAT, "logger.format", "console", "Text", "text", func() string { return string(config.App.Logger.Format) }},
		{config.KAFKA_SASL_MECHANISM, "kafka.sasl_mechanism", "oauth", "SCRAM-SHA-256", "scram-sha-256", func() string { return string(config.App.Kafka.SASLMechanism) }},
		{config.LOGGER_HTTP_BODY_LOG_REQUEST, "logger.http_body.log_request", "sometimes", "Error", "error", func() string { return string(config.App.Logger.HTTPBody.LogRequest) }},
		{config.LOGGER_HTTP_BODY_LOG_RESPONSE, "logger.http_body.log_response", "sometimes", " All ", "all", func() string { return string(config.App.Logger.HTTPBody.LogResponse) }},
		{config.CASSANDRA_CONSISTENCY, "cassandra.consistency", "most", "QUORUM", "quorum", func() string { return string(config.App.Cassandra.Consistency) }},
		{config.CASSANDRA_RETRY_POLICY, "cassandra.retry_policy", "fallthrough", "Exponential_Backoff", "exponential_backoff", func() string { return string(config.App.Cassandra.RetryPolicy) }},
		{config.MONGO_READ_CONCERN, "mongo.read_concern", "eventual", "Majority", "majority", func() string { return string(config.App.Mongo.ReadConcern) }},
		{config.MONGO_WRITE_CONCERN, "mongo.write_concern", "-1", " Journaled ", "journaled", func() string { return string(config.App.Mongo.WriteConcern) }},
		{config.SCYLLA_CONSISTENCY, "scylla.consistency", "most", "LOCAL_QUORUM", "local_quorum", func() string { return string(config.App.Scylla.Consistency) }},
		{config.SCYLLA_RETRY_POLICY, "scylla.retry_policy", "never", "Simple", "simple", func() string { return string(config.App.Scylla.RetryPolicy) }},
		{config.SCYLLA_RECONNECT_POLICY, "scylla.reconnect_policy", "linear", "Exponential", "exponential", func() string { return string(config.App.Scylla.ReconnectPolicy) }},
		{config.ROCKETMQ_CONSUME_FROM_WHERE, "rocketmq.consume_from_where", "middle", "First_Offset", "first_offset", func() string { return string(config.App.RocketMQ.ConsumeFromWhere) }},
		{config.OTEL_EXPORTER_OTLP_PROTOCOL, "otel.exporter_otlp_protocol", "http/json", "GRPC", "grpc", func() string { return string(config.App.OTEL.ExporterOTLPProtocol) }},
		{config.OTEL_EXPORTER_OTLP_COMPRESSION, "otel.exporter_otlp_compression", "brotli", "Gzip", "gzip", func() string { return string(config.App.OTEL.ExporterOTLPCompression) }},
		{config.OTEL_TRACES_SAMPLER, "otel.traces_sampler", "sometimes", "Always_On", "always_on", func() string { return string(config.App.OTEL.TracesSampler) }},
	}
	for _, tt := range cases {
		t.Run(tt.key, func(t *testing.T) {
			clearConfigEnvForTest(t)
			filename := filepath.Join(t.TempDir(), "config.ini")
			requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
			config.SetConfigFile(filename)

			t.Setenv(tt.variable, tt.outside)
			err := config.Init()
			require.Error(t, err, "text outside the set must be refused, not read as a default")
			require.ErrorContains(t, err, tt.key, "the refusal names the key")
			require.ErrorContains(t, err, tt.outside, "the refusal quotes the text")

			t.Setenv(tt.variable, tt.inside)
			require.NoError(t, config.Init())
			require.Equal(t, tt.want, tt.read(), "text inside the set reads as the spelling the type writes")
		})
	}

	t.Run("file", func(t *testing.T) {
		clearConfigEnvForTest(t)
		filename := filepath.Join(t.TempDir(), "config.yaml")
		config.SetConfigFile(filename)

		requireWriteConfigFile(t, filename, "database:\n  type: oracle\n")
		err := config.Init()
		require.Error(t, err, "a file is held to the set the same as the environment")
		require.ErrorContains(t, err, "database.type")
		require.ErrorContains(t, err, "oracle")

		requireWriteConfigFile(t, filename, "database:\n  type: Postgres\n")
		require.NoError(t, config.Init())
		require.Equal(t, config.DBPostgres, config.App.Database.Type)
	})
}

// TestOperationOutsideTheOperationsIsRefusedInAList pins the one key naming
// a list out of a set, audit.exclude_operations: an entry that is no
// operation the log records, a hook phase among them, or is left empty,
// fails Init naming the key and quoting the entry, from the environment and
// from a file alike, and an entry that is one, any action, is read as the
// framework writes it, whatever its letter case and surrounding space.
func TestOperationOutsideTheOperationsIsRefusedInAList(t *testing.T) {
	for _, tt := range []struct{ list, outside string }{
		{"list,lst", `"lst"`},
		{"remove", `"remove"`},
		{"list,", `""`},
		{"create_before", `"create_before"`},
		{"export,list_after", `"list_after"`},
	} {
		t.Run(tt.list, func(t *testing.T) {
			clearConfigEnvForTest(t)
			filename := filepath.Join(t.TempDir(), "config.ini")
			requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
			config.SetConfigFile(filename)

			t.Setenv(config.AUDIT_EXCLUDE_OPERATIONS, tt.list)
			err := config.Init()
			require.Error(t, err, "an entry that is no operation must be refused, not left to exclude nothing")
			require.ErrorContains(t, err, "audit.exclude_operations", "the refusal names the key")
			require.ErrorContains(t, err, tt.outside, "the refusal quotes the entry")
		})
	}

	t.Run("inside", func(t *testing.T) {
		clearConfigEnvForTest(t)
		filename := filepath.Join(t.TempDir(), "config.ini")
		requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
		config.SetConfigFile(filename)

		require.NoError(t, config.Init())
		require.Equal(t, []apiaction.Phase{apiaction.List, apiaction.Get, apiaction.SSE}, config.App.Audit.ExcludeOperations,
			"the reads that are the bulk of the traffic, and the streams that only read, are left out by default")

		t.Setenv(config.AUDIT_EXCLUDE_OPERATIONS, " List , GET,patch_many")
		require.NoError(t, config.Init())
		require.Equal(t, []apiaction.Phase{apiaction.List, apiaction.Get, apiaction.PatchMany},
			config.App.Audit.ExcludeOperations, "an entry reads as the spelling the framework writes")

		t.Setenv(config.AUDIT_EXCLUDE_OPERATIONS, "import,Export,SSE,stream")
		require.NoError(t, config.Init())
		require.Equal(t, []apiaction.Phase{apiaction.Import, apiaction.Export, apiaction.SSE, apiaction.Stream},
			config.App.Audit.ExcludeOperations, "every action is an operation the log records")
	})

	t.Run("file", func(t *testing.T) {
		clearConfigEnvForTest(t)
		filename := filepath.Join(t.TempDir(), "config.yaml")
		config.SetConfigFile(filename)

		requireWriteConfigFile(t, filename, "audit:\n  exclude_operations: [create, remove]\n")
		err := config.Init()
		require.Error(t, err, "a file is held to the operations the same as the environment")
		require.ErrorContains(t, err, "audit.exclude_operations")
		require.ErrorContains(t, err, `"remove"`)

		requireWriteConfigFile(t, filename, "audit:\n  exclude_operations: [Create, delete_many]\n")
		require.NoError(t, config.Init())
		require.Equal(t, []apiaction.Phase{apiaction.Create, apiaction.DeleteMany}, config.App.Audit.ExcludeOperations)
	})
}

// TestCommaSeparatedTextReadsIntoAListOfNumbers pins the spelling an INI file
// and an environment variable have for a list whose entries are not strings:
// the entries separated by commas, the space around each left out.
func TestCommaSeparatedTextReadsIntoAListOfNumbers(t *testing.T) {
	clearConfigEnvForTest(t)
	filename := filepath.Join(t.TempDir(), "config.ini")
	requireWriteConfigFile(t, filename, "[elasticsearch]\nretry_on_status = 502, 503\n")
	config.SetConfigFile(filename)

	require.NoError(t, config.Init())
	require.Equal(t, []int{502, 503}, config.App.Elasticsearch.RetryOnStatus)

	t.Setenv(config.ELASTICSEARCH_RETRY_ON_STATUS, "429,504")
	require.NoError(t, config.Init())
	require.Equal(t, []int{429, 504}, config.App.Elasticsearch.RetryOnStatus)
}

// TestWriteConcernAdmitsNumbersAndTagNames pins the one set open at one end:
// mongo.write_concern names majority or journaled, a number of acknowledging
// members, or a write concern the replica set itself defines, whose name is
// kept as written. Only a number that is negative or is not one is refused.
func TestWriteConcernAdmitsNumbersAndTagNames(t *testing.T) {
	clearConfigEnvForTest(t)
	filename := filepath.Join(t.TempDir(), "config.ini")
	requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
	config.SetConfigFile(filename)

	for _, tt := range []struct{ text, want string }{
		{" 3 ", "3"},
		{"myRegion", "myRegion"},
	} {
		t.Setenv(config.MONGO_WRITE_CONCERN, tt.text)
		require.NoError(t, config.Init(), tt.text)
		require.Equal(t, config.WriteConcern(tt.want), config.App.Mongo.WriteConcern)
	}
	for _, text := range []string{"1x", "-2"} {
		t.Setenv(config.MONGO_WRITE_CONCERN, text)
		err := config.Init()
		require.Error(t, err, text)
		require.ErrorContains(t, err, "mongo.write_concern")
	}
}

// TestSizeReadsAUnitAndRefusesTheRest pins how a key carrying a size reads:
// text with a unit is bytes, SI or binary, a bare number is bytes, an empty
// value is zero, and any other text, a negative size among it, fails Init
// naming the key. A file hands a bare number over as a number and it reads
// the same.
func TestSizeReadsAUnitAndRefusesTheRest(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		clearConfigEnvForTest(t)
		filename := filepath.Join(t.TempDir(), "config.yaml")
		config.SetConfigFile(filename)
		requireWriteConfigFile(t, filename, "logger:\n  http_body:\n    max_body_size: 65536\n")
		require.NoError(t, config.Init())
		require.Equal(t, "65536", fmt.Sprint(config.App.Logger.HTTPBody.MaxBodySize))
	})

	clearConfigEnvForTest(t)
	filename := filepath.Join(t.TempDir(), "config.ini")
	requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
	config.SetConfigFile(filename)

	for _, tt := range []struct{ text, want string }{
		{"8MiB", "8388608"},
		{" 64KB ", "64000"},
		{"4096", "4096"},
		{"", "0"},
	} {
		t.Setenv(config.LOGGER_HTTP_BODY_MAX_BODY_SIZE, tt.text)
		require.NoError(t, config.Init(), tt.text)
		require.Equal(t, tt.want, fmt.Sprint(config.App.Logger.HTTPBody.MaxBodySize), tt.text)
	}
	for _, text := range []string{"lots", "-1KB"} {
		t.Setenv(config.LOGGER_HTTP_BODY_MAX_BODY_SIZE, text)
		err := config.Init()
		require.Error(t, err, text)
		require.ErrorContains(t, err, "logger.http_body.max_body_size")
	}
}

// TestNumberOutsideItsRangeIsRefused pins the keys with a bounded range: a
// value outside it fails Init naming the key, from the environment and as a
// number in a file alike, and the bounds themselves pass.
func TestNumberOutsideItsRangeIsRefused(t *testing.T) {
	for _, tt := range []struct{ variable, key, outside, inside string }{
		{config.CACHE_MAX_ENTRIES, "cache.max_entries", "-1", "10000000"},
		{config.CACHE_MAX_ENTRIES, "cache.max_entries", "10000001", "0"},
		{config.LDAP_SCOPE, "ldap.scope", "3", "0"},
		{config.LDAP_DEREF, "ldap.deref", "-1", "3"},
	} {
		t.Run(tt.key+"="+tt.outside, func(t *testing.T) {
			clearConfigEnvForTest(t)
			filename := filepath.Join(t.TempDir(), "config.ini")
			requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
			config.SetConfigFile(filename)

			t.Setenv(tt.variable, tt.outside)
			err := config.Init()
			require.Error(t, err, "a value outside the range must be refused, not read as a default")
			require.ErrorContains(t, err, tt.key)
			require.ErrorContains(t, err, tt.outside)

			t.Setenv(tt.variable, tt.inside)
			require.NoError(t, config.Init())
		})
	}

	t.Run("file", func(t *testing.T) {
		clearConfigEnvForTest(t)
		filename := filepath.Join(t.TempDir(), "config.yaml")
		config.SetConfigFile(filename)
		requireWriteConfigFile(t, filename, "cache:\n  max_entries: -5\n")
		err := config.Init()
		require.Error(t, err, "a number in a file is held to the range the same as the environment")
		require.ErrorContains(t, err, "cache.max_entries")
	})

	t.Run("every_section_at_once", func(t *testing.T) {
		clearConfigEnvForTest(t)
		filename := filepath.Join(t.TempDir(), "config.yaml")
		config.SetConfigFile(filename)
		requireWriteConfigFile(t, filename, "cache:\n  max_entries: -5\nldap:\n  scope: 7\n")
		err := config.Init()
		require.ErrorContains(t, err, "cache.max_entries", "each section with a range is checked")
		require.ErrorContains(t, err, "ldap.scope", "and every key outside its range is named at once")
	})
}

// TestNegativeNumberIntoAnUnsignedKeyIsRefused pins that a key whose value
// cannot be negative, a port, a capacity or a size, refuses a negative number
// in every file format with numbers of its own: YAML, JSON and TOML hand -1
// over as a number, which a lenient decode would otherwise wrap around to a
// huge unsigned value without a word. An INI file and the environment hand
// the same text over as a string, which the decoder refuses already.
func TestNegativeNumberIntoAnUnsignedKeyIsRefused(t *testing.T) {
	clearConfigEnvForTest(t)
	for _, tt := range []struct {
		format   string
		negative string
		zero     string
	}{
		{format: "yaml", negative: "mysql:\n  port: -1\nlogger:\n  http_body:\n    max_body_size: -5\n", zero: "mysql:\n  port: 0\n"},
		{format: "json", negative: `{"mysql": {"port": -1}, "logger": {"http_body": {"max_body_size": -5}}}`, zero: `{"mysql": {"port": 0}}`},
		{format: "toml", negative: "[mysql]\nport = -1\n[logger.http_body]\nmax_body_size = -5\n", zero: "[mysql]\nport = 0\n"},
	} {
		t.Run(tt.format, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "config."+tt.format)
			config.SetConfigFile(filename)

			requireWriteConfigFile(t, filename, tt.negative)
			err := config.Init()
			require.Error(t, err, "a negative number must be refused, not wrapped around")
			require.ErrorContains(t, err, "mysql.port", "the refusal names the key")
			require.ErrorContains(t, err, "-1", "and quotes the number")
			require.ErrorContains(t, err, "logger.http_body.max_body_size", "a size is held to the same rule")

			requireWriteConfigFile(t, filename, tt.zero)
			require.NoError(t, config.Init())
			require.Equal(t, uint(0), config.App.MySQL.Port)
		})
	}

	t.Run("ini", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "config.ini")
		config.SetConfigFile(filename)
		requireWriteConfigFile(t, filename, "[mysql]\nport = -1\n")
		require.ErrorContains(t, config.Init(), "mysql.port")
	})

	t.Run("environment", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "config.ini")
		requireWriteConfigFile(t, filename, "[app]\nname = \"sample\"\n")
		config.SetConfigFile(filename)
		t.Setenv(config.MYSQL_PORT, "-1")
		err := config.Init()
		require.ErrorContains(t, err, "mysql.port")
		require.ErrorContains(t, err, "-1")
	})
}
