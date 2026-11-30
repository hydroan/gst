package database_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/datatypes"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/tenant"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestDatabase

func TestDatabaseCreate(t *testing.T) {
	defer cleanupTestData()

	// Test basic Create - single record
	require.NoError(t, database.Database[*TestUser](context.Background()).Create(u1))
	count := new(int)
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 1, *count, "should have 1 record after creating single record")

	// Verify single record was created correctly
	u := new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.NotNil(t, u)
	require.NotEmpty(t, u.ID, "id should not be empty")
	require.NotEmpty(t, u.CreatedAt, "created_at should not be empty")
	require.NotEmpty(t, u.UpdatedAt, "updated_at should not be empty")
	require.Equal(t, u1.Name, u.Name, "name should match")
	require.Equal(t, u1.Age, u.Age, "age should match")
	require.Equal(t, u1.Email, u.Email, "email should match")
	// The timestamps Create forces onto the object must round-trip exactly:
	// dbruntime.NowUTC truncates to milliseconds to match the millisecond
	// storage precision, so the value handed back by Create equals the value
	// a later read returns.
	require.True(t, u1.CreatedAt.Equal(u.CreatedAt), "created_at on the created object must equal the persisted value")
	require.True(t, u1.UpdatedAt.Equal(u.UpdatedAt), "updated_at on the created object must equal the persisted value")

	// Check the create hook result
	require.Equal(t, remarkUserCreateBefore, *u1.Remark, "u1 should have create hook result")

	// Test Create - batch create multiple records. u1 already exists and Create
	// does not overwrite, so drop it before recreating the whole batch.
	require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u1))
	u1.Remark, u2.Remark, u3.Remark = nil, nil, nil // clear remark to test hook
	require.NoError(t, database.Database[*TestUser](context.Background()).Create(ul...))
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 3, *count, "should have 3 records after batch create")

	// Check the create hook results for batch create
	require.Equal(t, remarkUserCreateBefore, *u1.Remark, "u1 should have create hook result")
	require.Equal(t, remarkUserCreateBefore, *u2.Remark, "u2 should have create hook result")
	require.Equal(t, remarkUserCreateBefore, *u3.Remark, "u3 should have create hook result")

	// Verify created data in the database
	users := make([]*TestUser, 0)
	require.NoError(t, database.Database[*TestUser](context.Background()).List(&users))
	require.Len(t, users, 3, "should have 3 records")
	var u11, u22, u33 *TestUser
	for _, u := range users {
		switch u.ID {
		case u1.ID:
			u11 = u
		case u2.ID:
			u22 = u
		case u3.ID:
			u33 = u
		}
	}
	require.NotNil(t, u11, "u1 should be found")
	require.NotNil(t, u22, "u2 should be found")
	require.NotNil(t, u33, "u3 should be found")
	require.NotEmpty(t, u11.CreatedAt, "u1 created_at should not be empty")
	require.NotEmpty(t, u22.CreatedAt, "u2 created_at should not be empty")
	require.NotEmpty(t, u33.CreatedAt, "u3 created_at should not be empty")
	require.NotEmpty(t, u11.UpdatedAt, "u1 updated_at should not be empty")
	require.NotEmpty(t, u22.UpdatedAt, "u2 updated_at should not be empty")
	require.NotEmpty(t, u33.UpdatedAt, "u3 updated_at should not be empty")
	require.NotEmpty(t, u11.ID, "u1 id should not be empty")
	require.NotEmpty(t, u22.ID, "u2 id should not be empty")
	require.NotEmpty(t, u33.ID, "u3 id should not be empty")
	require.Equal(t, u1.Name, u11.Name, "u1 name should match")
	require.Equal(t, u2.Name, u22.Name, "u2 name should match")
	require.Equal(t, u3.Name, u33.Name, "u3 name should match")
	require.Equal(t, u1.Age, u11.Age, "u1 age should match")
	require.Equal(t, u2.Age, u22.Age, "u2 age should match")
	require.Equal(t, u3.Age, u33.Age, "u3 age should match")
	require.Equal(t, u1.Email, u11.Email, "u1 email should match")
	require.Equal(t, u2.Email, u22.Email, "u2 email should match")
	require.Equal(t, u3.Email, u33.Email, "u3 email should match")
	require.Equal(t, u1.IsActive, u11.IsActive, "u1 is_active should match")
	require.Equal(t, u2.IsActive, u22.IsActive, "u2 is_active should match")
	require.Equal(t, u3.IsActive, u33.IsActive, "u3 is_active should match")

	// all created resources will generates ID automatically
	now := time.Now().Unix()
	list := []*TestUser{
		{
			Name: strconv.Itoa(int(now)),
		},
		{
			Name: strconv.Itoa(int(now + 1)),
		},
		{
			Name: strconv.Itoa(int(now + 2)),
		},
	}
	require.NoError(t, database.Database[*TestUser](context.Background()).Create(list...))
	for _, u := range list {
		require.NotEmpty(t, u.ID, "id should not be empty")
	}

	// Test Create with empty resources - should not return error
	require.NoError(t, database.Database[*TestUser](context.Background()).Create(nil))
	require.NoError(t, database.Database[*TestUser](context.Background()).Create([]*TestUser{nil, nil, nil}...))
	nilFilterUser := &TestUser{Name: "nil-filter", ID: "nil-filter-id"}
	require.NoError(t, database.Database[*TestUser](context.Background()).Create([]*TestUser{nil, nilFilterUser, nil}...))

	t.Run("duplicated unique key is rejected", func(t *testing.T) {
		first := &TestUniqueItem{
			UniqueCode: "same-code",
			Name:       "first",
		}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Create(first))
		require.NotEmpty(t, first.ID)
		require.Equal(t, first.ID, first.CreateAfterID)

		second := &TestUniqueItem{
			UniqueCode: "same-code",
			Name:       "second",
		}
		err := database.Database[*TestUniqueItem](context.Background()).Create(second)
		require.ErrorIs(t, err, database.ErrDuplicatedKey, "create must reject a unique key collision instead of overwriting")
		requireRuntimeStack(t, err)

		items := make([]*TestUniqueItem, 0)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).List(&items))
		require.Len(t, items, 1)
		require.Equal(t, first.ID, items[0].ID)
		require.Equal(t, "first", items[0].Name, "the existing row must stay untouched")
	})

	// A unique index the model declares holds the live rows alone: a
	// soft-deleted record keeps its value away from no new record, two live
	// ones still collide, and the deleted ones share the value.
	t.Run("a value a soft-deleted record held is free for a new one", func(t *testing.T) {
		ctx := context.Background()
		gone := &TestAccount{Code: "freed-code", Name: "gone"}
		fresh := &TestAccount{Code: "freed-code", Name: "fresh"}
		again := &TestAccount{Code: "freed-code", Name: "again"}
		t.Cleanup(func() {
			_ = database.Database[*TestAccount](ctx).WithPurge().WithAllowMissing().Delete(gone, fresh, again)
		})
		require.NoError(t, database.Database[*TestAccount](ctx).Create(gone))
		require.NoError(t, database.Database[*TestAccount](ctx).Delete(gone))

		require.NoError(t, database.Database[*TestAccount](ctx).Create(fresh))
		err := database.Database[*TestAccount](ctx).Create(&TestAccount{Code: "freed-code", Name: "a second live one"})
		require.ErrorIs(t, err, database.ErrDuplicatedKey, "the live records are still unique among themselves")

		require.NoError(t, database.Database[*TestAccount](ctx).Delete(fresh))
		require.NoError(t, database.Database[*TestAccount](ctx).Create(again))

		live := make([]*TestAccount, 0)
		require.NoError(t, database.Database[*TestAccount](ctx).WithQuery(&TestAccount{Code: "freed-code"}).List(&live))
		require.Len(t, live, 1)
		require.Equal(t, again.ID, live[0].ID)
		all := make([]*TestAccount, 0)
		require.NoError(t, database.Database[*TestAccount](ctx).WithDeleted().WithQuery(&TestAccount{Code: "freed-code"}).List(&all))
		require.Len(t, all, 3, "the two deleted records keep the value beside the live one")
	})

	t.Run("duplicated key rolls back the whole batch", func(t *testing.T) {
		seed := &TestUniqueItem{UniqueCode: "batch-code", Name: "existing"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Create(seed))

		batch := []*TestUniqueItem{
			{UniqueCode: "batch-new", Name: "new"},
			{UniqueCode: "batch-code", Name: "dup"},
		}
		// Batch size 1 splits the two rows into separate INSERT statements, so
		// the rollback must come from the write transaction, not from
		// single-statement atomicity.
		err := database.Database[*TestUniqueItem](context.Background()).WithBatchSize(1).Create(batch...)
		require.ErrorIs(t, err, database.ErrDuplicatedKey)

		rolledBack := make([]*TestUniqueItem, 0)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithQuery(&TestUniqueItem{UniqueCode: "batch-new"}).List(&rolledBack))
		require.Empty(t, rolledBack, "the row inserted before the collision must roll back")

		seeded := make([]*TestUniqueItem, 0)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithQuery(&TestUniqueItem{UniqueCode: "batch-code"}).List(&seeded))
		require.Len(t, seeded, 1)
		require.Equal(t, seed.ID, seeded[0].ID)
		require.Equal(t, "existing", seeded[0].Name, "the existing row must stay untouched")
	})

	t.Run("caller supplied timestamps are overridden", func(t *testing.T) {
		past := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		item := &TestPlainItem{Code: "ts-code", Name: "ts"}
		item.SetCreatedAt(past)
		item.SetUpdatedAt(past)
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Create(item))
		require.True(t, item.CreatedAt.After(past), "created_at must be forced to now, not the caller value")
		require.True(t, item.UpdatedAt.After(past), "updated_at must be forced to now, not the caller value")
	})

	t.Run("auto increment ids are assigned and backfilled", func(t *testing.T) {
		items := []*TestAutoItem{
			{Code: "create-a1", Name: "first"},
			{Code: "create-a2", Name: "second"},
		}
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).Create(items...))
		require.NotZero(t, items[0].ID, "auto increment id should be backfilled after create")
		require.NotZero(t, items[1].ID, "auto increment id should be backfilled after create")
		require.NotEqual(t, items[0].ID, items[1].ID, "each row should get its own id")
		require.NotEmpty(t, items[0].GetID(), "GetID should expose the assigned id")

		single := &TestAutoItem{Code: "create-a3", Name: "third"}
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).Create(single))
		require.Greater(t, single.ID, items[1].ID, "later insert should get a larger id")
	})
}

