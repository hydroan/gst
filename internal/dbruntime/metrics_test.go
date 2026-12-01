package dbruntime_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/dbruntime"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// The models the statements of the metrics tests run on: a shelf holding
// items, an item marked deleted rather than removed and carrying a code no
// two items share.
type (
	metricsShelf struct {
		ID    int
		Items []metricsItem `gorm:"foreignKey:ShelfID"`
	}

	metricsItem struct {
		ID        int
		ShelfID   int
		Code      string `gorm:"uniqueIndex"`
		DeletedAt gorm.DeletedAt
	}
)

// duplicatedKeyCode is what the status code function of the tests reads from
// sqlite's error for a write colliding with a key, the extended result code
// the dialect reads from the driver's error.
const duplicatedKeyCode = "2067"

// openMeasured opens a database of the test's own holding the tables of the
// models above, measured as the client of a database named after the test,
// which is what tells its statements from every other test's in the one
// registry. The error translation is installed after the metrics, the way a
// dialect installs the two, and rewrites a duplicated key to an error that
// keeps nothing of the driver's.
func openMeasured(t *testing.T) *gorm.DB {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "measured.db")), &gorm.Config{Logger: gormlogger.Discard})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	duration := metrics.NewDBClientOperationDuration("sqlite", t.Name(), "", 0, 0)
	require.NoError(t, dbruntime.InstrumentMetrics(db, duration, func(err error) string {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return duplicatedKeyCode
		}
		return ""
	}))
	require.NoError(t, dbruntime.InstallErrorTranslation(db, func(err error) error {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return errors.New("the key is taken")
		}
		return nil
	}))
	require.NoError(t, db.AutoMigrate(&metricsShelf{}, &metricsItem{}))
	return db
}

// statementsRecorded returns how many statements of the test's database the
// metric holds under each combination of table, operation, status code and
// error type, the four written with bars between them.
func statementsRecorded(t *testing.T) map[string]uint64 {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	recorded := map[string]uint64{}
	for _, family := range families {
		if family.GetName() != "db_client_operation_duration_seconds" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["db_namespace"] != t.Name() {
				continue
			}
			require.Equal(t, "sqlite", labels["db_system_name"])
			key := strings.Join([]string{
				labels["db_collection_name"], labels["db_operation_name"], labels["db_response_status_code"], labels["error_type"],
			}, "|")
			recorded[key] += series.GetHistogram().GetSampleCount()
		}
	}
	return recorded
}

