package iam_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/datatypes"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamprofile "github.com/hydroan/gst/internal/modulemodel/iam/profile"
	"github.com/stretchr/testify/require"
)

const profilePath = "/api/iam/profile"

type profileTestAccount struct {
	UserID    string
	Username  string
	Password  string
	SessionID string
}

func TestProfileGet(t *testing.T) {
	account := newProfileTestAccount(t)
	cli := sessionClient(t, account.SessionID)

	rsp, err := cli.Get[modeliamprofile.ProfileGetRsp](t.Context(), profilePath)
	require.NoError(t, err)

	require.Equal(t, account.UserID, rsp.UserID)
	require.Empty(t, rsp.ID)
	require.Empty(t, rsp.DisplayName)
	require.Empty(t, rsp.Avatar)
	require.Empty(t, rsp.Metadata)
	require.Zero(t, profileCountForUser(t, account.UserID))
}

func TestProfilePatch(t *testing.T) {
	account := newProfileTestAccount(t)
	cli := sessionClient(t, account.SessionID)

	t.Run("create_profile", func(t *testing.T) {
		displayName := "Profile Test"
		avatar := "https://example.com/avatar.png"
		metadata := datatypes.JSONMap{
			"locale": "en-US",
			"public": true,
		}

		rsp, err := cli.Patch[modeliamprofile.ProfilePatchRsp](t.Context(), profilePath, &modeliamprofile.ProfilePatchReq{
			DisplayName: &displayName,
			Avatar:      &avatar,
			Metadata:    metadata,
		})
		require.NoError(t, err)

		require.NotEmpty(t, rsp.ID)
		require.Equal(t, account.UserID, rsp.UserID)
		require.Equal(t, displayName, rsp.DisplayName)
		require.Equal(t, avatar, rsp.Avatar)
		require.Equal(t, metadata, rsp.Metadata)
		require.Equal(t, 1, profileCountForUser(t, account.UserID))
	})

	t.Run("patch_only_requested_fields", func(t *testing.T) {
		avatar := "https://example.com/other.png"

		rsp, err := cli.Patch[modeliamprofile.ProfilePatchRsp](t.Context(), profilePath, &modeliamprofile.ProfilePatchReq{
			Avatar: &avatar,
		})
		require.NoError(t, err)

		require.Equal(t, account.UserID, rsp.UserID)
		require.Equal(t, avatar, rsp.Avatar)
		// The fields the request left out keep what they had, which is what
		// makes this a patch rather than a replace.
		require.Equal(t, "Profile Test", rsp.DisplayName)
		require.Equal(t, datatypes.JSONMap{
			"locale": "en-US",
			"public": true,
		}, rsp.Metadata)
	})

	t.Run("replace_metadata", func(t *testing.T) {
		metadata := datatypes.JSONMap{
			"timezone": "UTC",
		}

		rsp, err := cli.Patch[modeliamprofile.ProfilePatchRsp](t.Context(), profilePath, &modeliamprofile.ProfilePatchReq{
			Metadata: metadata,
		})
		require.NoError(t, err)

		require.Equal(t, account.UserID, rsp.UserID)
		require.Equal(t, "Profile Test", rsp.DisplayName)
		require.Equal(t, "https://example.com/other.png", rsp.Avatar)
		require.Equal(t, metadata, rsp.Metadata)
	})

	t.Run("patch_several_fields_at_once", func(t *testing.T) {
		displayName := "Renamed Profile"
		avatar := "https://example.com/third.png"
		metadata := datatypes.JSONMap{
			"locale": "zh-CN",
		}

		_, err := cli.Patch[modeliamprofile.ProfilePatchRsp](t.Context(), profilePath, &modeliamprofile.ProfilePatchReq{
			DisplayName: &displayName,
			Avatar:      &avatar,
			Metadata:    metadata,
		})
		require.NoError(t, err)

		// The patch response echoes the record the handler holds in memory, so
		// the stored row is read back through the profile route instead.
		rsp, err := cli.Get[modeliamprofile.ProfileGetRsp](t.Context(), profilePath)
		require.NoError(t, err)
		require.Equal(t, displayName, rsp.DisplayName)
		require.Equal(t, avatar, rsp.Avatar)
		require.Equal(t, metadata, rsp.Metadata)
		require.Equal(t, 1, profileCountForUser(t, account.UserID))
	})
}

func newProfileTestAccount(t *testing.T) profileTestAccount {
	t.Helper()

	account := profileTestAccount{
		Username: fmt.Sprintf("profile_%d", time.Now().UnixNano()),
		Password: "12345678",
	}

	cli, err := httpclient.New(baseURL, from(newClientAddress()))
	require.NoError(t, err)

	rsp, err := cli.Post[modeliamaccount.SignupRsp](t.Context(), signupPath, modeliamaccount.SignupReq{
		Username:   account.Username,
		Password:   account.Password,
		RePassword: account.Password,
	})
	require.NoError(t, err)
	require.Equal(t, account.Username, rsp.Username)
	require.NotEmpty(t, rsp.UserID)
	require.NotEmpty(t, rsp.Message)
	account.UserID = rsp.UserID

	account.SessionID = profileLoginSession(t, account.Username, account.Password)

	return account
}

func profileLoginSession(t *testing.T, username, password string) string {
	t.Helper()

	cli, err := httpclient.New(baseURL)
	require.NoError(t, err)

	resp, err := cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
	})
	require.NoError(t, err)

	cookie := resp.Cookie("session_id")
	require.NotNil(t, cookie, "session cookie not found")
	require.NotEmpty(t, cookie.Value)
	return cookie.Value
}

func profileCountForUser(t *testing.T, userID string) int {
	t.Helper()

	var total int
	require.NoError(t, database.Database[*modeliamprofile.Profile](context.Background()).
		WithQuery(&modeliamprofile.Profile{UserID: userID}).
		Count(&total))
	return total
}
