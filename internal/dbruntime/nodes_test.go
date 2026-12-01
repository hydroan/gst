package dbruntime_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/dbruntime"
	"github.com/hydroan/gst/internal/dbruntime/dbnode"
	"github.com/hydroan/gst/internal/testutil/tracingtest"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"gorm.io/plugin/dbresolver"
)

func TestAttachNodesRoundTrip(t *testing.T) {
	handle := new(gorm.DB)
	require.Nil(t, dbruntime.NodesFor(handle), "a plain handle carries no nodes")

	nodes := []dbruntime.Node{{Role: dbnode.RolePrimary}, {Role: dbnode.RoleReplica}}
	dbruntime.AttachNodes(handle, nodes)
	require.Equal(t, nodes, dbruntime.NodesFor(handle))

	dbruntime.AttachNodes(handle, nil)
	require.Nil(t, dbruntime.NodesFor(handle), "nil detaches")
}

func TestParseReplicaEndpointSplitsHostAndPortOrNamesTheBadEntry(t *testing.T) {
	t.Run("host_and_port_are_split", func(t *testing.T) {
		host, port, err := dbruntime.ParseReplicaEndpoint("10.0.0.1:3306")
		require.NoError(t, err)
		require.Equal(t, "10.0.0.1", host)
		require.EqualValues(t, 3306, port)
	})

	t.Run("a_bracketed_address_keeps_its_host", func(t *testing.T) {
		// An IPv6 replica is written the way every other address is, so the
		// brackets belong to the notation rather than to the host.
		host, port, err := dbruntime.ParseReplicaEndpoint("[::1]:5432")
		require.NoError(t, err)
		require.Equal(t, "::1", host)
		require.EqualValues(t, 5432, port)
	})

	// A malformed entry fails initialization instead of being skipped, so each
	// of these has to report rather than return a zero endpoint: a replica that
	// silently never joined would read as "all reads on the primary".
	for name, endpoint := range map[string]string{
		"no_port":            "10.0.0.1",
		"empty_endpoint":     "",
		"non_numeric_port":   "10.0.0.1:primary",
		"port_above_the_max": "10.0.0.1:70000",
	} {
		t.Run("rejects_"+name, func(t *testing.T) {
			_, _, err := dbruntime.ParseReplicaEndpoint(endpoint)

			require.Error(t, err)
			// The message names the offending entry, which is what turns a
			// typo in a replica list into something findable.
			require.ErrorContains(t, err, "want host:port")
			require.ErrorContains(t, err, endpoint)
		})
	}
}

// TestAttachResolverReturnsAHandleSafeToReuse pins that the handle
// AttachResolver returns, the one database.DB answers with once replicas are
// configured, can be chained on again and again the way a handle without
// replicas can: a condition one chain set is no condition of the next.
func TestAttachResolverReturnsAHandleSafeToReuse(t *testing.T) {
	type reusedRecord struct {
		ID   uint
		Name string
	}
	dir := t.TempDir()
	primary, err := gorm.Open(sqlite.Open(filepath.Join(dir, "primary.db")), &gorm.Config{})
	require.NoError(t, err)
	handle, err := dbruntime.AttachResolver(primary, []gorm.Dialector{sqlite.Open(filepath.Join(dir, "replica.db"))})
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, node := range dbruntime.NodesFor(handle) {
			require.NoError(t, node.DB.Close())
		}
		dbruntime.AttachNodes(handle, nil)
	})
	require.NoError(t, handle.AutoMigrate(&reusedRecord{}))
	require.NoError(t, handle.Create(&[]reusedRecord{{Name: "first"}, {Name: "second"}}).Error)

	var named []reusedRecord
	require.NoError(t, handle.Where("name = ?", "first").Find(&named).Error)
	require.Len(t, named, 1)
	var all []reusedRecord
	require.NoError(t, handle.Find(&all).Error)
	require.Len(t, all, 2, "the condition of the chain before is no condition of this one")
}

