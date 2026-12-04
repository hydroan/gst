package bootstrap

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/testutil/providertest"
	"github.com/stretchr/testify/require"
)

// sampleProvider is the stand-in provider TestMain registers, disabled like
// every provider the default configuration leaves off.
const sampleProvider = "sample"

// sampleProviderLogger is the logger the provider stage binds sampleProvider.
var sampleProviderLogger gst.Logger

// TestBootstrapGivesEachProviderItsOwnLogFile proves the bootstrap runs the
// provider stage, which binds every provider declaring SetLogger, enabled or
// not, a logger writing <name>.log in the configured log directory: the
// stand-in TestMain registers gets its logger and its file. That every
// provider package declares SetLogger is checked where they are all linked,
// in internal/integration/provider.
func TestBootstrapGivesEachProviderItsOwnLogFile(t *testing.T) {
	bootstrapProcess(t)

	require.NotNil(t, sampleProviderLogger, "the provider stage must bind the provider its logger")
	require.FileExists(t, filepath.Join(bootstrapLogDir, sampleProvider+".log"), "the provider must get its own log file")
}

// TestEveryProviderHasAConfigurationSwitch proves the switch list bootstrap
// warns from names every package under provider/ and nothing else: a
// provider added without its switch would have its "enabled but not linked"
// warning silently never fire. Every Enabled switch in the configuration is
// turned on by reflection, so a new section joins the check on its own.
func TestEveryProviderHasAConfigurationSwitch(t *testing.T) {
	withFreshConfig(t)

	enableEverySwitch(reflect.ValueOf(config.App).Elem())
	// With ClickHouse as the primary database its switch serves the dialect,
	// not the provider; any other primary keeps it in the provider list.
	config.App.Database.Type = config.DBMySQL

	enabled := make(map[string]bool)
	for _, name := range enabledProviders() {
		enabled[name] = true
	}
	require.Equal(t, providertest.PackageNames(t), enabled, "the switch list must name exactly the packages under provider/")
}

// TestEnabledProvidersNamesTheEnabledSections proves the names come from the
// enabled switches alone, under the provider package names the linked
// providers are compared against.
func TestEnabledProvidersNamesTheEnabledSections(t *testing.T) {
	withFreshConfig(t)

	require.Empty(t, enabledProviders())

	config.App.Kafka.Enabled = true
	config.App.Elasticsearch.Enabled = true
	require.Equal(t, []string{"elastic", "kafka"}, enabledProviders())
}

// TestEnabledProvidersLeaveClickhouseToThePrimaryDialect proves the
// clickhouse switch names the provider only while ClickHouse is not the
// primary database: as the primary database the switch enables the dialect,
// and a binary without the provider is in order.
func TestEnabledProvidersLeaveClickhouseToThePrimaryDialect(t *testing.T) {
	withFreshConfig(t)

	config.App.Clickhouse.Enabled = true
	config.App.Database.Type = config.DBClickHouse
	require.Empty(t, enabledProviders())

	config.App.Database.Type = config.DBMySQL
	require.Equal(t, []string{"clickhouse"}, enabledProviders())
}

// withFreshConfig points the configuration at an empty one for the test and
// restores the previous one afterwards.
func withFreshConfig(t *testing.T) {
	t.Helper()

	original := config.App
	config.App = new(config.Config)
	t.Cleanup(func() { config.App = original })
}

// enableEverySwitch sets every bool field named Enabled that sits directly
// inside a section of the configuration.
func enableEverySwitch(cfg reflect.Value) {
	for _, section := range cfg.Fields() {
		if section.Kind() != reflect.Struct {
			continue
		}
		enabledField := section.FieldByName("Enabled")
		if enabledField.IsValid() && enabledField.Kind() == reflect.Bool && enabledField.CanSet() {
			enabledField.SetBool(true)
		}
	}
}

// TestUnlinkedProvidersAreTheEnabledOnesTheBinaryLacks proves the warning
// bootstrap logs names exactly the enabled providers no package linked.
func TestUnlinkedProvidersAreTheEnabledOnesTheBinaryLacks(t *testing.T) {
	require.Equal(t, []string{"nats"}, unlinkedProviders([]string{"kafka", "nats"}, []string{"kafka", "mongo"}))
	require.Empty(t, unlinkedProviders([]string{"kafka"}, []string{"kafka"}))
	require.Empty(t, unlinkedProviders(nil, nil))
}
