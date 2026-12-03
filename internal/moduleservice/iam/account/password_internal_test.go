package serviceiamaccount

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hydroan/gst"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	"github.com/stretchr/testify/require"
)

func TestValidateChangePasswordInput(t *testing.T) {
	tests := []struct {
		name    string
		req     *modeliamaccount.ChangePasswordReq
		wantErr string
	}{
		{
			name: "rejects_empty_old_password",
			req: &modeliamaccount.ChangePasswordReq{
				NewPassword: "12345678",
			},
			wantErr: "old password is required",
		},
		{
			name: "rejects_empty_new_password",
			req: &modeliamaccount.ChangePasswordReq{
				OldPassword: "12345678",
			},
			wantErr: "new password is required",
		},
		{
			name: "rejects_short_new_password",
			req: &modeliamaccount.ChangePasswordReq{
				OldPassword: "12345678",
				NewPassword: "1234567",
			},
			wantErr: "password must be at least 8 characters long",
		},
		{
			name: "accepts_valid_passwords",
			req: &modeliamaccount.ChangePasswordReq{
				OldPassword: "12345678",
				NewPassword: "87654321",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateChangePasswordInput(tt.req)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestValidateResetPasswordInput(t *testing.T) {
	tests := []struct {
		name    string
		req     *modeliamaccount.ResetPasswordReq
		wantErr string
	}{
		{
			name: "rejects_empty_user_id",
			req: &modeliamaccount.ResetPasswordReq{
				NewPassword: "12345678",
			},
			wantErr: "user_id is required",
		},
		{
			name: "rejects_empty_new_password",
			req: &modeliamaccount.ResetPasswordReq{
				UserID: "target-user-id",
			},
			wantErr: "new password is required",
		},
		{
			name: "rejects_short_new_password",
			req: &modeliamaccount.ResetPasswordReq{
				UserID:      "target-user-id",
				NewPassword: "1234567",
			},
			wantErr: "password must be at least 8 characters long",
		},
		{
			name: "accepts_valid_password",
			req: &modeliamaccount.ResetPasswordReq{
				UserID:      "target-user-id",
				NewPassword: "87654321",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateResetPasswordInput(tt.req)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// TestValidateNewAccountPassword pins the bounds of a password, each in the
// unit that binds it: the least is counted in characters, so seven are short
// however many bytes they take, and the most in the bytes bcrypt hashes, so
// fewer characters are long once they take more than that.
func TestValidateNewAccountPassword(t *testing.T) {
	for name, tt := range map[string]struct {
		password string
		wantMsg  string
	}{
		"empty":                                 {"", "new password is required"},
		"seven characters":                      {"1234567", "password must be at least 8 characters long"},
		"seven characters of three bytes":       {strings.Repeat("密", 7), "password must be at least 8 characters long"},
		"eight characters of three bytes":       {strings.Repeat("密", 8), ""},
		"seventy-two bytes":                     {strings.Repeat("a", 72), ""},
		"seventy-three bytes":                   {strings.Repeat("a", 73), "password must be at most 72 bytes long"},
		"twenty-five characters of three bytes": {strings.Repeat("密", 25), "password must be at most 72 bytes long"},
	} {
		t.Run(name, func(t *testing.T) {
			err := validateNewAccountPassword(tt.password)
			if tt.wantMsg == "" {
				require.NoError(t, err)
				return
			}
			var refusal *gst.Error
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, http.StatusBadRequest, refusal.Status())
			require.Equal(t, tt.wantMsg, refusal.Msg())
		})
	}
}