func TestDatabaseDelete(t *testing.T) {
	defer cleanupTestData()
	setupTestData(t)

	// Test basic Delete - single record (TestUser purges, so this is a hard
	// delete)
	count := new(int)
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 3, *count, "should have 3 records initially")

	require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u1))
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 2, *count, "should have 2 records after delete")

	// Verify deleted record is not visible in List
	users := make([]*TestUser, 0)
	require.NoError(t, database.Database[*TestUser](context.Background()).List(&users))
	require.Len(t, users, 2, "should have 2 records in List after delete")
	var foundU1 bool
	for _, u := range users {
		if u.ID == u1.ID {
			foundU1 = true
		}
	}
	require.False(t, foundU1, "u1 should not be found in List after delete")

	// Verify deleted record is not accessible via Get
	u := new(TestUser)
	require.ErrorIs(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID), database.ErrRecordNotFound)

	// Test Delete - batch delete multiple records
	require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u2, u3))
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 0, *count, "should have 0 records after batch delete")

	// Verify all records are deleted
	users = make([]*TestUser, 0)
	require.NoError(t, database.Database[*TestUser](context.Background()).List(&users))
	require.Empty(t, users, "should have 0 records in List after all deleted")

	// Recreate data for next test
	setupTestData(t)
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 3, *count, "should have 3 records after recreate")

	// Test Delete - batch delete with slice
	require.NoError(t, database.Database[*TestUser](context.Background()).Delete(ul...))
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 0, *count, "should have 0 records after batch delete with slice")

	// Test Delete with empty resources - should not return error
	require.NoError(t, database.Database[*TestUser](context.Background()).Delete(nil))
	require.NoError(t, database.Database[*TestUser](context.Background()).Delete([]*TestUser{nil, nil, nil}...))
	// nil entries are skipped; the one record named is gone by now.
	require.ErrorIs(t, database.Database[*TestUser](context.Background()).Delete([]*TestUser{nil, u1, nil}...), database.ErrRecordNotFound)

	t.Run("auto increment model rows are deleted by id", func(t *testing.T) {
		items := []*TestAutoItem{
			{Code: "delete-a1"},
			{Code: "delete-a2"},
		}
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).Create(items...))
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).Delete(items[0]))

		remained := make([]*TestAutoItem, 0)
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).List(&remained))
		require.Len(t, remained, 1)
		require.Equal(t, items[1].ID, remained[0].ID)
	})

	t.Run("soft delete stamps deleted_at in UTC", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_soft_delete_items").Error
		}()

		item := &TestSoftDeleteItem{Code: "soft-utc-code", Name: "alive"}
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).Create(item))
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).Delete(item))

		// The deleted_at stamp is generated through NowFunc (dbruntime.NowUTC):
		// the persisted instant must sit near the current UTC time; a NowFunc
		// regressed to a shifted time base would drift by the server timezone
		// offset here.
		buried := new(TestSoftDeleteItem)
		require.NoError(t, database.DB().Unscoped().Where("id = ?", item.ID).First(buried).Error)
		require.True(t, buried.DeletedAt.Valid, "soft delete should persist deleted_at")
		require.WithinDuration(t, time.Now().UTC(), buried.DeletedAt.Time, time.Minute, "deleted_at stamped by soft delete should be the current instant")
	})

	t.Run("a record that is gone fails with ErrRecordNotFound", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u1))
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).Delete(u1), database.ErrRecordNotFound)
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).WithPurge().Delete(u1), database.ErrRecordNotFound)
	})

	t.Run("a batch naming a missing record deletes nothing", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u1))
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).Delete(u2, u1, u3), database.ErrRecordNotFound)
		count := new(int)
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Equal(t, 2, *count, "the records that exist stay: the batch is all or nothing")
	})

	t.Run("WithAllowMissing deletes the records that exist", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u1))
		require.NoError(t, database.Database[*TestUser](context.Background()).WithAllowMissing().Delete(u1))
		require.NoError(t, database.Database[*TestUser](context.Background()).WithAllowMissing().Delete(u2, u1, u3))
		count := new(int)
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Zero(t, *count)
	})

	t.Run("a repeated record counts once", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		require.NoError(t, database.Database[*TestUser](context.Background()).Delete(u1, u1))
		count := new(int)
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Equal(t, 2, *count)
	})

	t.Run("a soft-deleted record is gone", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_soft_delete_items").Error
		}()

		item := &TestSoftDeleteItem{Code: "soft-twice", Name: "alive"}
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).Create(item))
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).Delete(item))
		require.ErrorIs(t, database.Database[*TestSoftDeleteItem](context.Background()).Delete(item), database.ErrRecordNotFound)
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).WithAllowMissing().Delete(item))
	})

	t.Run("a delete by conditions removes what matches and matches none without error", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		require.NoError(t, database.Database[*TestUser](context.Background()).WithQuery(&TestUser{Name: u1.Name}).Delete())
		require.NoError(t, database.Database[*TestUser](context.Background()).WithQuery(&TestUser{Name: u1.Name}).Delete(),
			"matching no row is not a missing record: the conditions name no record")
		require.NoError(t, database.Database[*TestUser](context.Background()).WithQuery(&TestUser{Name: u2.Name}).Delete(nil),
			"a nil record is no record: the conditions still name the rows")
		count := new(int)
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Equal(t, 1, *count)
		require.Error(t, database.Database[*TestUser](context.Background()).Delete(&TestUser{}),
			"the zero model without conditions names no row and is refused")
	})

	t.Run("a delete by conditions reaches the model's table only", func(t *testing.T) {
		// The table comes from the model type alone, and a condition can only
		// name the model's own columns: one built from another model's column
		// reference fails the chain before any statement is rendered.
		stmts := make([]gst.SQLStatement, 0)
		require.NoError(t, database.Database[*TestUser](context.Background()).
			WithDryRun(&stmts).WithQuery(&TestUser{Name: "anyone"}).Delete())
		require.Len(t, stmts, 1)
		require.Contains(t, stmts[0].RenderedSQL, "DELETE FROM "+quoteIdent("test_users")+" WHERE ")
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).
			WithQuery(nil, gst.QueryOptions{Filters: []gst.Filter{TestAggregateRecordCols.Category.Eq("alpha")}}).Delete(),
			database.ErrColumnTable)
	})

	t.Run("AllowEmpty deletes every row of the model's table", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		// Without AllowEmpty the empty query keeps its safety condition and
		// the delete reaches nothing.
		require.NoError(t, database.Database[*TestUser](context.Background()).WithQuery(nil).Delete())
		count := new(int)
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Equal(t, 3, *count)

		stmts := make([]gst.SQLStatement, 0)
		require.NoError(t, database.Database[*TestUser](context.Background()).
			WithDryRun(&stmts).WithQuery(nil, gst.QueryOptions{AllowEmpty: true}).Delete())
		require.Len(t, stmts, 1)
		// MySQL renders a trailing space where the WHERE clause would start.
		require.True(t, strings.HasSuffix(strings.TrimRight(stmts[0].RenderedSQL, " "), "DELETE FROM "+quoteIdent("test_users")), stmts[0].RenderedSQL)

		require.NoError(t, database.Database[*TestUser](context.Background()).WithQuery(nil, gst.QueryOptions{AllowEmpty: true}).Delete())
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Zero(t, *count)

		// Records do not combine with the whole table either.
		setupTestData(t)
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).WithQuery(&TestUser{}, gst.QueryOptions{AllowEmpty: true}).Delete(u1),
			database.ErrConditionsWithRecords)
	})

	t.Run("AllowEmpty soft deletes a soft-deleting model's table within the caller's tenant", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_tenant_soft_delete_items").Error
		}()

		ctxA := tenant.NewContext(context.Background(), "tenant-a")
		ctxB := tenant.NewContext(context.Background(), "tenant-b")
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).Create(&TestTenantSoftDeleteItem{Name: "mine"}, &TestTenantSoftDeleteItem{Name: "mine too"}))
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxB).Create(&TestTenantSoftDeleteItem{Name: "theirs"}))

		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).WithQuery(nil, gst.QueryOptions{AllowEmpty: true}).Delete())

		rows := make([]*TestTenantSoftDeleteItem, 0)
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).List(&rows))
		require.Empty(t, rows, "every row of the tenant is gone")
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).WithDeleted().List(&rows))
		require.Len(t, rows, 2, "soft deleted, not purged")
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxB).List(&rows))
		require.Len(t, rows, 1, "the other tenant's row is untouched")
	})

	t.Run("conditions and records do not combine", func(t *testing.T) {
		defer cleanupTestData()
		setupTestData(t)
		// A mix leaves it unclear which rows are meant: a named record the
		// conditions do not match would be skipped in silence or reported as
		// missing, so the mix is refused outright.
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).WithQuery(&TestUser{Name: u1.Name}).Delete(u2),
			database.ErrConditionsWithRecords)
		count := new(int)
		require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
		require.Equal(t, 3, *count, "nothing is deleted")
	})

	t.Run("a delete by conditions on a model with delete hooks fails before any statement", func(t *testing.T) {
		ctx := context.Background()
		require.NoError(t, database.DB().AutoMigrate(&TestHookedSample{}))
		t.Cleanup(func() {
			require.NoError(t, database.DB().Migrator().DropTable(&TestHookedSample{}))
		})
		named := &TestHookedSample{Value: "x"}
		require.NoError(t, database.Database[*TestHookedSample](ctx).Create(named, &TestHookedSample{Value: "x"}))

		// The probe counts the statements that reach the sample table: a
		// refusal that read the rows before deciding would show up here.
		var statements atomic.Int64
		probe := func(tx *gorm.DB) {
			if tx.Statement.Table == "test_hooked_samples" {
				statements.Add(1)
			}
		}
		require.NoError(t, database.DB().Callback().Query().Before("gorm:query").Register("gst:test:hooked_sample_query", probe))
		require.NoError(t, database.DB().Callback().Delete().Before("gorm:delete").Register("gst:test:hooked_sample_delete", probe))
		t.Cleanup(func() {
			require.NoError(t, database.DB().Callback().Query().Remove("gst:test:hooked_sample_query"))
			require.NoError(t, database.DB().Callback().Delete().Remove("gst:test:hooked_sample_delete"))
		})

		// The hooks run once per record a delete names, and conditions name
		// none, so the call fails whatever the conditions match, a dry run
		// included.
		hookedSampleSeen.Store(-1)
		require.ErrorIs(t, database.Database[*TestHookedSample](ctx).WithQuery(&TestHookedSample{Value: "x"}).Delete(),
			database.ErrConditionsWithDeleteHooks)
		require.ErrorIs(t, database.Database[*TestHookedSample](ctx).WithQuery(nil, gst.QueryOptions{AllowEmpty: true}).Delete(),
			database.ErrConditionsWithDeleteHooks)
		stmts := make([]gst.SQLStatement, 0)
		require.ErrorIs(t, database.Database[*TestHookedSample](ctx).WithDryRun(&stmts).WithQuery(&TestHookedSample{Value: "x"}).Delete(),
			database.ErrConditionsWithDeleteHooks)
		require.Empty(t, stmts)
		require.Zero(t, statements.Load(), "the refusal reads no row and deletes none")
		require.EqualValues(t, -1, hookedSampleSeen.Load(), "no hook runs")

		// The two ways through: the records themselves, which the hooks see,
		// or WithoutHook, which declares the hooks skipped.
		require.NoError(t, database.Database[*TestHookedSample](ctx).Delete(named))
		require.NotEqualValues(t, -1, hookedSampleSeen.Load(), "the hook runs for the record named")
		require.NoError(t, database.Database[*TestHookedSample](ctx).WithQuery(&TestHookedSample{Value: "x"}).WithoutHook().Delete())
		require.EqualValues(t, 2, statements.Load(), "each delete is one statement, read nothing before")
		remaining := new(int)
		require.NoError(t, database.Database[*TestHookedSample](ctx).Count(remaining))
		require.Zero(t, *remaining)
	})
}

