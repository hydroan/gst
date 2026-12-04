package iam_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/gst"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamsession "github.com/hydroan/gst/internal/modulemodel/iam/session"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/stretchr/testify/require"
)

const adminUsersPath = "/api/iam/admin/users"

// Column references for the user fixture writes in the user and session
// tests; module test code carries no generated Cols vars.
var (
	colUsername   = gst.NewColumn[*modeliamuser.User, string]("username")
	colUserStatus = gst.NewColumn[*modeliamuser.User, modeliamuser.UserStatus]("status")
)

func TestAdminUserList(t *testing.T) {
	rootSessionID := accountLoginRoot(t)
	// The names the filters below look for share a part no earlier run of the
	// test wrote, so that the users such a run left behind are not found.
	run := "user_list_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	userEmail := accountEmail("admin.user.list")
	user := accountSignupUserWithEmail(t, run, "12345678", userEmail)
	fuzzyUser := accountSignupUserWithEmail(t, run+"_fuzzy", "12345678", accountEmail("admin.user.list.fuzzy"))
	actor := accountSignupUser(t, "admin_user_list_actor", "12345678")
	actor.SessionID = accountLoginUser(t, &actor, actor.Password)

	t.Run("list_users", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		list, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath)
		require.NoError(t, err)
		require.Positive(t, list.Total)

		view := requireAdminUserView(t, list.Items, user.UserID)
		require.Equal(t, user.UserID, view.ID)
		require.Equal(t, user.Username, view.Username)
		require.Equal(t, userEmail, view.Email)
		require.Equal(t, modeliamuser.UserStatusActive, view.Status)
		require.NotZero(t, view.CreatedAt)
	})

	// A bare field name is an exact match, and a substring is asked for with the
	// like operator, here as on every other list.
	t.Run("filters_by_exact_username", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		list, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("username", fuzzyUser.Username))
		require.NoError(t, err)
		require.Equal(t, 1, list.Total)
		require.Len(t, list.Items, 1)
		require.Equal(t, fuzzyUser.UserID, list.Items[0].ID)

		// The substring alone matches nothing, because it is not the username.
		list, err = cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("username", run+"_fuzzy"))
		require.NoError(t, err)
		require.Zero(t, list.Total)
	})

	t.Run("filters_by_username_substring", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		list, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("username[like]", run+"_fuzzy"))
		require.NoError(t, err)
		require.Equal(t, 1, list.Total)
		require.Len(t, list.Items, 1)
		require.Equal(t, fuzzyUser.UserID, list.Items[0].ID)
	})

	// Ordering is one of the general list parameters this endpoint answers to,
	// since it parses the request the way every other list does.
	t.Run("orders_by_a_requested_column", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		descending, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("username[like]", run),
			httpclient.WithQuery("_sort_by", "username desc"))
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(descending.Items), 2)

		ascending, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("username[like]", run),
			httpclient.WithQuery("_sort_by", "username asc"))
		require.NoError(t, err)
		require.Len(t, ascending.Items, len(descending.Items))

		require.Equal(t, descending.Items[0].Username, ascending.Items[len(ascending.Items)-1].Username)
		require.Greater(t, descending.Items[0].Username, descending.Items[len(descending.Items)-1].Username)
	})

	t.Run("rejects_a_filter_naming_no_column", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		// A mistyped filter is refused rather than ignored: dropping it would
		// silently return more rows than the caller asked for.
		_, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("nosuchfield[like]", "x"))
		testutil.RequireError(t, err, http.StatusBadRequest)
	})

	t.Run("forbidden_without_admin_permission", func(t *testing.T) {
		cli := accountSessionClient(t, actor.SessionID)

		_, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath)
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})
}

func TestAdminUserGet(t *testing.T) {
	rootSessionID := accountLoginRoot(t)
	userEmail := accountEmail("admin.user.get")
	user := accountSignupUserWithEmail(t, "admin_user_get", "12345678", userEmail)
	actor := accountSignupUser(t, "admin_user_get_actor", "12345678")
	actor.SessionID = accountLoginUser(t, &actor, actor.Password)

	t.Run("get_user", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		got, err := cli.Get[modeliamuser.AdminUserGetRsp](t.Context(), adminUsersPath+"/"+user.UserID)
		require.NoError(t, err)
		require.Equal(t, user.UserID, got.User.ID)
		require.Equal(t, user.Username, got.User.Username)
		require.Equal(t, userEmail, got.User.Email)
		require.Equal(t, modeliamuser.UserStatusActive, got.User.Status)
		require.NotZero(t, got.User.CreatedAt)
	})

	t.Run("missing_target_returns_not_found", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Get[modeliamuser.AdminUserGetRsp](t.Context(), adminUsersPath+"/missing-admin-user-get-target")
		testutil.RequireError(t, err, http.StatusNotFound, "user not found")
	})

	t.Run("forbidden_without_admin_permission", func(t *testing.T) {
		cli := accountSessionClient(t, actor.SessionID)

		_, err := cli.Get[modeliamuser.AdminUserGetRsp](t.Context(), adminUsersPath+"/"+user.UserID)
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})
}

