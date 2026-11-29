package dbruntime

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/modelschema"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// prepareTable prepares the table backing one registered model in the default
// database, and reports the model whose table it could not get.
func prepareTable(db *gorm.DB, m gst.Model) error {
	// Touching the version metadata here makes a defective model.Version
	// declaration (embedded, or missing its required tag) fail at startup
	// for every registered model, instead of on its first write.
	modelschema.IsVersioned(m)

	begin := time.Now()
	typ := reflect.TypeOf(m).Elem()
	// gorm parses a model on its first use, and parsing one that holds
	// another through a has-one or a has-many writes into the held model's
	// cached schema under a lock the statements reading that schema never
	// take, so a first use beside writes of the held model can panic inside
	// gorm. Parsing every registered model here, in the handle's schema cache
	// and in modelschema's, makes those writes before the server takes its
	// first request. A model that cannot be parsed fails the start in
	// ensureTable, which resolves its columns to check the ones the framework
	// fixes.
	_ = (&gorm.Statement{DB: db}).Parse(m)
	_, _ = modelschema.Columns(typ)
	if err := ensureTable(db, m); err != nil {
		return errors.Wrapf(err, "failed to prepare table(%s)", typ.String())
	}
	zap.S().Infow("database table ready", "model", typ.String(), logfield.Duration(time.Since(begin)))
	return nil
}

// ensureTable prepares the backing table for a registered model.
//
// A model has to declare its table name; keep the rules its declaration is
// held to (see modelschema.Validate), which are the columns the framework
// fixes under their names, its columns declared by the framework's types
// where it has one for them, and the checks the packages of the program
// registered, a unique index within its tenant and URL query parameters
// named unambiguously among them; and, when it declares an ID of its own
// over its base's, declare the ID accessors that go with it (see
// model.ValidateIDAccessors). A model failing any of them is refused before
// anything touches the database, whatever the database.
//
// With database.auto_migrate enabled it runs gorm AutoMigrate and creates
// custom indexes, which suits local development and tests. With the option
// disabled (the default) it changes nothing and verifies, through the
// dialect-aware gorm Migrator, that the table exists and holds every column
// the model reads and writes, so schema changes in shared environments stay
// an explicit "gg migrate" decision instead of a startup side effect, and a
// release deployed ahead of its migration fails the start rather than its
// first write. Columns the table holds beyond the model's, and the types and
// indexes of the ones it shares, are not compared.
//
// An in-memory sqlite database, whichever way the configuration selects it (see
// SQLiteInMemory), is exempt from that check: it is created empty in every
// process and dies with it, so no earlier "gg migrate" run can have populated
// it and there is no shared schema to protect. Migrating it anyway keeps a
// configuration selecting one bootable with auto_migrate off, instead of
// failing the start on the first registered model.
func ensureTable(handler *gorm.DB, m gst.Model) error {
	tableName, err := requireTableName(m)
	if err != nil {
		return err
	}
	if err = modelschema.Validate(reflect.TypeOf(m)); err != nil {
		return err
	}
	if err = model.ValidateIDAccessors(reflect.TypeOf(m)); err != nil {
		return err
	}

	// ClickHouse schema — engine, ORDER BY, partitioning, TTL — is a
	// query-model design the framework cannot derive from a Go struct, so it
	// is never created or migrated here: the application owns it through
	// hand-written DDL, and bootstrap only verifies the table exists.
	if handler.Dialector != nil && strings.ToLower(handler.Dialector.Name()) == "clickhouse" {
		if !handler.Migrator().HasTable(tableName) {
			return errors.Newf("table %q does not exist: clickhouse tables are managed by hand-written DDL on the application side, create it before starting", tableName)
		}
		return nil
	}

	inMemory := config.App.Database.Type == config.DBSqlite && SQLiteInMemory(config.App.Sqlite)
	if config.App.Database.AutoMigrate || inMemory {
		return migrateTable(handler, m, tableName)
	}
	if !handler.Migrator().HasTable(tableName) {
		return errors.Newf("table %q does not exist: run \"gg migrate\" to apply the schema, or enable database.auto_migrate for local development", tableName)
	}
	// The table has to hold every column the model reads and writes, or the
	// first write of the model fails where the start could have. A column it
	// holds beyond them is left alone: a release that migrates before it
	// deploys, and a rollback to older code, both run on a table ahead of
	// the model. Names are compared the way MySQL compares them, whatever
	// their case.
	columns, err := modelschema.Columns(reflect.TypeOf(m))
	if err != nil {
		return err
	}
	existing, err := handler.Migrator().ColumnTypes(tableName)
	if err != nil {
		return errors.Wrapf(err, "reading the columns of table %q", tableName)
	}
	var missing []string
	for _, column := range columns {
		if !slices.ContainsFunc(existing, func(held gorm.ColumnType) bool { return strings.EqualFold(held.Name(), column.DBName) }) {
			missing = append(missing, column.DBName)
		}
	}
	if len(missing) > 0 {
		noun := "column"
		if len(missing) > 1 {
			noun = "columns"
		}
		return errors.Newf("table %q lacks the %s %s the model reads and writes: run \"gg migrate\" to apply the schema, or enable database.auto_migrate for local development", tableName, noun, strings.Join(missing, ", "))
	}
	return nil
}