func TestDatabaseUpdate(t *testing.T) {
	defer cleanupTestData()
	setupTestData(t)

	// Test basic Update - single record
	u := new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.NotNil(t, u)
	require.NotEmpty(t, u.CreatedAt)
	require.NotEmpty(t, u.UpdatedAt)
	require.NotEmpty(t, u.ID)
	require.Equal(t, u1.Name, u.Name)
	require.Equal(t, u1.Age, u.Age)
	require.Equal(t, u1.Email, u.Email)

	// Update single record
	u.Name = "user1_updated"
	u.Age = 25
	u.Email = "user1_updated@example.com"
	require.NoError(t, database.Database[*TestUser](context.Background()).Update(u))
	u = new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.NotNil(t, u)
	require.NotEmpty(t, u.CreatedAt)
	require.NotEmpty(t, u.UpdatedAt)
	require.NotEmpty(t, u.ID)
	require.Equal(t, "user1_updated", u.Name, "name should be updated")
	require.Equal(t, 25, u.Age, "age should be updated")
	require.Equal(t, "user1_updated@example.com", u.Email, "email should be updated")

	// Test Update - batch update multiple records
	u1.Name = "user1_batch"
	u2.Name = "user2_batch"
	u3.Name = "user3_batch"
	u1.Remark, u2.Remark, u3.Remark = nil, nil, nil // clear remark to test hook
	require.NoError(t, database.Database[*TestUser](context.Background()).Update(ul...))
	count := new(int)
	require.NoError(t, database.Database[*TestUser](context.Background()).Count(count))
	require.Equal(t, 3, *count, "should have 3 records after batch update")

	// Check the update hook result
	require.Equal(t, remarkUserUpdateBefore, *u1.Remark, "u1 should have update hook result")
	require.Equal(t, remarkUserUpdateBefore, *u2.Remark, "u2 should have update hook result")
	require.Equal(t, remarkUserUpdateBefore, *u3.Remark, "u3 should have update hook result")

	// Verify updated data in the database
	users := make([]*TestUser, 0)
	require.NoError(t, database.Database[*TestUser](context.Background()).List(&users))
	require.Len(t, users, 3, "should have 3 records")
	var u11, u22, u33 *TestUser
	for _, u := range users {
		switch u.ID {
		case u1.ID:
			u11 = u
		case u2.ID:
			u22 = u
		case u3.ID:
			u33 = u
		}
	}
	require.NotNil(t, u11, "u1 should be found")
	require.NotNil(t, u22, "u2 should be found")
	require.NotNil(t, u33, "u3 should be found")
	require.NotEmpty(t, u11.CreatedAt, "created_at should not be empty")
	require.NotEmpty(t, u22.CreatedAt, "created_at should not be empty")
	require.NotEmpty(t, u33.CreatedAt, "created_at should not be empty")
	require.NotEmpty(t, u11.UpdatedAt, "updated_at should not be empty")
	require.NotEmpty(t, u22.UpdatedAt, "updated_at should not be empty")
	require.NotEmpty(t, u33.UpdatedAt, "updated_at should not be empty")
	require.NotEmpty(t, u11.ID, "id should not be empty")
	require.NotEmpty(t, u22.ID, "id should not be empty")
	require.NotEmpty(t, u33.ID, "id should not be empty")
	require.Equal(t, u1.Name, u11.Name, "u1 name should match")
	require.Equal(t, u2.Name, u22.Name, "u2 name should match")
	require.Equal(t, u3.Name, u33.Name, "u3 name should match")
	require.Equal(t, u1.Age, u11.Age, "u1 age should match")
	require.Equal(t, u2.Age, u22.Age, "u2 age should match")
	require.Equal(t, u3.Age, u33.Age, "u3 age should match")
	require.Equal(t, u1.Email, u11.Email, "u1 email should match")
	require.Equal(t, u2.Email, u22.Email, "u2 email should match")
	require.Equal(t, u3.Email, u33.Email, "u3 email should match")
	require.Equal(t, u1.IsActive, u11.IsActive, "u1 is_active should match")
	require.Equal(t, u2.IsActive, u22.IsActive, "u2 is_active should match")
	require.Equal(t, u3.IsActive, u33.IsActive, "u3 is_active should match")

	// Update is a pure UPDATE: records without an ID are rejected before any
	// database work instead of being inserted.
	now := time.Now().Unix()
	list := []*TestUser{
		{
			Name: strconv.Itoa(int(now)),
		},
	}
	require.ErrorIs(t, database.Database[*TestUser](context.Background()).Update(list...), database.ErrIDRequired)

	// Test Update with empty resources - should not return error
	require.NoError(t, database.Database[*TestUser](context.Background()).Update(nil))
	require.NoError(t, database.Database[*TestUser](context.Background()).Update([]*TestUser{nil, nil, nil}...))
	require.NoError(t, database.Database[*TestUser](context.Background()).Update([]*TestUser{nil, u1, nil}...))

	t.Run("updated_at is refreshed in UTC and round-trips exactly", func(t *testing.T) {
		fresh := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(fresh, u1.ID))
		before := fresh.UpdatedAt
		fresh.Name = "utc-refresh"
		// NowFunc truncates to milliseconds, so an update landing in the same
		// millisecond as the previous write would not move updated_at at all;
		// step past that millisecond first.
		time.Sleep(2 * time.Millisecond)
		require.NoError(t, database.Database[*TestUser](context.Background()).Update(fresh))
		// GORM refreshes updated_at through NowFunc; it must carry UTC so the
		// in-memory value serializes with the same timestamp base Create
		// forces.
		require.Equal(t, time.UTC, fresh.UpdatedAt.Location(), "updated_at refreshed by Update should be UTC")
		require.True(t, fresh.UpdatedAt.After(before), "updated_at should move forward after Update")
		// NowFunc truncates to milliseconds to match the storage precision, so
		// the refreshed in-memory value equals what a later read returns.
		reloaded := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(reloaded, u1.ID))
		require.True(t, fresh.UpdatedAt.Equal(reloaded.UpdatedAt), "updated_at on the updated object must equal the persisted value")
	})

	t.Run("missing record fails with not found", func(t *testing.T) {
		ghost := &TestUser{Name: "ghost", ID: "missing-id"}
		require.ErrorIs(t, database.Database[*TestUser](context.Background()).Update(ghost), database.ErrRecordNotFound)
	})

	t.Run("batch update rolls back when one record is missing", func(t *testing.T) {
		fresh := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(fresh, u1.ID))
		fresh.Name = "batch-rollback"
		ghost := &TestUser{Name: "ghost", ID: "missing-id"}

		err := database.Database[*TestUser](context.Background()).Update(fresh, ghost)
		require.ErrorIs(t, err, database.ErrRecordNotFound)

		reloaded := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(reloaded, u1.ID))
		require.NotEqual(t, "batch-rollback", reloaded.Name, "the row updated before the missing record must roll back")
	})

	t.Run("without hook batch update still rolls back", func(t *testing.T) {
		fresh := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(fresh, u1.ID))
		fresh.Name = "nohook-rollback"
		ghost := &TestUser{Name: "ghost", ID: "missing-id"}

		err := database.Database[*TestUser](context.Background()).WithoutHook().Update(fresh, ghost)
		require.ErrorIs(t, err, database.ErrRecordNotFound)

		reloaded := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(reloaded, u1.ID))
		require.NotEqual(t, "nohook-rollback", reloaded.Name, "WithoutHook writes must keep the transaction boundary")
	})

	t.Run("unchanged values still count as matched", func(t *testing.T) {
		item := &TestPlainItem{Code: "unchanged-code", Name: "unchanged"}
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Create(item))

		// Saving without modifying anything must succeed: matched-rows
		// semantics (clientFoundRows on MySQL) keep this from being misread
		// as a missing record.
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Update(item))
	})

	t.Run("unique key collision fails with duplicated key", func(t *testing.T) {
		first := &TestUniqueItem{UniqueCode: "update-code-a", Name: "first"}
		second := &TestUniqueItem{UniqueCode: "update-code-b", Name: "second"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Create(first, second))

		second.UniqueCode = "update-code-a"
		err := database.Database[*TestUniqueItem](context.Background()).Update(second)
		require.ErrorIs(t, err, database.ErrDuplicatedKey)
		requireRuntimeStack(t, err)
	})

	t.Run("creation audit columns cannot be forged", func(t *testing.T) {
		item := &TestPlainItem{Code: "audit-code", Name: "before"}
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Create(item))

		persisted := new(TestPlainItem)
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Get(persisted, item.ID))
		originalCreatedAt := persisted.CreatedAt

		persisted.Name = "after"
		persisted.SetCreatedAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
		persisted.SetCreatedBy("forged-user")
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Update(persisted))

		reloaded := new(TestPlainItem)
		require.NoError(t, database.Database[*TestPlainItem](context.Background()).Get(reloaded, item.ID))
		require.Equal(t, "after", reloaded.Name)
		require.WithinDuration(t, originalCreatedAt, reloaded.CreatedAt, time.Second, "created_at must not be updatable")
		require.Empty(t, reloaded.CreatedBy, "created_by must not be updatable")
		require.True(t, reloaded.UpdatedAt.After(time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)), "updated_at must be refreshed by the framework")
	})

	t.Run("soft deleted record cannot be updated or resurrected", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_soft_delete_items").Error
		}()

		item := &TestSoftDeleteItem{Code: "soft-code", Name: "alive"}
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).Create(item))
		require.NoError(t, database.Database[*TestSoftDeleteItem](context.Background()).Delete(item))

		item.Name = "resurrected"
		require.ErrorIs(t, database.Database[*TestSoftDeleteItem](context.Background()).Update(item), database.ErrRecordNotFound,
			"a soft-deleted row is not a live row for Update")
	})

	t.Run("auto increment model keeps its id on update", func(t *testing.T) {
		item := &TestAutoItem{Code: "update-a1", Name: "before"}
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).Create(item))
		created := item.ID
		require.NotZero(t, created)

		item.Name = "after"
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).Update(item))
		require.Equal(t, created, item.ID, "update should not change the id")

		items := make([]*TestAutoItem, 0)
		require.NoError(t, database.Database[*TestAutoItem](context.Background()).List(&items))
		require.Len(t, items, 1, "update should not insert a new row")
		require.Equal(t, "after", items[0].Name)
	})
}