// TestInstrumentMetricsRecordsEveryStatementTheHandleRuns pins what a measured
// handle records under db_client_operation_duration_seconds: one observation
// for each statement gorm sends, through each of its six operations; the
// table and the operation on a statement gorm built, the table left out of a
// join and both left out of a statement whose text was given; the code the
// database answered a failure with as its status code and its error type,
// read before the error translation rewrote the error; and the class of a
// failure the database answered no code for. A read that found no row is
// recorded as one that did not fail, a dry run is not recorded, and a chain
// run twice is recorded twice.
func TestInstrumentMetricsRecordsEveryStatementTheHandleRuns(t *testing.T) {
	db := openMeasured(t)
	before := statementsRecorded(t)
	added := func() map[string]uint64 {
		now := statementsRecorded(t)
		for key, count := range before {
			if now[key] -= count; now[key] == 0 {
				delete(now, key)
			}
		}
		return now
	}

	require.NoError(t, db.Create(&metricsShelf{ID: 1}).Error)
	require.NoError(t, db.Create(&metricsItem{ID: 1, ShelfID: 1, Code: "a"}).Error)
	require.Equal(t, map[string]uint64{"metrics_shelves|INSERT||": 1, "metrics_items|INSERT||": 1}, added())

	t.Run("a_read_that_finds_no_row_did_not_fail", func(t *testing.T) {
		require.NoError(t, db.First(&metricsItem{}, 1).Error)
		require.ErrorIs(t, db.First(&metricsItem{}, 404).Error, gorm.ErrRecordNotFound)
		require.Equal(t, uint64(2), added()["metrics_items|SELECT||"])
	})

	t.Run("an_update_and_the_rows_of_a_model_are_named_after_their_operation", func(t *testing.T) {
		require.NoError(t, db.Model(&metricsItem{ID: 1}).Update("shelf_id", 1).Error)
		rows, err := db.Model(&metricsItem{}).Rows()
		require.NoError(t, err)
		require.NoError(t, rows.Close())
		require.Equal(t, uint64(1), added()["metrics_items|UPDATE||"])
		require.Equal(t, uint64(3), added()["metrics_items|SELECT||"])
	})

	t.Run("a_chain_run_twice_is_recorded_twice", func(t *testing.T) {
		chain := db.Model(&metricsItem{}).Where("shelf_id = ?", 1)
		var count int64
		require.NoError(t, chain.Count(&count).Error)
		require.NoError(t, chain.Find(&[]metricsItem{}).Error)
		require.Equal(t, uint64(5), added()["metrics_items|SELECT||"])
	})

	t.Run("a_join_names_no_table_and_a_given_text_no_operation_either", func(t *testing.T) {
		require.NoError(t, db.Model(&metricsItem{}).Joins("JOIN metrics_shelves ON metrics_shelves.id = metrics_items.shelf_id").Find(&[]metricsItem{}).Error)
		require.Equal(t, uint64(1), added()["|SELECT||"])

		given := added()["|||"]
		var id int
		require.NoError(t, db.Raw("SELECT id FROM metrics_items").Scan(&id).Error)
		require.NoError(t, db.Exec("UPDATE metrics_items SET shelf_id = 1").Error)
		require.Equal(t, given+2, added()["|||"])
	})

	t.Run("a_preload_is_a_statement_of_its_own", func(t *testing.T) {
		shelves, items := added()["metrics_shelves|SELECT||"], added()["metrics_items|SELECT||"]
		require.NoError(t, db.Preload("Items").First(&metricsShelf{}, 1).Error)
		require.Equal(t, shelves+1, added()["metrics_shelves|SELECT||"])
		require.Equal(t, items+1, added()["metrics_items|SELECT||"])
	})

	t.Run("a_failure_carries_the_code_the_database_answered", func(t *testing.T) {
		err := db.Create(&metricsItem{ID: 2, ShelfID: 1, Code: "a"}).Error
		require.EqualError(t, err, "the key is taken", "the translation rewrote the error the metrics read")
		require.Equal(t, uint64(1), added()["metrics_items|INSERT|"+duplicatedKeyCode+"|"+duplicatedKeyCode])

		require.Error(t, db.Exec("INSERT INTO metrics_items (id, shelf_id, code) VALUES (3, 1, 'a')").Error)
		require.Equal(t, uint64(1), added()["||"+duplicatedKeyCode+"|"+duplicatedKeyCode])
	})

	t.Run("a_failure_without_a_code_is_classed", func(t *testing.T) {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, db.WithContext(canceled).First(&metricsItem{}, 1).Error, context.Canceled)
		require.Equal(t, uint64(1), added()["metrics_items|SELECT||canceled"])

		late, release := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer release()
		require.ErrorIs(t, db.WithContext(late).First(&metricsItem{}, 1).Error, context.DeadlineExceeded)
		require.Equal(t, uint64(1), added()["metrics_items|SELECT||timeout"])

		require.Error(t, db.Exec("SELEC 1").Error)
		require.Equal(t, uint64(1), added()["|||_OTHER"])
	})

	t.Run("a_delete_is_named_after_the_statement_it_sends", func(t *testing.T) {
		updates := added()["metrics_items|UPDATE||"]
		require.NoError(t, db.Delete(&metricsItem{ID: 1}).Error)
		require.Equal(t, updates+1, added()["metrics_items|UPDATE||"], "marking a row deleted is an UPDATE")

		require.NoError(t, db.Unscoped().Delete(&metricsItem{ID: 1}).Error)
		require.Equal(t, uint64(1), added()["metrics_items|DELETE||"])
	})

	t.Run("a_dry_run_is_not_recorded", func(t *testing.T) {
		recorded := added()
		require.NoError(t, db.Session(&gorm.Session{DryRun: true}).First(&metricsItem{}, 1).Error)
		require.Equal(t, recorded, added())

		// A chain that ran keeps the context its statement ran under, the
		// timing of that statement in it; a dry run of the chain is not
		// recorded from it.
		chain := db.Model(&metricsItem{}).Where("shelf_id = ?", 1)
		require.NoError(t, chain.Find(&[]metricsItem{}).Error)
		recorded = added()
		require.NoError(t, chain.Session(&gorm.Session{DryRun: true}).Find(&[]metricsItem{}).Error)
		require.Equal(t, recorded, added())
	})
}

// TestInstrumentMetricsTimesTheStatementAlone pins where the timing of a
// statement ends: right after gorm's callback that ran it, so a write is
// recorded before gorm commits the transaction it opened around it, and a
// read before what it preloads is loaded.
func TestInstrumentMetricsTimesTheStatementAlone(t *testing.T) {
	db := openMeasured(t)
	var createdBeforeCommit, readBeforePreload uint64
	require.NoError(t, db.Callback().Create().Before("gorm:save_after_associations").Register("test:after_the_insert", func(*gorm.DB) {
		createdBeforeCommit = statementsRecorded(t)["metrics_shelves|INSERT||"]
	}))
	require.NoError(t, db.Callback().Query().Before("gorm:preload").Register("test:after_the_select", func(stmt *gorm.DB) {
		if stmt.Statement.Table == "metrics_shelves" {
			readBeforePreload = statementsRecorded(t)["metrics_shelves|SELECT||"]
		}
	}))

	require.NoError(t, db.Create(&metricsShelf{ID: 1}).Error)
	require.Equal(t, uint64(1), createdBeforeCommit)

	require.NoError(t, db.Preload("Items").First(&metricsShelf{}, 1).Error)
	require.Equal(t, uint64(1), readBeforePreload)
}

// TestInstrumentMetricsGoesBeforeTheErrorTranslation pins that a handle whose
// error translation is already installed refuses the metrics: installed
// after it, they would read the error the translation left.
func TestInstrumentMetricsGoesBeforeTheErrorTranslation(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Discard})
	require.NoError(t, err)
	require.NoError(t, dbruntime.InstallErrorTranslation(db, func(error) error { return nil }))

	err = dbruntime.InstrumentMetrics(db, metrics.NewDBClientOperationDuration("sqlite", t.Name(), "", 0, 0), func(error) string { return "" })
	require.ErrorContains(t, err, "before the error translation")
}
