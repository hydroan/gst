// Package database provides the framework database facade built on top of GORM.
//
// The package exposes a model-scoped Database handle for the reads and writes
// of records, query options, dry-run SQL generation, SQL capture, cleanup,
// health checks, and transactions. Each independent operation must start from
// Database[M](ctx); reusing a handle after a terminal operation can retain GORM
// clauses from the previous chain.
//
// Tables used by Database[M](ctx) are expected to exist before an operation
// chain runs. Framework startup prepares registered tables through the
// internal database runtime.
//
// A non-default database instance is a plain *gorm.DB the application builds
// once, typically with a dialect New function such as clickhouse.New, and
// holds itself. It is reached through DatabaseOn, SelectOn, UnionAllOn,
// TransactionOn, and CleanupOn; the entry point that opens a chain decides
// the instance, never a mid-chain option. Transactions never cross
// instances, and the application owns the instance's schema: the framework
// does not create tables on it.
//
// # Dialect support
//
// MySQL, PostgreSQL, and SQLite carry the full surface described above with
// identical behavior; the test suite runs against all three. The one stored
// time base is the UTC wall clock, and the two documented per-dialect splits
// are Upsert's conflict target (see Upsert) and row locks on SQLite (see
// WithLock); SQLite also reads a result row's time fields through a stand-in
// struct, which leaves a time inside an embedded driver.Valuer struct to that
// struct's own Scan (see Select).
//
// # Error-stack contract
//
// GORM and the SQL drivers hand back errors that carry no run-time stack
// trace, and the framework sentinels (ErrRecordNotFound, ErrDuplicatedKey)
// only carry the useless init-time stack of their package-level definition.
// This package therefore embeds the run-time stack at every first-hand exit
// of such an error — the first line where the error enters framework code —
// via errors.WithStack. The stack captured there still holds every caller
// frame, so the error_stack log field written by the logging layer (which
// reports the deepest run-time stack in the unwrap chain) locates the exact
// call site in any caller: service code, model hooks, DAOs, cron jobs — with
// no logging or wrapping required at the call sites themselves.
//
// The rules, so a change keeps exactly one capture point per error chain:
//
//   - a stack-less GORM/driver/sentinel error is wrapped once, at its
//     first-hand exit;
//   - errors this package builds itself (errors.New / errors.Wrap of a
//     sentinel) already capture the stack at construction and are left alone;
//   - forwarding sites return errors unchanged: re-wrapping adds a shallower
//     stack the deepest-stack rule ignores, at pure cost.
//
// Wrapping preserves the unwrap chain, so errors.Is/As checks against
// ErrRecordNotFound, ErrDuplicatedKey, and friends see through it.
//
// ClickHouse is an analytical database: an instance the application opens
// (see clickhouse.New), or the default database itself when database.type
// names it. Supported on it:
//
//   - the read path: List, Get, Count, First, Last, Take, WithQuery, the
//     filter operators, ordering, paging, and cursor pagination;
//   - the whole select path: grouping, measures, conditional measures,
//     time buckets, HAVING, window functions, Qualify, ordering, paging,
//     and Count, UnionAll over selects of the instance, and the joined
//     selects of Select (JoinSelect, LeftJoinSelect), whose LEFT JOIN answers
//     NULL for an unmatched row because the instance is opened with
//     join_use_nulls on — a server setting of the connection, so a LEFT JOIN
//     the application writes itself against the handle answers NULL there
//     too, where the server's default would answer the column's default
//     value;
//   - a write path with a deliberately weaker contract — no model hooks, no
//     transaction boundary: Create is plain batch INSERTs (no
//     ErrDuplicatedKey; ClickHouse has no unique constraints), Delete is a
//     lightweight DELETE by primary key, within the caller's tenant like
//     every other write, and always physical (no soft delete), Update and
//     UpdateByID are asynchronous ALTER TABLE ... UPDATE
//     mutations for low-frequency data correction (accepted, not awaited; no
//     ErrRecordNotFound). Each entry point's doc states the details.
//
// Not carried by ClickHouse, answering ErrUnsupportedOnDialect: correlated
// EXISTS subqueries (FilterExists) and JSON containment (jsoncontains),
// Upsert (no conflict semantics), Cleanup (no soft-delete regime), a delete
// by conditions (its DELETE goes by primary key), every write of a versioned
// model (no matched rows for the version check), Transaction/TransactionOn,
// WithLock, the reads WithReplica() sends to a replica (no replica role of
// its own; WithReplica(false) is a no-op), the dry run of Create (the
// driver's batch insert ignores DryRun), and the model joins of Select (no
// unique constraint to prove a join on). The instance's schema — engine,
// ORDER BY, partitioning — is hand-written DDL owned by the application:
// neither bootstrap nor "gg migrate" creates or alters ClickHouse tables,
// bootstrap only verifies that a registered model's table exists.
package database