// TestWritesStampTheCallerTheContextCarries pins who the audit columns name:
// the id of the user the context carries, written by the database layer on
// every write path whatever the objects hold, and left as the objects hold
// it when the context carries no caller, as a job's does.
func TestWritesStampTheCallerTheContextCarries(t *testing.T) {
	defer cleanupTestData()
	stored := func(t *testing.T, id string) *TestUser {
		t.Helper()
		u := new(TestUser)
		require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, id))
		return u
	}

	t.Run("Create names the caller as creator and updater", func(t *testing.T) {
		u := &TestUser{Name: "stamped-create", Email: "stamped-create@example.com"}
		u.SetCreatedBy("forged")
		require.NoError(t, database.Database[*TestUser](asCaller("u-1")).Create(u))
		require.Equal(t, "u-1", u.CreatedBy)
		require.Equal(t, "u-1", u.UpdatedBy)
		require.Equal(t, "u-1", stored(t, u.ID).CreatedBy)
		require.Equal(t, "u-1", stored(t, u.ID).UpdatedBy)
	})
	t.Run("Update names the caller as updater and keeps the creator", func(t *testing.T) {
		u := &TestUser{Name: "stamped-update", Email: "stamped-update@example.com"}
		require.NoError(t, database.Database[*TestUser](asCaller("u-1")).Create(u))
		u.Name = "stamped-update-2"
		u.SetUpdatedBy("forged")
		require.NoError(t, database.Database[*TestUser](asCaller("u-2")).Update(u))
		require.Equal(t, "u-2", u.UpdatedBy)
		require.Equal(t, "u-1", stored(t, u.ID).CreatedBy)
		require.Equal(t, "u-2", stored(t, u.ID).UpdatedBy)

		u.Name = "stamped-update-3"
		require.NoError(t, database.Database[*TestUser](asCaller("u-3")).WithSelect(colName).Update(u))
		require.Equal(t, "u-3", stored(t, u.ID).UpdatedBy, "a narrowed update still writes the updater")
	})
	t.Run("UpdateByID names the caller as updater", func(t *testing.T) {
		u := &TestUser{Name: "stamped-by-id", Email: "stamped-by-id@example.com"}
		require.NoError(t, database.Database[*TestUser](asCaller("u-1")).Create(u))
		require.NoError(t, database.Database[*TestUser](asCaller("u-2")).UpdateByID(u.ID, colName.Set("stamped-by-id-2")))
		require.Equal(t, "u-1", stored(t, u.ID).CreatedBy)
		require.Equal(t, "u-2", stored(t, u.ID).UpdatedBy)
	})
	t.Run("Upsert names the caller on insert and refreshes only the updater on conflict", func(t *testing.T) {
		item := &TestUniqueItem{UniqueCode: "stamped-upsert", Name: "first"}
		require.NoError(t, database.Database[*TestUniqueItem](asCaller("u-1")).Upsert(item))
		item.Name = "second"
		require.NoError(t, database.Database[*TestUniqueItem](asCaller("u-2")).Upsert(item))
		got := new(TestUniqueItem)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "second", got.Name)
		require.Equal(t, "u-1", got.CreatedBy, "a conflict update keeps the creator")
		require.Equal(t, "u-2", got.UpdatedBy)
	})
	t.Run("a write without a caller keeps what the objects hold", func(t *testing.T) {
		u := &TestUser{Name: "stamped-job", Email: "stamped-job@example.com"}
		u.SetCreatedBy("job")
		u.SetUpdatedBy("job")
		require.NoError(t, database.Database[*TestUser](context.Background()).Create(u))
		u.SetUpdatedBy("job-2")
		require.NoError(t, database.Database[*TestUser](context.Background()).Update(u))
		require.Equal(t, "job", stored(t, u.ID).CreatedBy)
		require.Equal(t, "job-2", stored(t, u.ID).UpdatedBy)
	})
}