func TestAdminUserPatch(t *testing.T) {
	actor := accountSignupUser(t, "user_status_actor", "12345678")
	actor.SessionID = accountLoginUser(t, &actor, actor.Password)
	rootSessionID := accountLoginRoot(t)

	victim := accountSignupUser(t, "user_status_victim", "acctpass11")
	victim.SessionID = accountLoginUser(t, &victim, victim.Password)
	accountRequireUserSessionContains(t, victim.UserID, victim.SessionID)

	victimSessionAfterEnable := ""

	t.Run("forbidden_without_admin_permission", func(t *testing.T) {
		cli := accountSessionClient(t, actor.SessionID)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusInactive)})
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})

	t.Run("missing_target_returns_not_found", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath("missing-user-status-target"), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusInactive)})
		testutil.RequireError(t, err, http.StatusNotFound, "user not found")
	})

	t.Run("disable_user", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusInactive)})
		require.NoError(t, err)
		require.Equal(t, modeliamuser.UserStatusInactive, rsp.User.Status)
	})

	t.Run("session_invalid_after_disable", func(t *testing.T) {
		accountRequireSessionNotFound(t, victim.SessionID)
		accountRequireUserSessionNotContains(t, victim.UserID, victim.SessionID)

		cli := accountSessionClient(t, victim.SessionID)

		_, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		testutil.RequireError(t, err, http.StatusUnauthorized)
	})

	t.Run("inactive_already_inactive_unchanged_still_ok", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusInactive)})
		require.NoError(t, err)
		require.Equal(t, modeliamuser.UserStatusInactive, rsp.User.Status)
	})

	t.Run("login_fails_when_inactive", func(t *testing.T) {
		cli, err := httpclient.New(baseURL)
		require.NoError(t, err)

		_, err = cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: victim.Username,
			Password: victim.Password,
		})
		testutil.RequireError(t, err, http.StatusForbidden, "disabled")
	})

	t.Run("enable_user", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
		require.NoError(t, err)
		require.Equal(t, modeliamuser.UserStatusActive, rsp.User.Status)
	})

	t.Run("login_after_enable", func(t *testing.T) {
		victimSessionAfterEnable = accountLoginUser(t, &victim, victim.Password)
		require.NotEmpty(t, victimSessionAfterEnable)
		accountRequireUserSessionContains(t, victim.UserID, victimSessionAfterEnable)
	})

	t.Run("current_forbidden_when_db_inactive_but_redis_session_valid", func(t *testing.T) {
		victimModel := userLoadByUsername(t, victim.Username)
		prevStatus := victimModel.Status
		victimModel.Status = modeliamuser.UserStatusInactive
		require.NoError(t, database.Database[*modeliamuser.User](context.Background()).WithoutHook().WithSelect(colUsername, colUserStatus).Update(victimModel))
		t.Cleanup(func() {
			victimModel.Status = prevStatus
			require.NoError(t, database.Database[*modeliamuser.User](context.Background()).WithoutHook().WithSelect(colUsername, colUserStatus).Update(victimModel))
			serviceiamsession.Store.DropUserState(context.Background(), victim.UserID)
		})

		cli := accountSessionClient(t, victimSessionAfterEnable)

		_, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		testutil.RequireError(t, err, http.StatusForbidden, "account disabled")
		accountRequireSessionNotFound(t, victimSessionAfterEnable)
	})

	t.Run("current_forbidden_when_db_locked_but_redis_session_valid", func(t *testing.T) {
		sessionID := accountLoginUser(t, &victim, victim.Password)
		victimModel := userLoadByUsername(t, victim.Username)
		prevStatus := victimModel.Status
		victimModel.Status = modeliamuser.UserStatusLocked
		require.NoError(t, database.Database[*modeliamuser.User](context.Background()).WithoutHook().WithSelect(colUsername, colUserStatus).Update(victimModel))
		t.Cleanup(func() {
			victimModel.Status = prevStatus
			require.NoError(t, database.Database[*modeliamuser.User](context.Background()).WithoutHook().WithSelect(colUsername, colUserStatus).Update(victimModel))
			serviceiamsession.Store.DropUserState(context.Background(), victim.UserID)
		})

		cli := accountSessionClient(t, sessionID)

		_, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		testutil.RequireError(t, err, http.StatusForbidden, "account locked")
		accountRequireSessionNotFound(t, sessionID)
	})

	t.Run("invalid_status_rejected", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{
			Status: new(modeliamuser.UserStatus("not-a-valid-status")),
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "invalid")
	})

	t.Run("lock_user", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusLocked)})
		require.NoError(t, err)
		require.Equal(t, modeliamuser.UserStatusLocked, rsp.User.Status)
	})

	t.Run("session_invalid_after_lock", func(t *testing.T) {
		accountRequireSessionNotFound(t, victimSessionAfterEnable)
		accountRequireUserSessionNotContains(t, victim.UserID, victimSessionAfterEnable)

		cli := accountSessionClient(t, victimSessionAfterEnable)

		_, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		testutil.RequireError(t, err, http.StatusUnauthorized)
	})

	t.Run("login_fails_when_locked", func(t *testing.T) {
		cli, err := httpclient.New(baseURL)
		require.NoError(t, err)

		_, err = cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: victim.Username,
			Password: victim.Password,
		})
		testutil.RequireError(t, err, http.StatusForbidden, "locked")
	})

	t.Run("unlock_user", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
		require.NoError(t, err)
		require.Equal(t, modeliamuser.UserStatusActive, rsp.User.Status)
	})

	t.Run("status_unchanged_idempotent", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
		require.NoError(t, err)
		require.Equal(t, modeliamuser.UserStatusActive, rsp.User.Status)
	})
}

