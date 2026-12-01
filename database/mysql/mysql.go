// Package mysql is the MySQL dialect of the framework's database layer: Init
// opens the default connection when the configuration selects MySQL, New opens
// a handle from a configuration of the caller's, and DryRun returns a handle
// that builds statements without connecting.
package mysql

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/cockroachdb/errors"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/dbruntime"
	"github.com/hydroan/gst/internal/dbruntime/dberror"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/tlsconfig"
	"go.uber.org/zap"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// Init opens the default MySQL connection when database.type selects MySQL,
// and makes it the default database that database.Database and database.DB
// use; otherwise it does nothing.
func Init() error {
	cfg := config.App.MySQL
	if config.App.Database.Type != config.DBMySQL {
		return nil
	}

	db, err := New(cfg)
	if err != nil {
		return errors.Wrap(err, "failed to connect to mysql")
	}
	zap.S().Infow("successfully connect to mysql", "host", cfg.Host, "port", cfg.Port, "database", cfg.Database)
	return dbruntime.InitDatabase(db)
}

// New creates and returns a new MySQL database connection with the given
// configuration. With tracing configured on, the returned handle carries the
// GORM OpenTelemetry tracing plugin, so application-held instances passed to
// DatabaseOn, SelectOn, UnionAllOn, TransactionOn, and CleanupOn are traced
// like the default database. Every statement the handle runs is recorded
// under db_client_operation_duration_seconds (see dbruntime.InstrumentMetrics).
// The pool runs under the connection limits of the [database] configuration,
// the same ones the default handle runs under. A configuration turning TLS
// on encrypts every connection of the handle, the replicas' included (see
// registerTLS).
func New(cfg config.MySQL) (*gorm.DB, error) {
	tlsName, err := registerTLS(cfg)
	if err != nil {
		return nil, err
	}

	// The write failures a client's data brings on come back as portable
	// sentinels (gorm.ErrDuplicatedKey, gorm.ErrForeignKeyViolated and the
	// rest) through the translation installed below, the framework's own
	// table (see translate) first and the driver's after it; gorm's
	// TranslateError stays off, dbruntime.InstallErrorTranslation says why.
	// Statements run over the text protocol with client-side parameter
	// interpolation — no gorm PrepareStmt, no server-side prepared
	// statements; buildDSN explains why.
	db, err := gorm.Open(mysql.Open(buildDSN(cfg, tlsName)), &gorm.Config{Logger: logger.Gorm, NowFunc: dbruntime.NowUTC})
	if err != nil {
		return nil, err
	}
	if err = dbruntime.InstrumentMetrics(db, metrics.NewDBClientOperationDuration(dbSystemName, cfg.Database, cfg.Host, cfg.Port, defaultPort), statusCode); err != nil {
		return nil, err
	}
	if err = dbruntime.InstallErrorTranslation(db, translate); err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, errors.Wrap(err, "failed to get mysql db")
	}
	dbruntime.ConfigurePool(pool)
	dbruntime.InstrumentTracing(db)
	return attachReplicas(db, cfg, tlsName)
}

// dryRunDSN is the shortest DSN the driver parses; the dry-run handle never
// dials it.
const dryRunDSN = "/"

// DryRun returns a handle on the MySQL dialect that never connects: gorm's
// dry-run mode builds statements without running them, the version query of
// the dialect's initialization is skipped and no ping is made. It answers
// schema questions where no server is at hand, above all the column type a
// field gets on MySQL: the column inspection gg builds into a project
// validates the models' index declarations against it (see
// model.ValidateIndexes), which is how gg check refuses a declaration MySQL
// cannot honor without a database. The handle logs nothing, since it runs
// nothing.
func DryRun() (*gorm.DB, error) {
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: dryRunDSN, SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, Logger: gormlogger.Discard})
	if err != nil {
		return nil, errors.Wrap(err, "failed to open the mysql dry-run handle")
	}
	return db, nil
}