func TestDatabaseUpsert(t *testing.T) {
	defer cleanupTestData()

	t.Run("inserts new records", func(t *testing.T) {
		items := []*TestUniqueItem{
			{UniqueCode: "upsert-a", Name: "a"},
			{UniqueCode: "upsert-b", Name: "b"},
		}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(items...))
		require.NotEmpty(t, items[0].ID)
		require.NotEmpty(t, items[1].ID)

		persisted := make([]*TestUniqueItem, 0)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).List(&persisted))
		require.Len(t, persisted, 2)

		// Upsert forces timestamps exactly like Create: the in-memory values
		// must equal the persisted ones (dbruntime.NowUTC, millisecond base).
		got := new(TestUniqueItem)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Get(got, items[0].ID))
		require.True(t, items[0].CreatedAt.Equal(got.CreatedAt), "created_at on the upserted object must equal the persisted value")
		require.True(t, items[0].UpdatedAt.Equal(got.UpdatedAt), "updated_at on the upserted object must equal the persisted value")
	})

	t.Run("builds SQL without executing under WithDryRun", func(t *testing.T) {
		stmts := make([]gst.SQLStatement, 0)
		item := &TestUniqueItem{UniqueCode: "upsert-dry", Name: "dry"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithDryRun(&stmts).Upsert(item))
		require.Len(t, stmts, 1)
		require.Contains(t, stmts[0].RenderedSQL, "upsert-dry")
		require.Empty(t, item.ID, "dry run must not fill ids")
		require.True(t, item.CreatedAt.IsZero(), "dry run must not fill created_at")

		items := make([]*TestUniqueItem, 0)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithQuery(&TestUniqueItem{UniqueCode: "upsert-dry"}).List(&items))
		require.Empty(t, items, "dry run must not persist rows")

		// The statement names the caller the context carries as creator and
		// updater, and the object keeps what it holds.
		stmts = stmts[:0]
		audited := &TestUniqueItem{UniqueCode: "upsert-dry-audited", Name: "dry"}
		require.NoError(t, database.Database[*TestUniqueItem](asCaller(dryRunCaller)).WithDryRun(&stmts).Upsert(audited))
		require.Len(t, stmts, 1)
		require.Contains(t, stmts[0].RenderedSQL, dryRunCaller)
		require.Empty(t, audited.CreatedBy, "dry run must not fill created_by")
		require.Empty(t, audited.UpdatedBy, "dry run must not fill updated_by")
	})

	t.Run("WithSelect narrows the merged columns", func(t *testing.T) {
		first := &TestUniqueItem{UniqueCode: "upsert-select", Name: "before"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(first))
		require.NotEmpty(t, first.ID)

		// A primary-key collision merges on every dialect; WithSelect must
		// keep the update set to the named columns, so the unique code the
		// caller left different survives untouched.
		update := &TestUniqueItem{UniqueCode: "ignored-code", Name: "after", ID: first.ID}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithSelect(colUniqueItemName).Upsert(update))

		got := new(TestUniqueItem)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Get(got, first.ID))
		require.Equal(t, "after", got.Name)
		require.Equal(t, "upsert-select", got.UniqueCode, "columns outside WithSelect must not be written")
	})

	t.Run("refuses to merge into another tenant's row", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_tenant_soft_delete_items").Error
		}()
		ctxA := tenant.NewContext(context.Background(), "tenant-a")
		ctxB := tenant.NewContext(context.Background(), "tenant-b")

		// Tenant b holds the row; a caller acting in tenant a names the same
		// id. An Upsert that merged would rewrite b's row and answer success,
		// where an Update of the same id answers that the row is not there.
		theirs := &TestTenantSoftDeleteItem{Name: "theirs"}
		theirs.ID = "shared-id"
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxB).Create(theirs))

		mine := &TestTenantSoftDeleteItem{Name: "written-by-a"}
		mine.ID = "shared-id"
		require.ErrorIs(t, database.Database[*TestTenantSoftDeleteItem](ctxA).Upsert(mine), database.ErrDuplicatedKey,
			"the key is held by another tenant's row")

		got := new(TestTenantSoftDeleteItem)
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxB).Get(got, "shared-id"))
		require.Equal(t, "theirs", got.Name, "the other tenant's row is untouched")
		require.Equal(t, "tenant-b", got.GetTenantID())

		// The same key under the row's own tenant merges as before.
		ours := &TestTenantSoftDeleteItem{Name: "theirs updated"}
		ours.ID = "shared-id"
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxB).Upsert(ours))
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxB).Get(got, "shared-id"))
		require.Equal(t, "theirs updated", got.Name)
	})

	t.Run("a merge leaves the columns gorm's write permissions keep off", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestPermissionItem{}))
		defer func() { _ = database.DB().Migrator().DropTable(&TestPermissionItem{}) }()

		item := &TestPermissionItem{Name: "before", Origin: "first"}
		item.ID = "permission-item"
		require.NoError(t, database.Database[*TestPermissionItem](context.Background()).Create(item))
		// The read-only and the update-only columns take their values from a
		// writer other than the framework.
		require.NoError(t, database.DB().Exec("UPDATE test_permission_items SET score = 42, note = 'kept', reviewer = 'rev-1' WHERE id = ?", item.ID).Error)

		note, reviewer := "new", "new"
		merged := &TestPermissionItem{Name: "after", Score: 7, Note: &note, Origin: "second", Reviewer: &reviewer}
		merged.ID = item.ID
		require.NoError(t, database.Database[*TestPermissionItem](context.Background()).Upsert(merged))

		got := new(TestPermissionItem)
		require.NoError(t, database.Database[*TestPermissionItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "after", got.Name)
		require.Equal(t, 42, got.Score, "a read-only column keeps the row's value")
		require.NotNil(t, got.Note)
		require.Equal(t, "kept", *got.Note, "a read-only column keeps the row's value")
		require.Equal(t, "first", got.Origin, "a create-only column keeps the row's value")
		require.NotNil(t, got.Reviewer)
		require.Equal(t, "rev-1", *got.Reviewer, "an update-only column is no column of the insert, so the merge leaves it")
	})

	t.Run("a read-only field without a column stays out of the statement", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestColumnlessItem{}))
		defer func() { _ = database.DB().Migrator().DropTable(&TestColumnlessItem{}) }()

		item := &TestColumnlessItem{Name: "before", Total: 3}
		item.ID = "columnless-item"
		require.NoError(t, database.Database[*TestColumnlessItem](context.Background()).Upsert(item), "the insert path")
		again := &TestColumnlessItem{Name: "after", Total: 4}
		again.ID = item.ID
		require.NoError(t, database.Database[*TestColumnlessItem](context.Background()).Upsert(again), "the merge path")

		got := new(TestColumnlessItem)
		require.NoError(t, database.Database[*TestColumnlessItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "after", got.Name)
	})

	t.Run("a cross-tenant merge leaves the row with its tenant", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_tenant_soft_delete_items").Error
		}()
		ctxA := tenant.NewContext(context.Background(), "tenant-a")
		crossTenant := tenant.NewCrossTenantContext(context.Background())

		row := &TestTenantSoftDeleteItem{Name: "written-in-a"}
		row.ID = "cross-tenant-merge"
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).Create(row))

		// A caller acting across every tenant merges an object naming another
		// tenant; the tenant column is written once, on insert.
		moved := &TestTenantSoftDeleteItem{Name: "merged"}
		moved.ID = row.ID
		moved.TenantID = "tenant-b"
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](crossTenant).Upsert(moved))

		got := new(TestTenantSoftDeleteItem)
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](crossTenant).Get(got, row.ID))
		require.Equal(t, "merged", got.Name)
		require.Equal(t, "tenant-a", got.GetTenantID(), "the row stays with its tenant")
	})

	t.Run("a merge refreshes an integer update time in its unit", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestStampedItem{}))
		defer func() { _ = database.DB().Migrator().DropTable(&TestStampedItem{}) }()

		item := &TestStampedItem{Name: "before"}
		item.ID = "stamped-item"
		require.NoError(t, database.Database[*TestStampedItem](context.Background()).Upsert(item))

		before := time.Now().UnixMilli()
		again := &TestStampedItem{Name: "after"}
		again.ID = item.ID
		require.NoError(t, database.Database[*TestStampedItem](context.Background()).Upsert(again))
		after := time.Now().UnixMilli()

		got := new(TestStampedItem)
		require.NoError(t, database.Database[*TestStampedItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "after", got.Name)
		require.GreaterOrEqual(t, got.StampedAt, before, "the column holds milliseconds of the merge")
		require.LessOrEqual(t, got.StampedAt, after, "the column holds milliseconds of the merge")
	})

	t.Run("merges on a primary key collision on every dialect", func(t *testing.T) {
		item := &TestUniqueItem{UniqueCode: "upsert-pk", Name: "before"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(item))
		require.NotEmpty(t, item.ID)

		again := &TestUniqueItem{UniqueCode: "upsert-pk", Name: "after", ID: item.ID}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(again))

		got := new(TestUniqueItem)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "after", got.Name)
	})

	// Which collisions merge is a per-dialect contract (see the Upsert doc):
	// MySQL merges on any unique key, PostgreSQL and SQLite only on the
	// primary key and answer a non-primary unique collision with
	// ErrDuplicatedKey.
	t.Run("collision on a non-primary unique key", func(t *testing.T) {
		first := &TestUniqueItem{UniqueCode: "upsert-same", Name: "first"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(first))
		require.NotEmpty(t, first.ID)

		firstPersisted := new(TestUniqueItem)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Get(firstPersisted, first.ID))

		second := &TestUniqueItem{UniqueCode: "upsert-same", Name: "second"}
		err := database.Database[*TestUniqueItem](context.Background()).Upsert(second)

		if config.App.Database.Type != config.DBMySQL {
			require.ErrorIs(t, err, database.ErrDuplicatedKey)
			items := make([]*TestUniqueItem, 0)
			require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithQuery(&TestUniqueItem{UniqueCode: "upsert-same"}).List(&items))
			require.Len(t, items, 1)
			require.Equal(t, "first", items[0].Name, "a failed upsert must leave the persisted row untouched")
			return
		}

		require.NoError(t, err)
		require.Equal(t, first.ID, second.ID, "the collided object must expose the persisted row id")
		require.Empty(t, second.CreateAfterID, "Upsert must not run create hooks")
		require.Empty(t, second.UpdateAfterID, "Upsert must not run update hooks")

		items := make([]*TestUniqueItem, 0)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithQuery(&TestUniqueItem{UniqueCode: "upsert-same"}).List(&items))
		require.Len(t, items, 1)
		require.Equal(t, "second", items[0].Name)
		require.WithinDuration(t, firstPersisted.CreatedAt, items[0].CreatedAt, time.Second, "a conflict update keeps the original created_at")
	})

	// The same per-dialect contract with the unique key declared through the
	// Indexes method instead of a struct tag: the result sync must pick the
	// key up from the resolved index plans, or the collided object keeps the
	// id generated for the insert attempt.
	t.Run("collision on a unique key declared through Indexes", func(t *testing.T) {
		first := &TestIndexerUniqueItem{Code: "upsert-indexer", Kind: "k1", Name: "first"}
		require.NoError(t, database.Database[*TestIndexerUniqueItem](context.Background()).Upsert(first))
		require.NotEmpty(t, first.ID)

		firstPersisted := new(TestIndexerUniqueItem)
		require.NoError(t, database.Database[*TestIndexerUniqueItem](context.Background()).Get(firstPersisted, first.ID))

		second := &TestIndexerUniqueItem{Code: "upsert-indexer", Kind: "k1", Name: "second"}
		err := database.Database[*TestIndexerUniqueItem](context.Background()).Upsert(second)

		if config.App.Database.Type != config.DBMySQL {
			require.ErrorIs(t, err, database.ErrDuplicatedKey)
			items := make([]*TestIndexerUniqueItem, 0)
			require.NoError(t, database.Database[*TestIndexerUniqueItem](context.Background()).WithQuery(&TestIndexerUniqueItem{Code: "upsert-indexer"}).List(&items))
			require.Len(t, items, 1)
			require.Equal(t, "first", items[0].Name, "a failed upsert must leave the persisted row untouched")
			return
		}

		require.NoError(t, err)
		require.Equal(t, first.ID, second.ID, "the collided object must expose the persisted row id")

		items := make([]*TestIndexerUniqueItem, 0)
		require.NoError(t, database.Database[*TestIndexerUniqueItem](context.Background()).WithQuery(&TestIndexerUniqueItem{Code: "upsert-indexer"}).List(&items))
		require.Len(t, items, 1)
		require.Equal(t, "second", items[0].Name)
		require.WithinDuration(t, firstPersisted.CreatedAt, items[0].CreatedAt, time.Second, "a conflict update keeps the original created_at")
	})

	// A soft-deleted row collides with nothing on a unique key declared
	// through Indexes, on any dialect: the object is inserted as a row of its
	// own, and the deleted row stays deleted. The primary key still reaches
	// the deleted row and brings it back, which a live row holding its value
	// refuses.
	t.Run("a value a soft-deleted row held under a unique key declared through Indexes", func(t *testing.T) {
		ctx := context.Background()
		gone := &TestAccount{Code: "upsert-freed", Name: "gone"}
		fresh := &TestAccount{Code: "upsert-freed", Name: "fresh"}
		t.Cleanup(func() {
			_ = database.Database[*TestAccount](ctx).WithPurge().WithAllowMissing().Delete(gone, fresh)
		})
		require.NoError(t, database.Database[*TestAccount](ctx).Create(gone))
		require.NoError(t, database.Database[*TestAccount](ctx).Delete(gone))

		require.NoError(t, database.Database[*TestAccount](ctx).Upsert(fresh))
		require.NotEqual(t, gone.ID, fresh.ID, "the object is a row of its own, not the deleted one brought back")
		live := make([]*TestAccount, 0)
		require.NoError(t, database.Database[*TestAccount](ctx).WithQuery(&TestAccount{Code: "upsert-freed"}).List(&live))
		require.Len(t, live, 1)
		require.Equal(t, "fresh", live[0].Name)
		deleted := new(TestAccount)
		require.NoError(t, database.Database[*TestAccount](ctx).WithDeleted().Get(deleted, gone.ID))
		require.Equal(t, "gone", deleted.Name, "the deleted row is not written")
		require.True(t, deleted.DeletedAt.Valid, "and stays deleted")

		back := &TestAccount{Code: "upsert-freed", Name: "back"}
		back.SetID(gone.ID)
		require.ErrorIs(t, database.Database[*TestAccount](ctx).Upsert(back), database.ErrDuplicatedKey,
			"brought back, the row would hold the value beside the live one")

		require.NoError(t, database.Database[*TestAccount](ctx).WithPurge().Delete(fresh))
		back = &TestAccount{Code: "upsert-freed", Name: "back"}
		back.SetID(gone.ID)
		require.NoError(t, database.Database[*TestAccount](ctx).Upsert(back))
		live = live[:0]
		require.NoError(t, database.Database[*TestAccount](ctx).WithQuery(&TestAccount{Code: "upsert-freed"}).List(&live))
		require.Len(t, live, 1)
		require.Equal(t, gone.ID, live[0].ID, "the primary key reaches the deleted row and brings it back")
		require.Equal(t, "back", live[0].Name)
	})

	// A model carrying both a tag-declared and an Indexes-declared unique key:
	// the sync must reconcile a collision on either one, proving the two
	// sources are merged rather than one replacing the other.
	t.Run("collisions on tag and Indexes unique keys on one model", func(t *testing.T) {
		rowA := &TestMixedUniqueItem{Code: "mixed-a", Ref: "mixed-ra", Name: "first"}
		require.NoError(t, database.Database[*TestMixedUniqueItem](context.Background()).Upsert(rowA))
		require.NotEmpty(t, rowA.ID)

		if config.App.Database.Type != config.DBMySQL {
			// Both keys must reject a non-primary collision here, which also
			// proves the Indexes-declared unique index really exists.
			byTag := &TestMixedUniqueItem{Code: "mixed-a", Ref: "mixed-other", Name: "second"}
			require.ErrorIs(t, database.Database[*TestMixedUniqueItem](context.Background()).Upsert(byTag), database.ErrDuplicatedKey)
			byRef := &TestMixedUniqueItem{Code: "mixed-other", Ref: "mixed-ra", Name: "second"}
			require.ErrorIs(t, database.Database[*TestMixedUniqueItem](context.Background()).Upsert(byRef), database.ErrDuplicatedKey)
			return
		}

		byTag := &TestMixedUniqueItem{Code: "mixed-a", Ref: "mixed-ra2", Name: "second"}
		require.NoError(t, database.Database[*TestMixedUniqueItem](context.Background()).Upsert(byTag))
		require.Equal(t, rowA.ID, byTag.ID, "a collision on the tag-declared key must still reconcile the id")

		rowB := &TestMixedUniqueItem{Code: "mixed-b", Ref: "mixed-rb", Name: "first"}
		require.NoError(t, database.Database[*TestMixedUniqueItem](context.Background()).Upsert(rowB))
		require.NotEmpty(t, rowB.ID)

		byRef := &TestMixedUniqueItem{Code: "mixed-b2", Ref: "mixed-rb", Name: "second"}
		require.NoError(t, database.Database[*TestMixedUniqueItem](context.Background()).Upsert(byRef))
		require.Equal(t, rowB.ID, byRef.ID, "a collision on the Indexes-declared key must reconcile the id")
	})

	// A merge narrowed by WithSelect writes the named columns only, and the
	// sync after it reads the whole row back: the collided object holds the
	// row's values, the columns the merge left alone included.
	t.Run("a narrowed merge on a non-primary unique key reads the whole row back", func(t *testing.T) {
		first := &TestUniqueItem{UniqueCode: "upsert-narrow", Name: "first"}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(first))

		second := &TestUniqueItem{UniqueCode: "upsert-narrow", Name: "second"}
		err := database.Database[*TestUniqueItem](context.Background()).WithSelect(colUniqueItemCode).Upsert(second)
		if config.App.Database.Type != config.DBMySQL {
			require.ErrorIs(t, err, database.ErrDuplicatedKey)
			return
		}

		require.NoError(t, err)
		require.Equal(t, first.ID, second.ID, "the collided object must expose the persisted row id")
		require.Equal(t, "first", second.Name, "a column outside WithSelect holds the row's value")
	})

	// The keys of a batch are read before the write on a tenant model: the
	// database assigns the id of a new row, so the object carries none to
	// read by, and none may reach the comparison with the integer column.
	t.Run("a new row of a tenant model keyed by an auto-increment id", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantAutoItem{}))
		defer func() { _ = database.DB().Migrator().DropTable(&TestTenantAutoItem{}) }()
		ctxA := tenant.NewContext(context.Background(), "tenant-a")

		item := &TestTenantAutoItem{Name: "auto"}
		require.NoError(t, database.Database[*TestTenantAutoItem](ctxA).Upsert(item))

		items := make([]*TestTenantAutoItem, 0)
		require.NoError(t, database.Database[*TestTenantAutoItem](ctxA).List(&items))
		require.Len(t, items, 1)
		require.Equal(t, "auto", items[0].Name)
	})

	// A batch is looked up by its unique keys after the write, one IN per key
	// rather than one condition per row: SQLite refuses an expression nested
	// about a thousand deep, which a condition per row of a full batch builds.
	t.Run("a full batch on a model with a unique key", func(t *testing.T) {
		items := make([]*TestUniqueItem, 0, 1000)
		for i := range 1000 {
			items = append(items, &TestUniqueItem{UniqueCode: fmt.Sprintf("bulk-%04d", i), Name: "bulk"})
		}
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).Upsert(items...))

		count := new(int)
		require.NoError(t, database.Database[*TestUniqueItem](context.Background()).WithQuery(&TestUniqueItem{Name: "bulk"}).Count(count))
		require.Equal(t, 1000, *count)
	})

	// The same bound on the read of a tenant model's keys before the write,
	// which still finds a key another tenant holds anywhere in the batch.
	t.Run("a full batch on a tenant model with a unique key", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantUniqueItem{}))
		defer func() { _ = database.DB().Migrator().DropTable(&TestTenantUniqueItem{}) }()
		ctxA := tenant.NewContext(context.Background(), "tenant-a")
		ctxB := tenant.NewContext(context.Background(), "tenant-b")

		require.NoError(t, database.Database[*TestTenantUniqueItem](ctxB).Create(&TestTenantUniqueItem{Code: "bulk-0999"}))

		items := make([]*TestTenantUniqueItem, 0, 1000)
		for i := range 1000 {
			items = append(items, &TestTenantUniqueItem{Code: fmt.Sprintf("bulk-%04d", i)})
		}
		err := database.Database[*TestTenantUniqueItem](ctxA).Upsert(items...)
		require.ErrorIs(t, err, database.ErrDuplicatedKey)
		require.ErrorContains(t, err, `tenant "tenant-b"`, "the key is held by another tenant's row")

		require.NoError(t, database.Database[*TestTenantUniqueItem](ctxA).Upsert(items[:999]...))
		count := new(int)
		require.NoError(t, database.Database[*TestTenantUniqueItem](ctxA).Count(count))
		require.Equal(t, 999, *count)
	})

	// The read before the write runs batch by batch: one over every key of a
	// call would bind a parameter per row, past the 32766 SQLite takes.
	t.Run("more rows of a tenant model than SQLite takes parameters", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantSoftDeleteItem{}))
		defer func() {
			_ = database.DB().Exec("DELETE FROM test_tenant_soft_delete_items").Error
		}()
		ctxA := tenant.NewContext(context.Background(), "tenant-a")

		items := make([]*TestTenantSoftDeleteItem, 0, 32767)
		for range 32767 {
			items = append(items, &TestTenantSoftDeleteItem{Name: "bulk"})
		}
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).Upsert(items...))

		count := new(int)
		require.NoError(t, database.Database[*TestTenantSoftDeleteItem](ctxA).Count(count))
		require.Equal(t, 32767, *count)
	})

	// A key of a model keyed by two columns is the pair: the rows read before
	// the write are the ones holding a pair of the batch, not every row.
	t.Run("a tenant model keyed by a pair reads the pairs of the batch", func(t *testing.T) {
		require.NoError(t, database.DB().AutoMigrate(&TestTenantCompositeItem{}))
		defer func() { _ = database.DB().Migrator().DropTable(&TestTenantCompositeItem{}) }()
		ctxA := tenant.NewContext(context.Background(), "tenant-a")
		ctxB := tenant.NewContext(context.Background(), "tenant-b")

		theirs := &TestTenantCompositeItem{Kind: "k", Name: "theirs"}
		theirs.ID = "pair-b"
		require.NoError(t, database.Database[*TestTenantCompositeItem](ctxB).Create(theirs))

		mine := &TestTenantCompositeItem{Kind: "k", Name: "mine"}
		mine.ID = "pair-a"
		require.NoError(t, database.Database[*TestTenantCompositeItem](ctxA).Upsert(mine), "another tenant's row under another pair")

		taken := &TestTenantCompositeItem{Kind: "k", Name: "taken"}
		taken.ID = "pair-b"
		require.ErrorIs(t, database.Database[*TestTenantCompositeItem](ctxA).Upsert(taken), database.ErrDuplicatedKey,
			"the pair is held by another tenant's row")
	})
}

