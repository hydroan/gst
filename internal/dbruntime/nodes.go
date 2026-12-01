package dbruntime

import (
	"database/sql"
	"net"
	"strconv"
	"sync"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/dbruntime/dbnode"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"
)

// Node is one connection pool of a database handle, named by its role.
type Node struct {
	Role string
	DB   *sql.DB
}

// nodeRegistry maps a connection handle to its nodes, keyed by the handle
// pointer — the same identity that keys context transactions. Only handles
// with replicas attached appear here; a plain handle's single pool needs no
// registry.
var nodeRegistry sync.Map

// AttachNodes records the nodes behind one handle; nil detaches.
func AttachNodes(handle *gorm.DB, nodes []Node) {
	if len(nodes) == 0 {
		nodeRegistry.Delete(handle)
		return
	}
	nodeRegistry.Store(handle, nodes)
}

// NodesFor reports the nodes attached to handle, nil for a plain handle.
func NodesFor(handle *gorm.DB) []Node {
	if nodes, ok := nodeRegistry.Load(handle); ok {
		return nodes.([]Node) //nolint:errcheck
	}
	return nil
}

// ParseReplicaEndpoint splits one configured replica entry into host and
// port. The accepted shape is exactly "host:port" — a replica shares every
// other connection setting with the primary, so the address is all an entry
// may carry. A malformed entry fails database initialization instead of
// being skipped: a replica that silently never joined would disguise a
// configuration typo as "all reads on the primary".
func ParseReplicaEndpoint(endpoint string) (host string, port uint, err error) {
	host, portText, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", 0, errors.Wrapf(err, "invalid replica endpoint %q, want host:port", endpoint)
	}
	parsed, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return "", 0, errors.Wrapf(err, "invalid replica endpoint %q, want host:port", endpoint)
	}
	return host, uint(parsed), nil
}

// AttachResolver wires replica dialectors into a handle and returns the
// Write-pinned handle the application must keep. It is the one place the
// whole replica setup happens, shared by the dialect packages:
//
//   - the resolver is installed with the framework's pool limits applied to
//     EVERY node — a replica pool with no limits would grow unbounded;
//   - a role observer stamps each statement's context with the node role
//     that served it, which the SQL logger surfaces as db_role and the
//     active span records as db.role — with replicas in play, "which node
//     answered this query" must never be a guess. The resolver's own
//     TraceResolverMode cannot do this: it only prefixes the logged SQL
//     text with [source] or [replica], keeps the role under a context key
//     it does not export, and leaves the statements of a transaction
//     unmarked. A handle that is traced as well is instrumented first (see
//     InstrumentTracing): the observer marks the role once more after the
//     tracing plugin's callbacks, which run in the order they were
//     registered in and take the first mark off the context;
//   - the handle's nodes are registered under the pinned handle pointer, so
//     database.Stats and the pool metrics see every pool;
//   - the returned handle carries the Write pin that keeps reads on the
//     primary unless a model or call site says otherwise, and is a session,
//     safe to chain on again and again.
func AttachResolver(db *gorm.DB, replicas []gorm.Dialector) (*gorm.DB, error) {
	resolver := dbresolver.Register(dbresolver.Config{Replicas: replicas})
	resolver.SetMaxIdleConns(config.App.Database.MaxIdleConns).
		SetMaxOpenConns(config.App.Database.MaxOpenConns).
		SetConnMaxLifetime(config.App.Database.ConnMaxLifetime).
		SetConnMaxIdleTime(config.App.Database.ConnMaxIdleTime)
	if err := db.Use(resolver); err != nil {
		return nil, errors.Wrap(err, "failed to install read-replica resolver")
	}

	primaryPool := db.Config.ConnPool
	if err := installRoleObserver(db, primaryPool); err != nil {
		return nil, err
	}

	// A chain method answers with an instance gorm reuses for the next
	// call, its statement keeping every condition the calls before it set,
	// so the pin is taken as a new session, which copies the statement on
	// every call: the application chains on the handle it keeps again and
	// again.
	pinned := db.Clauses(dbresolver.Write).Session(&gorm.Session{})
	nodes := make([]Node, 0, len(replicas)+1)
	if err := resolver.Call(func(pool gorm.ConnPool) error {
		sqlDB, ok := pool.(*sql.DB)
		if !ok {
			return nil
		}
		role := dbnode.RoleReplica
		if pool == primaryPool {
			role = dbnode.RolePrimary
		}
		nodes = append(nodes, Node{Role: role, DB: sqlDB})
		return nil
	}); err != nil {
		return nil, errors.Wrap(err, "failed to enumerate database nodes")
	}
	AttachNodes(pinned, nodes)
	return pinned, nil
}