// TestAttachResolverMarksThePrimaryUnderAPreparedSession pins the role a
// statement of a session opened with PrepareStmt is marked with, a session a
// project may open on the handle: the resolver hands such a session the pool
// it picks wrapped in a prepared-statement layer, and a statement the primary
// serves outside a transaction — a write skipping the default transaction, a
// read under the handle's Write pin — is still marked primary.
func TestAttachResolverMarksThePrimaryUnderAPreparedSession(t *testing.T) {
	type preparedRecord struct {
		ID   uint
		Name string
	}
	dir := t.TempDir()
	primary, err := gorm.Open(sqlite.Open(filepath.Join(dir, "primary.db")), &gorm.Config{})
	require.NoError(t, err)
	handle, err := dbruntime.AttachResolver(primary, []gorm.Dialector{sqlite.Open(filepath.Join(dir, "replica.db"))})
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, node := range dbruntime.NodesFor(handle) {
			require.NoError(t, node.DB.Close())
		}
		dbruntime.AttachNodes(handle, nil)
	})
	require.NoError(t, handle.AutoMigrate(&preparedRecord{}))

	var roles []string
	record := func(stmt *gorm.DB) { roles = append(roles, dbnode.RoleFromContext(stmt.Statement.Context)) }
	require.NoError(t, handle.Callback().Create().After("gst:db_role").Register("test:role", record))
	require.NoError(t, handle.Callback().Query().After("gst:db_role").Register("test:role", record))

	prepared := handle.Session(&gorm.Session{PrepareStmt: true, SkipDefaultTransaction: true})
	require.NoError(t, prepared.Create(&preparedRecord{Name: "prepared"}).Error)
	var found []preparedRecord
	require.NoError(t, prepared.Find(&found).Error)
	require.Len(t, found, 1, "the read is served by the primary, which holds the row")
	require.Equal(t, []string{dbnode.RolePrimary, dbnode.RolePrimary}, roles)
}

// roleLogger stands in for the SQL log: it keeps the role the context of
// each statement carries as gorm hands the statement over to be logged.
type roleLogger struct {
	gormlogger.Interface
	roles []string
}

func (l *roleLogger) Trace(ctx context.Context, _ time.Time, _ func() (string, int64), _ error) {
	l.roles = append(l.roles, dbnode.RoleFromContext(ctx))
}

// TestAttachResolverTellsTheSQLLogTheRoleWithTracingOn pins that the role of
// the node that served a statement reaches the SQL log on a handle that is
// traced as well, a read on the primary and one sent to a replica alike. The
// tracing plugin ends a statement by putting back the context the statement
// had before the plugin's own span, which is before the role was marked on
// it, so the role is marked again once the plugin is done. The span of the
// statement carries the role too, as db.role: the mark made before the
// statement lands on the span the plugin opened for it.
func TestAttachResolverTellsTheSQLLogTheRoleWithTracingOn(t *testing.T) {
	type tracedRecord struct {
		ID   uint
		Name string
	}
	tracingtest.Enable(t)
	recorder := tracingtest.Record(t)
	dir := t.TempDir()
	logged := &roleLogger{Interface: gormlogger.Discard}
	primary, err := gorm.Open(sqlite.Open(filepath.Join(dir, "primary.db")), &gorm.Config{Logger: logged})
	require.NoError(t, err)
	dbruntime.InstrumentTracing(primary)
	handle, err := dbruntime.AttachResolver(primary, []gorm.Dialector{sqlite.Open(filepath.Join(dir, "replica.db"))})
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, node := range dbruntime.NodesFor(handle) {
			require.NoError(t, node.DB.Close())
		}
		dbruntime.AttachNodes(handle, nil)
	})
	require.NoError(t, handle.AutoMigrate(&tracedRecord{}))
	require.NoError(t, handle.Clauses(dbresolver.Read).AutoMigrate(&tracedRecord{}))

	logged.roles = nil
	var found []tracedRecord
	require.NoError(t, handle.Find(&found).Error)
	require.NoError(t, handle.Clauses(dbresolver.Read).Find(&found).Error)

	require.Equal(t, []string{dbnode.RolePrimary, dbnode.RoleReplica}, logged.roles)

	var onSpans []string
	for _, span := range recorder.Ended() {
		if span.Name() != "gorm.Query" {
			continue
		}
		for _, attr := range span.Attributes() {
			if attr.Key == "db.role" {
				onSpans = append(onSpans, attr.Value.AsString())
			}
		}
	}
	require.GreaterOrEqual(t, len(onSpans), 2, "the spans of the two reads carry the role")
	require.Equal(t, []string{dbnode.RolePrimary, dbnode.RoleReplica}, onSpans[len(onSpans)-2:])
}