// TestDatabaseUpdateByIDWritesAJSONStringsColumnAsADocument pins that an
// assignment through the reference of a JSON array of strings binds the
// document as JSON, given in the type that encodes it or as a plain array of
// strings, instead of being read as a list of parameters; the same reference
// then answers membership of a written element.
func TestDatabaseUpdateByIDWritesAJSONStringsColumnAsADocument(t *testing.T) {
	defer cleanupTestData()
	setupTestData(t)
	addr := gst.NewJSONStringsColumn[*TestUser]("addr")
	require.NoError(t, database.Database[*TestUser](context.Background()).UpdateByID(u1.ID, addr.Set(datatypes.NewJSONSlice([]string{"home", "office"}))))

	u := new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.Equal(t, datatypes.NewJSONSlice([]string{"home", "office"}), u.Addr)

	users := make([]*TestUser, 0)
	require.NoError(t, database.Database[*TestUser](context.Background()).
		WithQuery(nil, gst.QueryOptions{Filters: []gst.Filter{addr.JSONContains("office")}}).
		List(&users))
	require.Len(t, users, 1)
	require.Equal(t, u1.ID, users[0].ID)

	require.NoError(t, database.Database[*TestUser](context.Background()).UpdateByID(u1.ID, addr.Set([]string{"office"})))
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.Equal(t, datatypes.NewJSONSlice([]string{"office"}), u.Addr)
}

// TestDatabaseWritesLeaveAssociationsAlone pins that Create, Update and
// Upsert write the model's own table alone: the associations an object
// carries, declared for queries to preload, are neither written to their
// tables nor kept on the object, so what a write hands back is what it
// wrote. Only the model's own associations are zeroed: a model another one
// holds through a has-many keeps every field of its own.
func TestDatabaseWritesLeaveAssociationsAlone(t *testing.T) {
	ctx := context.Background()
	prefix := "associations-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	t.Cleanup(func() {
		_ = database.DB().Exec("DELETE FROM test_categories WHERE name LIKE ?", prefix+"%").Error
	})
	stored := func() int {
		var total int
		require.NoError(t, database.Database[*TestCategory](ctx).
			WithQuery(nil, gst.QueryOptions{Filters: []gst.Filter{gst.NewFilter("", "name", gst.FilterOpStartsWith, prefix)}}).
			Count(&total))
		return total
	}

	// The fixture's foreign key is physical, so a record points at itself
	// the way the category fixtures do; the parent the object carries is
	// another record altogether.
	rootID := prefix + "-root"
	root := &TestCategory{Name: rootID, ParentID: rootID, Children: []*TestCategory{{Name: prefix + "-leaf"}}, Parent: &TestCategory{Name: prefix + "-ancestor"}}
	root.ID = rootID
	require.NoError(t, database.Database[*TestCategory](ctx).Create(root))
	require.Equal(t, 1, stored(), "the record alone is inserted")
	require.Nil(t, root.Children, "the children are not handed back as written")
	require.Nil(t, root.Parent)
	require.Equal(t, rootID, root.ParentID, "no parent row was written to point at")

	root.Children = []*TestCategory{{Name: prefix + "-leaf"}}
	require.NoError(t, database.Database[*TestCategory](ctx).Update(root))
	require.Equal(t, 1, stored(), "an update inserts no child")
	require.Nil(t, root.Children)

	otherID := prefix + "-other"
	other := &TestCategory{Name: otherID, ParentID: otherID, Children: []*TestCategory{{Name: prefix + "-leaf"}}}
	other.ID = otherID
	require.NoError(t, database.Database[*TestCategory](ctx).Upsert(other))
	require.Equal(t, 2, stored(), "an upsert inserts the record alone")
	require.Nil(t, other.Children)

	// An association declared in a struct embedded through a pointer is
	// zeroed the same way, the path to it stepping through the pointer; a nil
	// pointer holds no association to zero.
	require.NoError(t, database.DB().AutoMigrate(&TestExtendedCategory{}))
	t.Cleanup(func() {
		require.NoError(t, database.DB().Migrator().DropTable(&TestExtendedCategory{}))
	})
	leaves := func() []*TestExtendedCategory { return []*TestExtendedCategory{{Name: prefix + "-leaf"}} }
	extended := &TestExtendedCategory{Name: prefix + "-extended", TestCategoryRelations: &TestCategoryRelations{Children: leaves()}}
	require.NoError(t, database.Database[*TestExtendedCategory](ctx).Create(extended))
	require.Nil(t, extended.Children, "the children are not handed back as written")
	extended.Children = leaves()
	require.NoError(t, database.Database[*TestExtendedCategory](ctx).Update(extended))
	require.Nil(t, extended.Children)
	extended.Children = leaves()
	require.NoError(t, database.Database[*TestExtendedCategory](ctx).Upsert(extended))
	require.Nil(t, extended.Children)
	require.NoError(t, database.Database[*TestExtendedCategory](ctx).Create(&TestExtendedCategory{Name: prefix + "-bare"}))
	var extendedRows int
	require.NoError(t, database.Database[*TestExtendedCategory](ctx).Count(&extendedRows))
	require.Equal(t, 2, extendedRows, "the records alone are inserted")

	// Writing the owner first is what makes gorm register its has-many on
	// the held model's schema (see TestOwnerRecord).
	require.NoError(t, database.DB().AutoMigrate(&TestOwnerRecord{}, &TestOwnedEntry{}))
	t.Cleanup(func() {
		require.NoError(t, database.DB().Migrator().DropTable(&TestOwnedEntry{}, &TestOwnerRecord{}))
	})
	owner := &TestOwnerRecord{Name: prefix + "-owner"}
	require.NoError(t, database.Database[*TestOwnerRecord](ctx).Create(owner))
	entry := &TestOwnedEntry{OwnerID: owner.ID, Name: prefix + "-created"}
	require.NoError(t, database.Database[*TestOwnedEntry](ctx).Create(entry))
	require.Equal(t, prefix+"-created", entry.Name, "a create hands back the entry's own fields")
	storedName := func() string {
		read := new(TestOwnedEntry)
		require.NoError(t, database.Database[*TestOwnedEntry](ctx).Get(read, entry.ID))
		return read.Name
	}
	require.Equal(t, prefix+"-created", storedName(), "a create writes the entry's own fields")

	entry.Name = prefix + "-updated"
	require.NoError(t, database.Database[*TestOwnedEntry](ctx).Update(entry))
	require.Equal(t, prefix+"-updated", storedName(), "an update writes the entry's own fields")

	entry.Name = prefix + "-upserted"
	require.NoError(t, database.Database[*TestOwnedEntry](ctx).Upsert(entry))
	require.Equal(t, prefix+"-upserted", storedName(), "an upsert writes the entry's own fields")
}

