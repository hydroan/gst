package database_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// statementsRecorded returns how many statements of operation on table the
// metric holds for the default database, among those the database answered
// statusCode, "" for the ones it answered no error. Every such series must
// name the dialect under test the way the OpenTelemetry semantic conventions
// name it, and the database and the server the dialect is configured for,
// the port where it is not the one the dialect listens on by default.
func statementsRecorded(t *testing.T, table, operation, statusCode string) uint64 {
	t.Helper()

	var (
		system, namespace, host string
		port, defaultPort       uint
	)
	switch config.App.Database.Type {
	case config.DBSqlite:
		system = "sqlite"
	case config.DBPostgres:
		system, namespace, host, port, defaultPort = "postgresql", config.App.Postgres.Database, config.App.Postgres.Host, config.App.Postgres.Port, 5432
	default:
		system, namespace, host, port, defaultPort = "mysql", config.App.MySQL.Database, config.App.MySQL.Host, config.App.MySQL.Port, 3306
	}
	wantPort := ""
	if port != defaultPort {
		wantPort = strconv.FormatUint(uint64(port), 10)
	}

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var recorded uint64
	for _, family := range families {
		if family.GetName() != "db_client_operation_duration_seconds" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["db_collection_name"] != table || labels["db_operation_name"] != operation || labels["db_response_status_code"] != statusCode {
				continue
			}
			require.Equal(t, system, labels["db_system_name"])
			require.Equal(t, namespace, labels["db_namespace"])
			require.Equal(t, host, labels["server_address"])
			require.Equal(t, wantPort, labels["server_port"])
			require.Equal(t, statusCode, labels["error_type"])
			recorded += series.GetHistogram().GetSampleCount()
		}
	}
	return recorded
}

// TestTheStatementsOfTheDefaultDatabaseAreRecorded pins, on every dialect,
// that the handle the dialect opened is measured: a write is one statement
// recorded under db_client_operation_duration_seconds with its table and its
// operation, and a write colliding with the primary key is one recorded with
// the code the dialect's database answers it, MySQL's error number,
// PostgreSQL's SQLSTATE code and sqlite's extended result code, although the
// caller is answered the sentinel the error was translated to.
func TestTheStatementsOfTheDefaultDatabaseAreRecorded(t *testing.T) {
	ctx := context.Background()
	const table = "test_mixed_unique_items"
	collision := map[config.DBType]string{config.DBMySQL: "1062", config.DBPostgres: "23505", config.DBSqlite: "1555"}[config.App.Database.Type]
	inserted, collided := statementsRecorded(t, table, "INSERT", ""), statementsRecorded(t, table, "INSERT", collision)

	first := &TestMixedUniqueItem{Code: "measured-code", Ref: "measured-ref", Name: "first"}
	require.NoError(t, database.Database[*TestMixedUniqueItem](ctx).Create(first))
	t.Cleanup(func() { _ = database.Database[*TestMixedUniqueItem](ctx).Delete(first) })
	second := &TestMixedUniqueItem{Code: "another-measured-code", Ref: "another-measured-ref", Name: "second"}
	second.ID = first.ID
	require.ErrorIs(t, database.Database[*TestMixedUniqueItem](ctx).Create(second), database.ErrDuplicatedKey)

	require.Equal(t, inserted+1, statementsRecorded(t, table, "INSERT", ""))
	require.Equal(t, collided+1, statementsRecorded(t, table, "INSERT", collision))
}