func userLoadByUsername(t *testing.T, username string) *modeliamuser.User {
	t.Helper()

	users := make([]*modeliamuser.User, 0)
	require.NoError(t, database.Database[*modeliamuser.User](context.Background()).WithQuery(&modeliamuser.User{Username: username}).List(&users))
	require.Len(t, users, 1)
	return users[0]
}

func requireAdminUserView(t *testing.T, items []modeliamuser.AdminUserView, userID string) modeliamuser.AdminUserView {
	t.Helper()

	for i := range items {
		if items[i].ID == userID {
			return items[i]
		}
	}

	require.Failf(t, "admin user view not found", "user_id=%s", userID)
	return modeliamuser.AdminUserView{}
}

// TestAdminUserCreate covers how an account comes into being in a deployment
// that does not offer public signup, which is most of them.
func TestAdminUserCreate(t *testing.T) {
	rootSessionID := accountLoginRoot(t)
	actor := accountSignupUser(t, "admin_user_create_actor", "12345678")
	actor.SessionID = accountLoginUser(t, &actor, actor.Password)
	// The name the first subtest creates and a later one finds taken.
	taken := fmt.Sprintf("admin_user_create_target_%d", time.Now().UnixNano())

	t.Run("creates_a_user_that_can_sign_in", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)
		username := taken
		password := "created-pass9"
		email := accountEmail("admin.user.create")

		created, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, modeliamuser.AdminUserCreateReq{
			Username: username,
			Password: password,
			Email:    email,
			// Opted out so the account is usable straight away; the default is
			// covered by the subtest below.
			MustChangePassword: new(false),
		})
		require.NoError(t, err)
		require.NotEmpty(t, created.User.ID)
		require.Equal(t, username, created.User.Username)
		require.Equal(t, email, created.User.Email)
		require.Equal(t, modeliamuser.UserStatusActive, created.User.Status)
		require.False(t, created.User.MustChangePassword)

		// The credential is the point of creating the account, so the assertion
		// is that it actually signs in rather than that a row exists.
		newUser := accountTestUser{Username: username, Password: password, UserID: created.User.ID}
		require.NotEmpty(t, accountLoginUser(t, &newUser, password))
	})

	t.Run("defaults_to_requiring_a_password_change", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		created, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, modeliamuser.AdminUserCreateReq{
			Username: fmt.Sprintf("admin_user_create_must_change_%d", time.Now().UnixNano()),
			Password: "created-pass9",
		})
		require.NoError(t, err)
		require.True(t, created.User.MustChangePassword,
			"a password someone else chose is a password two people know")
	})

	t.Run("rejects_a_duplicate_username", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, modeliamuser.AdminUserCreateReq{
			Username: taken,
			Password: "created-pass9",
		})
		testutil.RequireError(t, err, http.StatusConflict)
	})

	t.Run("refuses_a_request_without_a_username_or_a_password", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, modeliamuser.AdminUserCreateReq{})
		rejection := testutil.RequireError(t, err, http.StatusBadRequest)
		require.Equal(t, []httpclient.FieldViolation{
			{Field: "username", Description: "username is a required field"},
			{Field: "password", Description: "password is a required field"},
		}, rejection.FieldViolations, "the request is refused naming each field its rules refuse")
	})

	t.Run("rejects_a_password_the_policy_refuses", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, modeliamuser.AdminUserCreateReq{
			Username: "admin_user_create_short_password",
			Password: "short",
		})
		testutil.RequireError(t, err, http.StatusBadRequest)

		// Nothing is left behind by the rejected attempt: the user row and the
		// credential are created in one transaction.
		list, err := cli.Get[httpclient.ListResult[modeliamuser.AdminUserView]](t.Context(), adminUsersPath,
			httpclient.WithQuery("username", "admin_user_create_short_password"))
		require.NoError(t, err)
		require.Zero(t, list.Total)
	})

	// The username and the email are held to the rules a signup's are, and a
	// request they refuse leaves nothing behind.
	t.Run("holds_the_username_and_the_email_to_their_rules", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		for _, tt := range []struct {
			req     modeliamuser.AdminUserCreateReq
			wantMsg string
		}{
			{
				req:     modeliamuser.AdminUserCreateReq{Username: strings.Repeat("a", 51), Password: "created-pass9"},
				wantMsg: "username must be at most 50 characters long",
			},
			{
				req: modeliamuser.AdminUserCreateReq{
					Username: fmt.Sprintf("admin_user_create_unaddressed_%d", time.Now().UnixNano()),
					Password: "created-pass9",
					Email:    "not-an-address",
				},
				wantMsg: "email must be a valid email address",
			},
		} {
			_, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, tt.req)
			testutil.RequireError(t, err, http.StatusBadRequest, tt.wantMsg)
			accountRequireNoUser(t, tt.req.Username)
		}
	})

	t.Run("forbidden_without_admin_permission", func(t *testing.T) {
		cli := accountSessionClient(t, actor.SessionID)

		_, err := cli.Post[modeliamuser.AdminUserCreateRsp](t.Context(), adminUsersPath, modeliamuser.AdminUserCreateReq{
			Username: "admin_user_create_forbidden",
			Password: "created-pass9",
		})
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})
}