func TestDatabaseUpdateByID(t *testing.T) {
	defer cleanupTestData()

	require.NoError(t, database.Database[*TestUser](context.Background()).Create(u1))
	// Test basic UpdateByID - update name field
	u := new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.NotNil(t, u)
	require.NotEmpty(t, u.CreatedAt)
	require.NotEmpty(t, u.UpdatedAt)
	require.NotEmpty(t, u.ID)
	require.Equal(t, u1.Name, u.Name)
	require.Equal(t, u1.Age, u.Age)
	require.Equal(t, u1.Email, u.Email)
	originalUpdatedAt := u.UpdatedAt

	// The account fixture has a name column too, so the name alone would
	// pass; the table the reference carries refuses the write to the wrong
	// model before anything reaches the database.
	require.ErrorIs(t, database.Database[*TestUser](context.Background()).UpdateByID(u.ID, TestAccountCols.Name.Set("hacked")), database.ErrColumnTable)

	newName := "user1_modified"
	// updated_at carries millisecond precision (dbruntime.NowUTC); step past
	// the current millisecond so consecutive writes observe distinct values.
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, database.Database[*TestUser](context.Background()).UpdateByID(u.ID, colName.Set(newName)))
	u = new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.NotNil(t, u)
	require.NotEmpty(t, u.CreatedAt)
	require.NotEmpty(t, u.UpdatedAt)
	require.NotEmpty(t, u.ID)
	require.Equal(t, newName, u.Name, "name should be updated")
	require.Equal(t, u1.Age, u.Age, "age should not be changed")
	require.Equal(t, u1.Email, u.Email, "email should not be changed")
	require.NotEqual(t, originalUpdatedAt, u.UpdatedAt, "updated_at should be updated")
	// The refresh goes through NowFunc (dbruntime.NowUTC): the instant read
	// back must sit near the current UTC time; a NowFunc regressed to a
	// shifted time base would drift by the server timezone offset here.
	require.WithinDuration(t, time.Now().UTC(), u.UpdatedAt, time.Minute, "updated_at refreshed by UpdateByID should be the current instant")

	// Test UpdateByID - update age field
	newAge := 25
	previousUpdatedAt := u.UpdatedAt
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, database.Database[*TestUser](context.Background()).UpdateByID(u.ID, colAge.Set(newAge)))
	u = new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.Equal(t, newName, u.Name, "name should not be changed")
	require.Equal(t, newAge, u.Age, "age should be updated")
	require.Equal(t, u1.Email, u.Email, "email should not be changed")
	require.NotEqual(t, previousUpdatedAt, u.UpdatedAt, "updated_at should be updated again")

	// Test UpdateByID - update email field
	newEmail := "user1_new@example.com"
	previousUpdatedAt = u.UpdatedAt
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, database.Database[*TestUser](context.Background()).UpdateByID(u.ID, colEmail.Set(newEmail)))
	u = new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.Equal(t, newName, u.Name, "name should not be changed")
	require.Equal(t, newAge, u.Age, "age should not be changed")
	require.Equal(t, newEmail, u.Email, "email should be updated")
	require.NotEqual(t, previousUpdatedAt, u.UpdatedAt, "updated_at should be updated again")

	// A record that is not there fails the call, the way it fails Update.
	require.ErrorIs(t, database.Database[*TestUser](context.Background()).UpdateByID("non-existent-id", colName.Set("test")), database.ErrRecordNotFound)

	// Test UpdateByID with empty parameters - should return errors
	err := database.Database[*TestUser](context.Background()).UpdateByID("", colName.Set("value"))
	require.Error(t, err, "should return error when id is empty")
	require.ErrorIs(t, err, database.ErrIDRequired, "error should be ErrIDRequired")

	err = database.Database[*TestUser](context.Background()).UpdateByID("id", gst.NewAssignment("", "", "value"))
	require.Error(t, err, "should return error when name is empty")
	require.ErrorIs(t, err, database.ErrEmptyFieldName, "error should be ErrEmptyFieldName")

	err = database.Database[*TestUser](context.Background()).UpdateByID("id", gst.NewAssignment("", "name", nil))
	require.Error(t, err, "should return error when value is nil")
	require.ErrorIs(t, err, database.ErrNilValue, "error should be ErrNilValue")

	// Test UpdateByID with multiple assignments - one call writes every
	// assigned column and leaves the others untouched.
	multiName, multiAge := "user1_multi", 30
	previousUpdatedAt = u.UpdatedAt
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, database.Database[*TestUser](context.Background()).UpdateByID(u.ID, colName.Set(multiName), colAge.Set(multiAge)))
	u = new(TestUser)
	require.NoError(t, database.Database[*TestUser](context.Background()).Get(u, u1.ID))
	require.Equal(t, multiName, u.Name, "name should be updated by the multi-assignment call")
	require.Equal(t, multiAge, u.Age, "age should be updated by the multi-assignment call")
	require.Equal(t, newEmail, u.Email, "email should not be changed")
	require.NotEqual(t, previousUpdatedAt, u.UpdatedAt, "updated_at should be updated again")

	// Test UpdateByID without assignments - should return error
	err = database.Database[*TestUser](context.Background()).UpdateByID("id")
	require.ErrorIs(t, err, database.ErrNoAssignments, "error should be ErrNoAssignments")

	// Test UpdateByID with a duplicated column - should return error
	err = database.Database[*TestUser](context.Background()).UpdateByID("id", colName.Set("a"), colName.Set("b"))
	require.ErrorIs(t, err, database.ErrDuplicateColumn, "error should be ErrDuplicateColumn")
}

// TestDatabaseUpdateByIDFailsWhenNoRowMatches pins what the caller of an
// UpdateByID that changed no row is told: a record the conditions of the
// chain leave out, and one soft deleted, fail with ErrRecordNotFound the way
// a missing one does, the row left as it was. An update guarded by a
// condition thereby tells its caller whether it took effect.
func TestDatabaseUpdateByIDFailsWhenNoRowMatches(t *testing.T) {
	defer cleanupTestData()
	ctx := context.Background()

	require.NoError(t, database.Database[*TestUser](ctx).Create(u1))
	storedAge := func() int {
		u := new(TestUser)
		require.NoError(t, database.Database[*TestUser](ctx).Get(u, u1.ID))
		return u.Age
	}

	// A condition the record does not meet leaves it out.
	err := database.Database[*TestUser](ctx).WithQuery(&TestUser{Name: "someone-else"}).UpdateByID(u1.ID, colAge.Set(99))
	require.ErrorIs(t, err, database.ErrRecordNotFound)
	require.Equal(t, 18, storedAge())

	// The condition met, the update takes effect.
	require.NoError(t, database.Database[*TestUser](ctx).WithQuery(&TestUser{Name: u1.Name}).UpdateByID(u1.ID, colAge.Set(19)))
	require.Equal(t, 19, storedAge())

	// A soft-deleted record is gone to an update.
	require.NoError(t, database.Database[*TestUser](ctx).Delete(u1))
	require.ErrorIs(t, database.Database[*TestUser](ctx).UpdateByID(u1.ID, colAge.Set(20)), database.ErrRecordNotFound)
}

// TestDatabaseUpdateByIDNormalizesID mirrors Get's id normalization: an id the
// model rejects fails closed instead of letting implicit string-to-integer
// coercion update the row whose id is the numeric prefix.
func TestDatabaseUpdateByIDNormalizesID(t *testing.T) {
	defer cleanupTestData()

	item := &TestAutoItem{Code: "update-by-id-a1", Name: "first"}
	require.NoError(t, database.Database[*TestAutoItem](context.Background()).Create(item))
	autoItemName := gst.NewColumn[*TestAutoItem, string]("name")

	err := database.Database[*TestAutoItem](context.Background()).UpdateByID(item.GetID()+"abc", autoItemName.Set("hijacked"))
	require.ErrorIs(t, err, database.ErrRecordNotFound)
	requireRuntimeStack(t, err)

	kept := new(TestAutoItem)
	require.NoError(t, database.Database[*TestAutoItem](context.Background()).Get(kept, item.GetID()))
	require.Equal(t, "first", kept.Name, "a rejected id must not update the row with its numeric prefix")

	require.NoError(t, database.Database[*TestAutoItem](context.Background()).UpdateByID(item.GetID(), autoItemName.Set("renamed")))
	renamed := new(TestAutoItem)
	require.NoError(t, database.Database[*TestAutoItem](context.Background()).Get(renamed, item.GetID()))
	require.Equal(t, "renamed", renamed.Name)
}

// txProbe records, for every executed write statement, whether the statement
// ran on a transaction handle. Transaction connections implement
// gorm.TxCommitter across dialects and prepared-statement wrappers, which is
// what lets the assertions below stay dialect-agnostic.
type txProbe struct {
	mu   sync.Mutex
	inTx []bool
}

func (p *txProbe) record(tx *gorm.DB) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, isTx := tx.Statement.ConnPool.(gorm.TxCommitter)
	p.inTx = append(p.inTx, isTx)
}

// take returns the observations recorded since the last call and clears them.
func (p *txProbe) take() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	got := p.inTx
	p.inTx = nil
	return got
}