// The names the role observer registers its callbacks under: the one that
// stamps the role before a statement runs, and the one that stamps it again
// for the SQL log once the statement has run.
const (
	roleCallback    = "gst:db_role"
	roleLogCallback = "gst:db_role_log"
)

// installRoleObserver registers the role-stamping callbacks. The one before
// a statement runs after the resolver's own callbacks — "*"-anchored
// callbacks sort first — so the statement's ConnPool is already the pool that
// will serve it. The one after a statement runs once every callback
// registered before it has, the tracing plugin's among them: the plugin ends
// its span by putting the statement's context back to what it was before the
// span, which is before the role was stamped, and gorm hands the SQL log the
// context only after that.
func installRoleObserver(db *gorm.DB, primaryPool gorm.ConnPool) error {
	mark := func(stmt *gorm.DB) { markStatementRole(stmt, primaryPool) }
	remark := func(stmt *gorm.DB) {
		if dbnode.RoleFromContext(stmt.Statement.Context) == "" {
			stmt.Statement.Context = dbnode.WithRole(stmt.Statement.Context, statementRole(stmt, primaryPool))
		}
	}
	callbacks := db.Callback()
	for _, statement := range []struct {
		before, after func(name string, fn func(*gorm.DB)) error
	}{
		{callbacks.Create().Before("gorm:create").Register, callbacks.Create().After("gorm:create").Register},
		{callbacks.Query().Before("gorm:query").Register, callbacks.Query().After("gorm:query").Register},
		{callbacks.Update().Before("gorm:update").Register, callbacks.Update().After("gorm:update").Register},
		{callbacks.Delete().Before("gorm:delete").Register, callbacks.Delete().After("gorm:delete").Register},
		{callbacks.Row().Before("gorm:row").Register, callbacks.Row().After("gorm:row").Register},
		{callbacks.Raw().Before("gorm:raw").Register, callbacks.Raw().After("gorm:raw").Register},
	} {
		if err := statement.before(roleCallback, mark); err != nil {
			return errors.Wrap(err, "failed to register database role observer")
		}
		if err := statement.after(roleLogCallback, remark); err != nil {
			return errors.Wrap(err, "failed to register database role observer")
		}
	}
	return nil
}

// markStatementRole stamps the role that serves the statement into the
// statement context, plus onto the active span.
func markStatementRole(stmt *gorm.DB, primaryPool gorm.ConnPool) {
	role := statementRole(stmt, primaryPool)
	stmt.Statement.Context = dbnode.WithRole(stmt.Statement.Context, role)
	if span := trace.SpanFromContext(stmt.Statement.Context); span.IsRecording() {
		span.SetAttributes(attribute.String("db.role", role))
	}
}

// statementRole resolves which role serves the statement. A transaction
// connection always answers primary — transactions never leave it — and
// everything else compares against the primary pool, unwrapped from the
// prepared-statement layer the resolver puts around the pool it picks for a
// session opened with PrepareStmt.
func statementRole(stmt *gorm.DB, primaryPool gorm.ConnPool) string {
	pool := stmt.Statement.ConnPool
	if _, inTx := pool.(gorm.TxCommitter); inTx {
		return dbnode.RolePrimary
	}
	if prepared, ok := pool.(*gorm.PreparedStmtDB); ok {
		pool = prepared.ConnPool
	}
	if pool != primaryPool {
		return dbnode.RoleReplica
	}
	return dbnode.RolePrimary
}