// attachReplicas wires the configured read replicas into the handle and pins
// its default route to the primary. Without replicas it returns the handle
// untouched, so a replica-free deployment pays nothing.
//
// Each replica shares the primary's DSN settings — credentials, database,
// timeouts, the TLS configuration tlsName selects, the utf8mb4 charset, and
// the UTC wire location, all of which reads depend on — and differs by
// address only. The returned handle carries a Write
// pin: with the resolver installed, gorm would otherwise route every plain read
// to a replica, and that silent default breaks read-your-writes everywhere (a
// session read right after login, a list right after create). Reads move only
// where a model declares PreferReplica or a call site opts in with WithReplica;
// transactions never move at all, because the resolver leaves statements inside
// one alone. See WithReplica for the full routing precedence.
func attachReplicas(db *gorm.DB, cfg config.MySQL, tlsName string) (*gorm.DB, error) {
	if len(cfg.Replicas) == 0 {
		return db, nil
	}
	dialectors := make([]gorm.Dialector, 0, len(cfg.Replicas))
	for _, endpoint := range cfg.Replicas {
		host, port, err := dbruntime.ParseReplicaEndpoint(endpoint)
		if err != nil {
			return nil, errors.Wrap(err, "mysql replicas")
		}
		replicaCfg := cfg
		replicaCfg.Host, replicaCfg.Port = host, port
		replicaCfg.Replicas = nil
		dialectors = append(dialectors, mysql.Open(buildDSN(replicaCfg, tlsName)))
	}
	return dbruntime.AttachResolver(db, dialectors)
}

// strictSQLMode is the sql_mode a strict connection sets: the modes the
// server is configured with, STRICT_TRANS_TABLES added. The driver decodes
// the %27 quotes and writes the value as it is into the SET sql_mode
// statement it runs as the connection opens, so the server evaluates the
// expression for every connection (see buildDSN).
const strictSQLMode = "CONCAT(@@sql_mode,%27,STRICT_TRANS_TABLES%27)"

// buildDSN assembles the go-sql-driver DSN. clientFoundRows=true makes UPDATE
// report matched rows instead of changed rows — the SQL-standard semantics
// every other supported dialect already uses. database.Update depends on it:
// with changed-rows semantics, saving a record without modifying anything
// reports zero affected rows and would be misread as ErrRecordNotFound.
//
// interpolateParams=true renders parameters into the statement text on the
// client — one round trip per statement over the text protocol, no
// server-side prepared statements. The framework's SQL comments carry the
// request's trace id (see the database package's comment.go), making every
// statement text request-unique, so a text-keyed statement cache — gorm's
// PrepareStmt above the driver or the server's prepared statements under it
// — would never be reused and only grow: dead client entries, dead
// per-connection server handles counted against the server-global
// max_prepared_stmt_count. Interpolation's escaping is charset-sensitive,
// which is why the connection charset is hard-coded utf8mb4 rather than
// configurable: under the unsafe multibyte charsets (big5, cp932, gb2312,
// gbk, sjis) crafted bytes can swallow the escaping backslash, and the
// driver's own refusal covers only the collation DSN parameter, not
// charset — the framework removes the knob instead of trusting a guard
// that does not exist. This is the connection character set, independent
// of any column's storage charset: the server converts between the two,
// and utf8mb4 maps Go's UTF-8 strings exactly.
//
// loc=UTC makes the driver store and read DATETIME values as UTC wall-clock
// time, which is the framework's one time base across dialects: the postgres
// DSN pins the session time zone its timestamptz values are read in to UTC,
// and the sqlite driver binds and reads every time in UTC (see that
// package's utcConn). A local loc would make the same instant a different
// stored wall clock per dialect (and per server timezone), which is what
// breaks time bucket labels, boundary comparisons, and URL time filters.
//
// sql_mode, while config.MySQL.Strict is on, adds STRICT_TRANS_TABLES to
// the modes the server is configured with and keeps the rest: without the
// strict mode the server cuts a value too long for its column short and
// warns, where the refusal is what the framework answers 400 with (see
// errCodes), and the server's other modes are the operator's to choose. Off,
// the connection runs under the server's modes alone.
//
// The timeout parameters mirror config.MySQL: timeout (dial) is on by
// default so a black-holed host fails in seconds instead of blocking until
// the OS gives up; readTimeout and writeTimeout are appended only when
// configured, because their default is deliberately off — see the field
// comments on config.MySQL.
//
// tls, appended for a configuration that turns TLS on, selects the TLS
// configuration registered with the driver under tlsName (see registerTLS);
// with tlsName empty the DSN carries no such parameter and the connection is
// plaintext.
func buildDSN(cfg config.MySQL, tlsName string) string {
	dsn := fmt.Sprintf(
		"%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=True&loc=UTC&clientFoundRows=true&interpolateParams=true",
		cfg.Username, cfg.Password, cfg.Host, cfg.Port, cfg.Database,
	)
	if cfg.Strict {
		dsn += "&sql_mode=" + strictSQLMode
	}
	if cfg.DialTimeout > 0 {
		dsn += "&timeout=" + cfg.DialTimeout.String()
	}
	if cfg.ReadTimeout > 0 {
		dsn += "&readTimeout=" + cfg.ReadTimeout.String()
	}
	if cfg.WriteTimeout > 0 {
		dsn += "&writeTimeout=" + cfg.WriteTimeout.String()
	}
	if tlsName != "" {
		dsn += "&tls=" + tlsName
	}
	return dsn
}