// TestAdminUserPatchUsername covers renaming a user through the admin patch
// route, which also carries the status.
func TestAdminUserPatchUsername(t *testing.T) {
	rootSessionID := accountLoginRoot(t)
	target := accountSignupUser(t, "admin_user_rename", "12345678")

	t.Run("renames_a_user", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)
		renamed := fmt.Sprintf("admin_user_renamed_%d", time.Now().UnixNano())

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(target.UserID), modeliamuser.AdminUserPatchReq{
			Username: &renamed,
		})
		require.NoError(t, err)
		require.Equal(t, renamed, rsp.User.Username)

		// The status was not named by the request and is left as it was.
		require.Equal(t, modeliamuser.UserStatusActive, rsp.User.Status)
	})

	t.Run("rejects_a_request_naming_no_field", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(target.UserID), modeliamuser.AdminUserPatchReq{})
		testutil.RequireError(t, err, http.StatusBadRequest)
	})

	t.Run("rejects_an_empty_username", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)
		empty := "   "

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(target.UserID), modeliamuser.AdminUserPatchReq{
			Username: &empty,
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "username is required")
	})

	// The whitespace around the new name is dropped, as where an account is
	// made.
	t.Run("drops_the_whitespace_around_the_username", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)
		renamed := fmt.Sprintf("admin_user_padded_%d", time.Now().UnixNano())
		padded := " " + renamed + "\t"

		rsp, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(target.UserID), modeliamuser.AdminUserPatchReq{
			Username: &padded,
		})
		require.NoError(t, err)
		require.Equal(t, renamed, rsp.User.Username)
	})

	t.Run("rejects_a_username_longer_than_its_column_keeps", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)
		tooLong := strings.Repeat("a", 51)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(target.UserID), modeliamuser.AdminUserPatchReq{
			Username: &tooLong,
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "username must be at most 50 characters long")
	})
}
