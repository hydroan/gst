package provider_test

import (
	"testing"

	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/testutil/providertest"
	"github.com/stretchr/testify/require"

	// Every provider package registers itself from init. Importing them all
	// here lets the tests below prove that each package under provider/
	// self-registers under its package name and declares the logger its own
	// log file is written through; a new provider package fails them until it
	// self-registers and joins this import list.
	_ "github.com/hydroan/gst/provider/cassandra"
	_ "github.com/hydroan/gst/provider/clickhouse"
	_ "github.com/hydroan/gst/provider/elastic"
	_ "github.com/hydroan/gst/provider/etcd"
	_ "github.com/hydroan/gst/provider/influxdb"
	_ "github.com/hydroan/gst/provider/kafka"
	_ "github.com/hydroan/gst/provider/ldap"
	_ "github.com/hydroan/gst/provider/minio"
	_ "github.com/hydroan/gst/provider/mongo"
	_ "github.com/hydroan/gst/provider/mqtt"
	_ "github.com/hydroan/gst/provider/nats"
	_ "github.com/hydroan/gst/provider/rethinkdb"
	_ "github.com/hydroan/gst/provider/rocketmq"
	_ "github.com/hydroan/gst/provider/scylla"
)

// TestEveryProviderPackageSelfRegisters requires a registration for each
// package under provider/: a provider that forgot its init registration would
// never start, and its first use would fail in production instead of here.
func TestEveryProviderPackageSelfRegisters(t *testing.T) {
	registered := make(map[string]bool)
	for _, c := range lifecycle.Components(lifecycle.StageProvider) {
		registered[c.Name] = true
	}

	for name := range providertest.PackageNames(t) {
		require.True(t, registered[name], "provider package %q must self-register under its package name", name)
	}
}

// TestEveryProviderDeclaresItsLogger requires every provider to declare
// SetLogger, through which the provider stage hands it the logger writing
// <name>.log, enabled or not (see lifecycle.Start), except clickhouse, which
// logs through no logger of its own.
func TestEveryProviderDeclaresItsLogger(t *testing.T) {
	for _, c := range lifecycle.Components(lifecycle.StageProvider) {
		if c.Name == "clickhouse" {
			require.Nil(t, c.SetLogger, "clickhouse logs through no logger of its own")
			continue
		}
		require.NotNil(t, c.SetLogger, "provider %q must declare SetLogger to get its own log file", c.Name)
	}
}