// tlsNamePrefix opens the names TLS configurations are registered with the
// driver under, and tlsNames counts them, each registration getting a name
// of its own (see registerTLS).
const tlsNamePrefix = "gst-"

var tlsNames atomic.Uint64

// registerTLS registers the TLS configuration cfg asks for with the driver
// and returns the name the tls parameter of a DSN selects it by; "" for a
// configuration that leaves TLS off, whose other TLS keys are not read. The
// configuration is built the way every component builds one (see
// tlsconfig.Build): the CA bundle the server's certificate must chain to,
// the client certificate when both of its files are given, one without the
// other being refused, and the verification skipped only where the
// configuration says so.
//
// The driver takes a TLS configuration of the caller's in a DSN by name
// alone, and parsing a DSN hands the endpoint a copy of the one registered,
// held to the host that endpoint dials. One registration therefore serves the
// primary and every replica of a handle, each verified by its own host name,
// and every call registers under a name of its own, so two handles never
// share a configuration.
func registerTLS(cfg config.MySQL) (string, error) {
	if !cfg.TLSEnabled {
		return "", nil
	}
	tlsConfig, err := tlsconfig.Build(cfg.CertFile, cfg.KeyFile, cfg.CAFile, cfg.InsecureSkipVerify)
	if err != nil {
		return "", errors.Wrap(err, "mysql tls")
	}
	name := fmt.Sprintf("%s%d", tlsNamePrefix, tlsNames.Add(1))
	if err = mysqldriver.RegisterTLSConfig(name, tlsConfig); err != nil {
		return "", errors.Wrap(err, "failed to register the mysql tls configuration")
	}
	return name, nil
}

// What the statements of a handle are labeled with in the metrics: the name
// the OpenTelemetry semantic conventions give MySQL, and the port a server
// listens on by default, which labels no statement.
const (
	dbSystemName = "mysql"
	defaultPort  = 3306
)

// statusCode returns the error number MySQL answered a statement with, the
// status code the statement is recorded under in the metrics, and "" for an
// error that is not the server's.
func statusCode(err error) string {
	var driverErr *mysqldriver.MySQLError
	if !errors.As(err, &driverErr) {
		return ""
	}
	return strconv.FormatUint(uint64(driverErr.Number), 10)
}

// errCodes are the errors of the constraints a client's data breaks that the
// driver's translation leaves as they are, keyed by MySQL's error number: a
// value too long for its column (1406), a check constraint the row fails
// (3819), and a column the table requires a value for left NULL (1048) or
// left out of a strict-mode insert (1364); the driver's own table holds the
// duplicated and the foreign keys.
var errCodes = map[uint16]error{
	1048: dberror.ErrNotNullViolated,
	1364: dberror.ErrNotNullViolated,
	1406: dberror.ErrValueTooLong,
	3819: gorm.ErrCheckConstraintViolated,
}

// duplicateEntry is MySQL's error number for a write colliding with a key,
// whose message closes with the key: Duplicate entry 'a' for key
// 'records.uniq_records_code'.
const (
	duplicateEntry       = 1062
	duplicateEntryKeyTag = " for key '"
)

// translate translates a driver error whose number errCodes lists to its
// sentinel, the driver's text kept as the message, and nil for any other
// error, which goes to the driver's own translation (see
// dbruntime.InstallErrorTranslation). A duplicate entry is answered as a
// dberror.DuplicatedKeyError naming the key the message closes with,
// PRIMARY for the primary key, the table a newer server writes before it
// left out; the columns of the key are for the caller to find by that name.
func translate(err error) error {
	var driverErr *mysqldriver.MySQLError
	if !errors.As(err, &driverErr) {
		return nil
	}
	if driverErr.Number == duplicateEntry {
		duplicated := new(dberror.DuplicatedKeyError)
		// The entry is the client's own value and may hold anything, the
		// tag among it, so the key is read from the end of the message.
		if at := strings.LastIndex(driverErr.Message, duplicateEntryKeyTag); at >= 0 {
			key := strings.TrimSuffix(driverErr.Message[at+len(duplicateEntryKeyTag):], "'")
			duplicated.Constraint = key[strings.LastIndex(key, ".")+1:]
		}
		return errors.Wrap(duplicated, err.Error())
	}
	sentinel, found := errCodes[driverErr.Number]
	if !found {
		return nil
	}
	return errors.Wrap(sentinel, driverErr.Message)
}