// TestDatabaseSingleStatementWriteSkipsTransaction pins the write transaction
// boundary: a write that needs no model hooks and compiles to a single SQL
// statement runs on the statement's own atomicity, while overridden hooks,
// multi-statement writes, and ambient transactions keep the wrapping
// transaction.
func TestDatabaseSingleStatementWriteSkipsTransaction(t *testing.T) {
	defer cleanupTestData()
	t.Cleanup(func() {
		_ = database.DB().Exec("DELETE FROM test_items").Error
	})

	probe := new(txProbe)
	require.NoError(t, database.DB().Callback().Create().After("gorm:create").Register("gst:test:tx_probe_create", probe.record))
	require.NoError(t, database.DB().Callback().Update().After("gorm:update").Register("gst:test:tx_probe_update", probe.record))
	require.NoError(t, database.DB().Callback().Delete().After("gorm:delete").Register("gst:test:tx_probe_delete", probe.record))
	t.Cleanup(func() {
		require.NoError(t, database.DB().Callback().Create().Remove("gst:test:tx_probe_create"))
		require.NoError(t, database.DB().Callback().Update().Remove("gst:test:tx_probe_update"))
		require.NoError(t, database.DB().Callback().Delete().Remove("gst:test:tx_probe_delete"))
	})

	t.Run("hook free single create runs without transaction", func(t *testing.T) {
		item := &TestItem{Name: "tx-skip-create"}
		require.NoError(t, database.Database[*TestItem](context.Background()).Create(item))
		require.Equal(t, []bool{false}, probe.take())

		got := new(TestItem)
		require.NoError(t, database.Database[*TestItem](context.Background()).Get(got, item.ID))
		require.Equal(t, item.Name, got.Name, "the write must land even without a wrapping transaction")
	})

	t.Run("multi batch create keeps the transaction", func(t *testing.T) {
		items := []*TestItem{{Name: "tx-batch-1"}, {Name: "tx-batch-2"}}
		require.NoError(t, database.Database[*TestItem](context.Background()).WithBatchSize(1).Create(items...))
		require.Equal(t, []bool{true, true}, probe.take())
	})

	t.Run("hooked model create keeps the transaction", func(t *testing.T) {
		require.NoError(t, database.Database[*TestUser](context.Background()).Create(u1))
		require.Equal(t, []bool{true}, probe.take())
	})

	t.Run("without hook single create runs without transaction", func(t *testing.T) {
		user := &TestUser{Name: "tx-nohook", Email: "tx-nohook@example.com", ID: "tx-nohook"}
		require.NoError(t, database.Database[*TestUser](context.Background()).WithoutHook().Create(user))
		require.Equal(t, []bool{false}, probe.take())
	})

	t.Run("hook free single update runs without transaction", func(t *testing.T) {
		item := &TestItem{Name: "tx-update"}
		require.NoError(t, database.Database[*TestItem](context.Background()).Create(item))
		probe.take()

		item.Name = "tx-updated"
		require.NoError(t, database.Database[*TestItem](context.Background()).Update(item))
		require.Equal(t, []bool{false}, probe.take())

		got := new(TestItem)
		require.NoError(t, database.Database[*TestItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "tx-updated", got.Name)
	})

	t.Run("multi object update keeps the transaction", func(t *testing.T) {
		items := []*TestItem{{Name: "tx-multi-1"}, {Name: "tx-multi-2"}}
		require.NoError(t, database.Database[*TestItem](context.Background()).Create(items...))
		probe.take()

		items[0].Name, items[1].Name = "tx-multi-1b", "tx-multi-2b"
		require.NoError(t, database.Database[*TestItem](context.Background()).Update(items...))
		require.Equal(t, []bool{true, true}, probe.take())
	})

	t.Run("hooked pairs guard only their own operation", func(t *testing.T) {
		// TestUser overrides the create and update pairs but not the delete
		// pair, so its delete runs unwrapped.
		user := &TestUser{Name: "tx-del", Email: "tx-del@example.com", ID: "tx-del"}
		require.NoError(t, database.Database[*TestUser](context.Background()).Create(user))
		probe.take()

		require.NoError(t, database.Database[*TestUser](context.Background()).Delete(user))
		require.Equal(t, []bool{false}, probe.take())
	})

	t.Run("hook free delete single batch runs without transaction", func(t *testing.T) {
		item := &TestItem{Name: "tx-delete"}
		require.NoError(t, database.Database[*TestItem](context.Background()).Create(item))
		probe.take()

		require.NoError(t, database.Database[*TestItem](context.Background()).Delete(item))
		require.Equal(t, []bool{false}, probe.take())
	})

	t.Run("hook free purge single batch runs without transaction", func(t *testing.T) {
		item := &TestItem{Name: "tx-purge"}
		require.NoError(t, database.Database[*TestItem](context.Background()).Create(item))
		probe.take()

		require.NoError(t, database.Database[*TestItem](context.Background()).WithPurge().Delete(item))
		require.Equal(t, []bool{false}, probe.take())
	})

	t.Run("ambient transaction is joined", func(t *testing.T) {
		require.NoError(t, database.Transaction(context.Background(), func(txCtx context.Context) error {
			return database.Database[*TestItem](txCtx).Create(&TestItem{Name: "tx-ambient"})
		}))
		require.Equal(t, []bool{true}, probe.take())
	})

	t.Run("update by id runs without transaction", func(t *testing.T) {
		item := &TestItem{Name: "tx-updatebyid"}
		require.NoError(t, database.Database[*TestItem](context.Background()).Create(item))
		probe.take()

		require.NoError(t, database.Database[*TestItem](context.Background()).UpdateByID(item.ID, gst.NewColumn[*TestItem, string]("name").Set("tx-updatebyid-b")))
		require.Equal(t, []bool{false}, probe.take())

		got := new(TestItem)
		require.NoError(t, database.Database[*TestItem](context.Background()).Get(got, item.ID))
		require.Equal(t, "tx-updatebyid-b", got.Name)
	})
}

// TestDatabaseUpsertConcurrentDistinctKeysOnATenantModel pins that Upserts
// of keys no two of which collide never fail each other, whether each Upsert
// opens a transaction of its own or joins one the caller opened: eight
// writers each upsert forty new records of their own, and every call answers
// nil. The model is tenant-scoped on purpose: the tenant check reads the rows
// a batch could merge into before writing, and that read is where a lock
// would put writers of distinct keys in each other's way — on MySQL under
// the repeatable-read level it defaults to, a FOR UPDATE read of a key no
// row holds yet locks the index gap the key falls into, and writers whose
// new keys share a gap deadlock on it (error 1213). A model without a tenant
// column has no such read, and nothing in its Upsert can meet another
// writer's. The caller's-transaction scenario runs first: with such a lock in
// place its deadlocks reproduce in every run there, and only rarely once the
// other scenario has run before it.
func TestDatabaseUpsertConcurrentDistinctKeysOnATenantModel(t *testing.T) {
	require.NoError(t, database.DB().AutoMigrate(&TestTenantSoftDeleteItem{}))
	purge := func() { _ = database.DB().Exec("DELETE FROM test_tenant_soft_delete_items").Error }
	const writers, perWriter = 8, 40

	for _, tc := range []struct {
		name  string
		write func(item *TestTenantSoftDeleteItem) error
	}{
		{"inside the caller's transaction", func(item *TestTenantSoftDeleteItem) error {
			return database.Transaction(context.Background(), func(ctx context.Context) error {
				return database.Database[*TestTenantSoftDeleteItem](ctx).Upsert(item)
			})
		}},
		{"in a transaction of its own", func(item *TestTenantSoftDeleteItem) error {
			return database.Database[*TestTenantSoftDeleteItem](context.Background()).Upsert(item)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			purge()
			defer purge()

			var wg sync.WaitGroup
			errs := make(chan error, writers*perWriter)
			for w := range writers {
				wg.Go(func() {
					for i := range perWriter {
						item := &TestTenantSoftDeleteItem{Name: "n"}
						item.ID = fmt.Sprintf("probe-%02d-%03d", w, i)
						if err := tc.write(item); err != nil {
							errs <- err
						}
					}
				})
			}
			wg.Wait()
			close(errs)

			failures := make([]string, 0)
			for err := range errs {
				failures = append(failures, err.Error())
			}
			require.Empty(t, failures, "%d of %d upserts failed, the first: %s", len(failures), writers*perWriter, strings.Join(failures[:min(1, len(failures))], ""))

			count := new(int)
			require.NoError(t, database.Database[*TestTenantSoftDeleteItem](context.Background()).Count(count))
			require.Equal(t, writers*perWriter, *count)
		})
	}
}

// TestWritesBringModelTimesOntoTheTimeBase pins that a time a project
// produces with time.Now, in any zone and to the nanosecond, is written as
// UTC to the millisecond and written back into the object, on Create,
// Update and UpdateByID alike, so the value a write hands back equals what
// a later read returns.
func TestWritesBringModelTimesOntoTheTimeBase(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() {
		require.NoError(t, database.DB().Exec("DELETE FROM test_aggregate_records").Error)
	})
	zone := time.FixedZone("UTC+8", 8*60*60)
	occurred := time.Date(2026, 1, 2, 3, 4, 5, 999_600_000, zone)
	closed := occurred.Add(time.Hour)
	record := &TestAggregateRecord{Category: "time-base", OccurredAt: occurred, ClosedAt: &closed}
	require.NoError(t, database.Database[*TestAggregateRecord](ctx).Create(record))
	require.Equal(t, "2026-01-01T19:04:05.999Z", record.OccurredAt.Format(time.RFC3339Nano))
	require.Equal(t, "2026-01-01T20:04:05.999Z", record.ClosedAt.Format(time.RFC3339Nano))

	read := new(TestAggregateRecord)
	require.NoError(t, database.Database[*TestAggregateRecord](ctx).Get(read, record.ID))
	require.True(t, read.OccurredAt.Equal(record.OccurredAt), "occurred_at read back %s, written %s", read.OccurredAt, record.OccurredAt)
	require.NotNil(t, read.ClosedAt)
	require.True(t, read.ClosedAt.Equal(*record.ClosedAt), "closed_at read back %s, written %s", read.ClosedAt, record.ClosedAt)

	// Update brings the object's own times over the same way, a nil pointer
	// staying nil.
	record.OccurredAt = occurred.Add(24 * time.Hour)
	record.ClosedAt = nil
	require.NoError(t, database.Database[*TestAggregateRecord](ctx).Update(record))
	require.Equal(t, "2026-01-02T19:04:05.999Z", record.OccurredAt.Format(time.RFC3339Nano))
	require.Nil(t, record.ClosedAt)
	read = new(TestAggregateRecord)
	require.NoError(t, database.Database[*TestAggregateRecord](ctx).Get(read, record.ID))
	require.True(t, read.OccurredAt.Equal(record.OccurredAt), "occurred_at read back %s, written %s", read.OccurredAt, record.OccurredAt)
	require.Nil(t, read.ClosedAt)

	// UpdateByID brings an assigned time over as well.
	assigned := occurred.Add(48 * time.Hour)
	require.NoError(t, database.Database[*TestAggregateRecord](ctx).UpdateByID(record.ID, TestAggregateRecordCols.OccurredAt.Set(assigned)))
	read = new(TestAggregateRecord)
	require.NoError(t, database.Database[*TestAggregateRecord](ctx).Get(read, record.ID))
	require.Equal(t, "2026-01-03T19:04:05.999Z", read.OccurredAt.UTC().Format(time.RFC3339Nano))
}