// requireTableName returns the model's explicit table name and rejects the
// base default "". gorm's Tabler reads the same TableName method, so a model
// without an explicit name would flow an empty table into every statement;
// failing here turns the missing declaration into a clear startup error
// naming the model instead.
func requireTableName(m gst.Model) (string, error) {
	tableName := m.TableName()
	if len(tableName) == 0 {
		return "", errors.Newf("model %T must declare an explicit table name by overriding TableName", m)
	}
	return tableName, nil
}

// migrateTable runs gorm AutoMigrate — on a session that leaves the
// framework's indexes alone, see automigrating — and creates the custom
// indexes, once across the processes sharing the database. Replicas
// starting together all find the table missing and all issue CREATE TABLE,
// and the server refuses every one but the first: on MySQL and PostgreSQL
// the processes take turns under the startup lock, and on SQLite, which has
// none, a failure while another process created the table is retried once,
// against the table that is there now.
//
// AutoMigrate reads the table name through gorm's Tabler, which is the
// model's own TableName method. Supplying it again through Table() would make
// gorm re-parse the schema under a special table name, which renames the
// constraints of associated models.
func migrateTable(handler *gorm.DB, m gst.Model, tableName string) error {
	return serialized(context.Background(), handler, "migrate", func() error {
		migrate := func() error {
			// The index declarations are validated before the table exists, so
			// a declaration the database cannot honor fails the start with the
			// fix instead of leaving a half-prepared table behind.
			if _, err := modelschema.ParseIndexPlans(handler, m); err != nil {
				return err
			}
			if err := automigrating(handler).AutoMigrate(m); err != nil {
				return err
			}
			return ensureCustomIndexes(handler, m)
		}
		err := migrate()
		if err != nil && handler.Migrator().HasTable(tableName) {
			err = migrate()
		}
		return err
	})
}

// EnsureTables prepares the table of every model of models in the default
// database, in their order, and returns once each has its table: the start of
// the process hands it the registered models (see model.CloseRegistration)
// right after the database is opened, so everything that starts afterwards
// finds its tables.
//
// It returns the first failure the preparation met, having logged every one:
// a run that met several says so, though the first already ends the start.
//
// With no database opened, InitDatabase never called, nothing prepares a
// table: a model waiting for one fails the start, naming the key that selects
// the database, and with none waiting it returns straight away, a program
// that keeps no table needing no database.
func EnsureTables(models []gst.Model) error {
	if DB == nil {
		if len(models) > 0 {
			return errors.Newf("no database is configured, and the models keep tables (%d waiting): set database.type, or the %s environment variable, to %s, %s, %s or %s",
				len(models), config.DATABASE_TYPE, config.DBSqlite, config.DBPostgres, config.DBMySQL, config.DBClickHouse)
		}
		return nil
	}

	begin := time.Now()
	var failed error
	for _, m := range models {
		if err := prepareTable(DB, m); err != nil {
			zap.S().Errorw("failed to prepare a database table", "error", err)
			if failed == nil {
				failed = err
			}
		}
	}
	if failed != nil {
		return failed
	}
	zap.S().Infow("database initialization completed", logfield.Duration(time.Since(begin)))
	return nil
}
