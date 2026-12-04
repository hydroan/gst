package mfa_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydroan/gst/authn"
	"github.com/hydroan/gst/authz/rbac"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/gst"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	modelmfa "github.com/hydroan/gst/internal/modulemodel/mfa"
	serviceiamaccount "github.com/hydroan/gst/internal/moduleservice/iam/account"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/hydroan/gst/middleware"
	"github.com/hydroan/gst/module/iam"
	"github.com/hydroan/gst/module/mfa"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

var baseURL = testutil.BaseURL()

const (
	signupPath  = "/api/signup"
	loginPath   = "/api/login"
	bindPath    = "/api/mfa/totp/bind"
	confirmPath = "/api/mfa/totp/confirm"
	unbindPath  = "/api/mfa/totp/unbind"
	statusPath  = "/api/mfa/totp/status"
)

// totpVerificationBudget is how many second-factor proofs a user may submit to
// login, and separately to unbind, within a window before proofs are refused.
const totpVerificationBudget = 5

// wrongBackupCode is well formed, so it reaches the recovery-code lookup, yet
// matches no generated code with any meaningful probability.
const wrongBackupCode = "2222-2222-2222-2222"

type totpTestAccount struct {
	Username  string
	Password  string
	UserID    string
	SessionID string
}

// clientAddressSeq numbers the client addresses newClientAddress hands out.
// TestMain starts it where the clock stands, so that two runs sharing one
// Redis within the window of a count do not hand out the same ones.
var clientAddressSeq atomic.Int64

// newClientAddress returns an address of a /64 no other call returned. IAM
// counts the failed logins and the signups of an IPv6 client by that prefix,
// so a client at it has those of no other test held against it.
func newClientAddress() string {
	n := clientAddressSeq.Add(1)
	return fmt.Sprintf("2001:db8:%x:%x::1", (n>>16)&0xffff, n&0xffff)
}

// from has the server take the client to be at address: the server of the
// tests trusts its loopback peers to name the client they forward for (see
// TestMain).
func from(address string) httpclient.Option {
	return httpclient.WithHeader(http.Header{"X-Forwarded-For": {address}})
}

func TestMain(m *testing.M) {
	// The loopback peers every test connects from are trusted to forward for
	// a client, so that a test logs in and signs up from an address of its
	// own (see from) rather than share the one the counts of IAM would hold
	// against all of them.
	os.Setenv(config.SERVER_TRUSTED_PROXIES, "127.0.0.1,::1")
	clientAddressSeq.Store(time.Now().UnixNano())
	testutil.Run(m, testutil.Server{
		Database: config.DBMySQL,
		Redis:    true,
		Register: func() {
			iam.Register()
			middleware.RegisterAuth(middleware.IAMSession())
			mfa.Register()
		},
		Seed: seedRootAccount,
	})
}

const rootPassword = "12345678"

// seedRootAccount creates the built-in system root, the only actor the noop
// RBAC grants, so administrative MFA routes have a passing caller to test.
func seedRootAccount() error {
	ctx := context.Background()

	user := &modeliamuser.User{Username: rbac.UserRoot, Status: modeliamuser.UserStatusActive}
	user.ID = rbac.UserRoot
	if err := database.Database[*modeliamuser.User](ctx).Create(user); err != nil {
		return err
	}

	credential, err := serviceiamaccount.NewPasswordCredential(ctx, user.ID, rootPassword, false)
	if err != nil {
		return err
	}
	if err := database.Database[*modeliamaccount.PasswordCredential](ctx).Create(credential); err != nil {
		return err
	}

	return nil
}

func TestTOTPStatus(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_status_user")

	t.Run("not_enabled", func(t *testing.T) {
		resp := requestTOTPStatus(t, account.SessionID)
		rsp := testutil.DecodeResp[*modelmfa.TOTPStatusRsp](t, resp)
		require.Empty(t, rsp.Devices)
		require.False(t, rsp.Enabled)
		testutil.RequireDataFields(t, resp, "enabled")
		assertResponseDataArrayField(t, resp, "devices")
	})

	deviceID, _, backupCodes := bindTOTPDeviceForTest(t, account.SessionID, "test-device-status")

	t.Run("enabled", func(t *testing.T) {
		resp := requestTOTPStatus(t, account.SessionID)
		rsp := testutil.DecodeResp[*modelmfa.TOTPStatusRsp](t, resp)
		require.True(t, rsp.Enabled)
		require.NotEmpty(t, rsp.Devices)
		for _, d := range rsp.Devices {
			require.NotEmpty(t, d.ID)
			require.NotEmpty(t, d.DeviceName)
			require.NotEmpty(t, d.LastUsedAt)
		}
		testutil.RequireDataFields(t, resp, "enabled")
		assertResponseDataArrayField(t, resp, "devices")
	})

	unbindTOTPDeviceWithBackupCode(t, account.SessionID, deviceID, backupCodes[0])

	t.Run("disabled_after_unbind", func(t *testing.T) {
		resp := requestTOTPStatus(t, account.SessionID)
		rsp := testutil.DecodeResp[*modelmfa.TOTPStatusRsp](t, resp)
		require.False(t, rsp.Enabled)
		require.Empty(t, rsp.Devices)
		testutil.RequireDataFields(t, resp, "enabled")
		assertResponseDataArrayField(t, resp, "devices")
	})
}

func TestTOTPBind(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_bind_user")
	cli := mfaSessionClient(t, account.SessionID)

	resp, err := cli.Do(t.Context(), http.MethodPost, bindPath, nil)
	require.NoError(t, err)
	rsp := testutil.DecodeResp[*modelmfa.TOTPBindRsp](t, resp)
	require.NotNil(t, rsp)
	require.NotEmpty(t, rsp.ChallengeID)
	require.NotEmpty(t, rsp.OtpauthURL)
	require.NotEmpty(t, rsp.QRCodeImageDataURL)
	require.Equal(t, gst.FrameworkName, rsp.Issuer)
	require.Equal(t, account.Username, rsp.AccountName)
	require.NotEmpty(t, extractSecretFromOtpauthURL(t, rsp.OtpauthURL))
	testutil.RequireDataFields(t, resp, "qr_code_image_data_url")
}

func TestTOTPConfirm(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_confirm_user")
	challengeID, secret := createTOTPBindingChallenge(t, account.SessionID)
	cli := mfaSessionClient(t, account.SessionID)

	t.Run("refuses_a_request_its_rules_refuse", func(t *testing.T) {
		// The request is refused before the service runs, naming the
		// field, so the challenge is still there for the subtests below.
		code, err := totp.GenerateCode(secret, time.Now())
		require.NoError(t, err)
		for name, tt := range map[string]struct {
			req   modelmfa.TOTPConfirmReq
			field string
		}{
			"without a challenge":          {modelmfa.TOTPConfirmReq{Code: code, DeviceName: "test-device"}, "challenge_id"},
			"a code of the wrong length":   {modelmfa.TOTPConfirmReq{ChallengeID: challengeID, Code: "12345", DeviceName: "test-device"}, "code"},
			"without a device name":        {modelmfa.TOTPConfirmReq{ChallengeID: challengeID, Code: code}, "device_name"},
			"a device name past the limit": {modelmfa.TOTPConfirmReq{ChallengeID: challengeID, Code: code, DeviceName: strings.Repeat("x", 101)}, "device_name"},
		} {
			_, err := cli.Do(t.Context(), http.MethodPost, confirmPath, tt.req)
			rejection := testutil.RequireError(t, err, http.StatusBadRequest)
			require.Len(t, rejection.FieldViolations, 1, name)
			require.Equal(t, tt.field, rejection.FieldViolations[0].Field, name)
		}
	})

	t.Run("invalid_challenge", func(t *testing.T) {
		code, err := totp.GenerateCode(secret, time.Now())
		require.NoError(t, err)
		resp, err := cli.Do(t.Context(), http.MethodPost, confirmPath, modelmfa.TOTPConfirmReq{
			ChallengeID: "missing-challenge",
			Code:        code,
			DeviceName:  "test-device-missing-challenge",
		})
		require.Error(t, err)
		require.Nil(t, resp)
	})

	t.Run("invalid_code_does_not_consume_challenge", func(t *testing.T) {
		code, err := totp.GenerateCode(secret, time.Now())
		require.NoError(t, err)
		invalidCode := "000000"
		if code == invalidCode {
			invalidCode = "000001"
		}
		resp, err := cli.Do(t.Context(), http.MethodPost, confirmPath, modelmfa.TOTPConfirmReq{
			ChallengeID: challengeID,
			Code:        invalidCode,
			DeviceName:  "test-device-2",
		})
		require.Error(t, err)
		require.Nil(t, resp)

		resp, err = cli.Do(t.Context(), http.MethodPost, confirmPath, modelmfa.TOTPConfirmReq{
			ChallengeID: challengeID,
			Code:        code,
			DeviceName:  "test-device",
		})
		require.NoError(t, err)
		rsp := testutil.DecodeResp[*modelmfa.TOTPConfirmRsp](t, resp)
		require.NotEmpty(t, rsp.DeviceID)
		require.NotEmpty(t, rsp.BackupCodes)
		require.Len(t, rsp.BackupCodes, 10)
		for _, bc := range rsp.BackupCodes {
			require.Regexp(t, `^[23456789ABCDEFGHJKLMNPQRSTUVWXYZ]{4}(-[23456789ABCDEFGHJKLMNPQRSTUVWXYZ]{4}){3}$`, bc)
		}
		assertBackupCodeHashesStored(t, rsp.DeviceID, secret, rsp.BackupCodes)
	})

	t.Run("duplicate_challenge", func(t *testing.T) {
		code, err := totp.GenerateCode(secret, time.Now())
		require.NoError(t, err)
		resp, err := cli.Do(t.Context(), http.MethodPost, confirmPath, modelmfa.TOTPConfirmReq{
			ChallengeID: challengeID,
			Code:        code,
			DeviceName:  "test-device-dup",
		})
		require.Error(t, err)
		require.Nil(t, resp)
	})
}

func TestTOTPLogin(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_login_user")
	deviceID, secret, backupCodes := bindTOTPDeviceForTest(t, account.SessionID, "test-device-login")

	t.Run("requires_second_factor", func(t *testing.T) {
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username: account.Username,
			Password: account.Password,
		})
		// A login that submitted no proof is answered with the challenge.
		testutil.RequireError(t, err, http.StatusUnauthorized, authn.SecondFactorRequiredMsg)
	})

	t.Run("wrong_password_stays_generic", func(t *testing.T) {
		// The second-factor gate runs only after the first factor passed, so a
		// wrong password never reveals whether the account is MFA-enrolled.
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username: account.Username,
			Password: "wrong-password",
		})
		rejection := testutil.RequireError(t, err, http.StatusUnauthorized, "invalid username or password")
		require.NotContains(t, rejection.Msg, "second factor")
	})

	t.Run("with_totp_code", func(t *testing.T) {
		// The current period's code was consumed by confirm; take the next one.
		code := nextPeriodTOTPCode(t, secret)
		loginStart := time.Now().UTC().Truncate(time.Millisecond)
		_ = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username: account.Username,
			Password: account.Password,
			TOTPCode: code,
		})

		// The narrowed usage write must actually land: a mistyped column name
		// would leave last_used_at untouched and fail silently otherwise.
		device := getTOTPDeviceForTest(t, deviceID)
		require.NotNil(t, device.LastUsedAt)
		require.False(t, device.LastUsedAt.Before(loginStart),
			"login must refresh last_used_at, got %v before %v", device.LastUsedAt, loginStart)

		// The consumed code cannot log in a second time.
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username: account.Username,
			Password: account.Password,
			TOTPCode: code,
		})
		testutil.RequireError(t, err, http.StatusUnauthorized, "invalid TOTP code")
	})

	t.Run("rejects_conflicting_second_factors", func(t *testing.T) {
		require.NotEmpty(t, backupCodes)
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username:   account.Username,
			Password:   account.Password,
			TOTPCode:   "000000",
			BackupCode: backupCodes[0],
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "provide exactly one second factor")
		assertBackupCodeHashCount(t, deviceID, 10)
	})

	t.Run("with_backup_code", func(t *testing.T) {
		require.Len(t, backupCodes, 10)
		_ = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username:   account.Username,
			Password:   account.Password,
			BackupCode: backupCodes[1],
		})
		assertBackupCodeHashCount(t, deviceID, 9)

		// One-time: the consumed recovery code cannot log in again.
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username:   account.Username,
			Password:   account.Password,
			BackupCode: backupCodes[1],
		})
		testutil.RequireError(t, err, http.StatusUnauthorized, "invalid backup code")
		assertBackupCodeHashCount(t, deviceID, 9)
	})

	t.Run("unenrolled_account_passes_untouched", func(t *testing.T) {
		plain := newTOTPTestAccount(t, "totp_login_unenrolled")
		require.NotEmpty(t, plain.SessionID)
	})

	t.Run("failed_proofs_spend_the_login_budget", func(t *testing.T) {
		// IAM counts these failures too, and refuses the address that
		// fails as often against the account as this budget allows; every
		// attempt here comes from an address of its own, which leaves the
		// second-factor budget as the only gate.
		budgeted := newTOTPTestAccount(t, "totp_login_budget")
		budgetedDeviceID, _, budgetedBackupCodes := bindTOTPDeviceForTest(t, budgeted.SessionID, "test-device-login-budget")
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)

		// A verified proof resets the budget: without the reset, the first
		// failure after it would already be refused.
		for range totpVerificationBudget - 1 {
			failTOTPLoginForTest(t, budgeted)
		}
		_ = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username:   budgeted.Username,
			Password:   budgeted.Password,
			BackupCode: budgetedBackupCodes[0],
		})
		for range totpVerificationBudget {
			failTOTPLoginForTest(t, budgeted)
		}

		// Once the budget is spent even a correct proof is refused, and the
		// refused recovery code stays unspent.
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username:   budgeted.Username,
			Password:   budgeted.Password,
			BackupCode: budgetedBackupCodes[1],
		})
		testutil.RequireError(t, err, http.StatusTooManyRequests, "too many failed verification attempts")
		assertBackupCodeHashCount(t, budgetedDeviceID, 9)

		// The unbind budget is kept apart, so the same code still unbinds.
		_, err = mfaSessionClient(t, budgeted.SessionID).Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID:   budgetedDeviceID,
			BackupCode: budgetedBackupCodes[1],
		})
		require.NoError(t, err)
	})

	t.Run("unreachable_attempt_counter_refuses_without_spending_a_backup_code", func(t *testing.T) {
		outage := newTOTPTestAccount(t, "totp_login_outage")
		outageDeviceID, _, outageBackupCodes := bindTOTPDeviceForTest(t, outage.SessionID, "test-device-login-outage")
		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		login := modeliamaccount.LoginReq{
			Username:   outage.Username,
			Password:   outage.Password,
			BackupCode: outageBackupCodes[0],
		}

		require.NoError(t, gstredis.Close())
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, login)
		require.NoError(t, gstredis.Init())
		testutil.RequireError(t, err, http.StatusInternalServerError, "failed to verify second factor")
		assertBackupCodeHashCount(t, outageDeviceID, 10)

		// With the counter back, the code the outage refused still logs in.
		_ = loginSessionIDFromCookie(t, login)
		assertBackupCodeHashCount(t, outageDeviceID, 9)
	})
}

func TestTOTPUnbind(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_unbind_user")
	deviceID, secret, backupCodes := bindTOTPDeviceForTest(t, account.SessionID, "test-device")
	cli := mfaSessionClient(t, account.SessionID)

	t.Run("missing_fresh_auth", func(t *testing.T) {
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{DeviceID: deviceID})
		testutil.RequireError(t, err, http.StatusBadRequest, "fresh authentication required")
		assertTOTPDeviceActive(t, deviceID)
	})

	t.Run("multiple_verification_methods", func(t *testing.T) {
		require.NotEmpty(t, backupCodes)
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID:   deviceID,
			TOTPCode:   "000000",
			BackupCode: backupCodes[0],
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "provide exactly one verification method")
		assertTOTPDeviceActive(t, deviceID)
		assertBackupCodeHashCount(t, deviceID, 10)
	})

	t.Run("invalid_totp", func(t *testing.T) {
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID: deviceID,
			TOTPCode: "000000",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized, "invalid verification")
		assertTOTPDeviceActive(t, deviceID)
	})

	t.Run("password_is_not_accepted", func(t *testing.T) {
		// The request has no password field; a request carrying only a
		// password counts as carrying no verification method at all.
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, map[string]string{
			"device_id": deviceID,
			"password":  account.Password,
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "fresh authentication required")
		assertTOTPDeviceActive(t, deviceID)
	})

	t.Run("valid_totp", func(t *testing.T) {
		// The current period's code was consumed by confirm inside
		// bindTOTPDeviceForTest, so this request needs the next period's code.
		code := nextPeriodTOTPCode(t, secret)
		resp, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID: deviceID,
			TOTPCode: code,
		})
		require.NoError(t, err)
		rsp := testutil.DecodeResp[*modelmfa.TOTPUnbindRsp](t, resp)
		require.Equal(t, 0, rsp.DeviceCount)
		testutil.RequireDataFields(t, resp, "device_count")
	})

	t.Run("spent_budget_refuses_a_valid_proof_without_consuming_it", func(t *testing.T) {
		spent := newTOTPTestAccount(t, "totp_unbind_budget_spent")
		spentDeviceID, _, spentBackupCodes := bindTOTPDeviceForTest(t, spent.SessionID, "test-device-unbind-budget-spent")
		spentCli := mfaSessionClient(t, spent.SessionID)
		for range totpVerificationBudget {
			failTOTPUnbindForTest(t, spentCli, spentDeviceID)
		}

		_, err := spentCli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID:   spentDeviceID,
			BackupCode: spentBackupCodes[0],
		})
		testutil.RequireError(t, err, http.StatusTooManyRequests, "too many failed verification attempts")
		assertTOTPDeviceActive(t, spentDeviceID)
		assertBackupCodeHashCount(t, spentDeviceID, 10)

		// The login budget is kept apart, so the same code still logs in.
		_ = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username:   spent.Username,
			Password:   spent.Password,
			BackupCode: spentBackupCodes[0],
		})
		assertBackupCodeHashCount(t, spentDeviceID, 9)
	})

	t.Run("verified_proof_resets_the_budget", func(t *testing.T) {
		resetting := newTOTPTestAccount(t, "totp_unbind_budget_reset")
		keptDeviceID, _, resettingBackupCodes := bindTOTPDeviceForTest(t, resetting.SessionID, "test-device-unbind-budget-kept")
		removedDeviceID, _, _ := bindTOTPDeviceForTest(t, resetting.SessionID, "test-device-unbind-budget-removed")
		resettingCli := mfaSessionClient(t, resetting.SessionID)
		for range totpVerificationBudget - 1 {
			failTOTPUnbindForTest(t, resettingCli, keptDeviceID)
		}

		_, err := resettingCli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID:   removedDeviceID,
			BackupCode: resettingBackupCodes[0],
		})
		require.NoError(t, err)

		// Without the reset this failure would be one attempt past the budget
		// and answer 429.
		failTOTPUnbindForTest(t, resettingCli, keptDeviceID)
	})
}

func TestTOTPUnbindWithBackupCode(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_unbind_backup_user")
	keptDeviceID, _, backupCodes := bindTOTPDeviceForTest(t, account.SessionID, "test-device-kept")
	removedDeviceID, _, _ := bindTOTPDeviceForTest(t, account.SessionID, "test-device-removed")
	cli := mfaSessionClient(t, account.SessionID)

	// Recovery codes are matched across all of the user's devices, so a code
	// issued with the kept device can authorize unbinding the other one. The
	// narrowed consumption write must actually remove the hash: a mistyped
	// column name would leave all ten hashes in place and fail silently.
	require.Len(t, backupCodes, 10)
	resp, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
		DeviceID:   removedDeviceID,
		BackupCode: backupCodes[0],
	})
	require.NoError(t, err)
	rsp := testutil.DecodeResp[*modelmfa.TOTPUnbindRsp](t, resp)
	require.Equal(t, 1, rsp.DeviceCount)

	assertBackupCodeHashCount(t, keptDeviceID, 9)

	// A consumed recovery code cannot be replayed for another unbind.
	_, err = cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
		DeviceID:   keptDeviceID,
		BackupCode: backupCodes[0],
	})
	testutil.RequireError(t, err, http.StatusUnauthorized, "invalid verification")
	assertBackupCodeHashCount(t, keptDeviceID, 9)
}

func TestTOTPUnbindErrorContract(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_unbind_contract_user")
	deviceID, secret, _ := bindTOTPDeviceForTest(t, account.SessionID, "test-device-contract")
	cli := mfaSessionClient(t, account.SessionID)

	t.Run("missing_device_id", func(t *testing.T) {
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{TOTPCode: "000000"})
		rejection := testutil.RequireError(t, err, http.StatusBadRequest, "device_id is a required field")
		require.Equal(t, []httpclient.FieldViolation{{Field: "device_id", Description: "device_id is a required field"}}, rejection.FieldViolations)
	})

	t.Run("malformed_totp_code", func(t *testing.T) {
		// A code that is not six digits, too short or holding a letter, is a
		// malformed request, refused naming the field before any credential
		// is judged.
		for _, code := range []string{"12345", "12ab56"} {
			_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{DeviceID: deviceID, TOTPCode: code})
			rejection := testutil.RequireError(t, err, http.StatusBadRequest)
			require.Len(t, rejection.FieldViolations, 1, code)
			require.Equal(t, "totp_code", rejection.FieldViolations[0].Field, code)
		}
		assertTOTPDeviceActive(t, deviceID)
	})

	t.Run("invalid_credential_hides_device_existence", func(t *testing.T) {
		// Credentials are judged before the target lookup: a wrong code with a
		// missing device answers 401, never 404.
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID: "missing-device",
			TOTPCode: "000000",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized, "invalid verification")
	})

	t.Run("device_not_found_with_valid_credential", func(t *testing.T) {
		// A valid code passes fresh auth before the 404; its replay marker is
		// burned, which is the accepted safety trade-off.
		_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID: "missing-device",
			TOTPCode: nextPeriodTOTPCode(t, secret),
		})
		testutil.RequireError(t, err, http.StatusNotFound, "device not found or already unbound")
		assertTOTPDeviceActive(t, deviceID)
	})
}

func TestTOTPAdmin(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_admin_target")
	deviceID, _, _ := bindTOTPDeviceForTest(t, account.SessionID, "test-device-admin")

	rootSessionID := loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
		Username: rbac.UserRoot,
		Password: rootPassword,
	})
	rootCli := mfaSessionClient(t, rootSessionID)
	adminPath := "/api/mfa/admin/users/" + account.UserID + "/totp"

	t.Run("root_reads_target_status", func(t *testing.T) {
		resp, err := rootCli.Do(t.Context(), http.MethodGet, adminPath, nil)
		require.NoError(t, err)
		rsp := testutil.DecodeResp[*modelmfa.AdminTOTPStatusRsp](t, resp)
		require.True(t, rsp.Enabled)
		require.Len(t, rsp.Devices, 1)
		require.Equal(t, deviceID, rsp.Devices[0].ID)
	})

	t.Run("ordinary_user_is_denied", func(t *testing.T) {
		other := newTOTPTestAccount(t, "totp_admin_bystander")
		otherCli := mfaSessionClient(t, other.SessionID)

		_, err := otherCli.Do(t.Context(), http.MethodGet, adminPath, nil)
		testutil.RequireError(t, err, http.StatusForbidden)
		_, err = otherCli.Do(t.Context(), http.MethodDelete, adminPath, nil)
		testutil.RequireError(t, err, http.StatusForbidden)
		assertTOTPDeviceActive(t, deviceID)
	})

	t.Run("root_may_target_itself_through_tenant_api", func(t *testing.T) {
		// EnsureTenantAdmin grants root as an actor, so root may manage any
		// account, including inspecting the root account: system-root actors
		// bypass the target checks entirely.
		resp, err := rootCli.Do(t.Context(), http.MethodGet, "/api/mfa/admin/users/"+rbac.UserRoot+"/totp", nil)
		require.NoError(t, err)
		rsp := testutil.DecodeResp[*modelmfa.AdminTOTPStatusRsp](t, resp)
		require.False(t, rsp.Enabled)
	})

	t.Run("root_resets_enrollment_and_target_logs_in_without_second_factor", func(t *testing.T) {
		resp, err := rootCli.Do(t.Context(), http.MethodDelete, adminPath, nil)
		require.NoError(t, err)
		rsp := testutil.DecodeResp[*modelmfa.AdminTOTPResetRsp](t, resp)
		require.Equal(t, 1, rsp.RemovedDeviceCount)

		devices := make([]*modelmfa.TOTPDevice, 0)
		require.NoError(t, database.Database[*modelmfa.TOTPDevice](context.Background()).
			WithQuery(&modelmfa.TOTPDevice{UserID: account.UserID}).
			List(&devices))
		require.Empty(t, devices, "reset must hard-delete every device row")

		// The rescue closes end to end: the reset account logs in with the
		// first factor alone.
		_ = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username: account.Username,
			Password: account.Password,
		})
	})

	t.Run("reset_without_enrollment_removes_nothing", func(t *testing.T) {
		resp, err := rootCli.Do(t.Context(), http.MethodDelete, adminPath, nil)
		require.NoError(t, err)
		rsp := testutil.DecodeResp[*modelmfa.AdminTOTPResetRsp](t, resp)
		require.Zero(t, rsp.RemovedDeviceCount)
	})

	t.Run("reset_forgets_spent_attempt_budgets", func(t *testing.T) {
		// IAM counts the failed logins below too, and refuses the address
		// that fails as often against the account as the budget allows;
		// every attempt here comes from an address of its own, which leaves
		// the second-factor budget as the gate.
		locked := newTOTPTestAccount(t, "totp_admin_locked_target")
		lockedDeviceID, _, lockedBackupCodes := bindTOTPDeviceForTest(t, locked.SessionID, "test-device-admin-locked")
		lockedCli := mfaSessionClient(t, locked.SessionID)
		for range totpVerificationBudget {
			failTOTPLoginForTest(t, locked)
			failTOTPUnbindForTest(t, lockedCli, lockedDeviceID)
		}

		cli, err := httpclient.New(baseURL, from(newClientAddress()))
		require.NoError(t, err)
		_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
			Username:   locked.Username,
			Password:   locked.Password,
			BackupCode: lockedBackupCodes[0],
		})
		testutil.RequireError(t, err, http.StatusTooManyRequests, "too many failed verification attempts")
		_, err = lockedCli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID:   lockedDeviceID,
			BackupCode: lockedBackupCodes[0],
		})
		testutil.RequireError(t, err, http.StatusTooManyRequests, "too many failed verification attempts")

		_, err = rootCli.Do(t.Context(), http.MethodDelete, "/api/mfa/admin/users/"+locked.UserID+"/totp", nil)
		require.NoError(t, err)

		// Enrolling again right after the rescue must not inherit the lockout
		// the lost factor ran into: the new device logs in and unbinds at once.
		reenrolledSessionID := loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username: locked.Username,
			Password: locked.Password,
		})
		reenrolledDeviceID, reenrolledSecret, reenrolledBackupCodes := bindTOTPDeviceForTest(t, reenrolledSessionID, "test-device-admin-reenrolled")
		_ = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
			Username: locked.Username,
			Password: locked.Password,
			TOTPCode: nextPeriodTOTPCode(t, reenrolledSecret),
		})
		_, err = mfaSessionClient(t, reenrolledSessionID).Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
			DeviceID:   reenrolledDeviceID,
			BackupCode: reenrolledBackupCodes[0],
		})
		require.NoError(t, err)
	})
}

func TestTOTPCrossEndpointReplayProtection(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_replay_user")
	challengeID, secret := createTOTPBindingChallenge(t, account.SessionID)
	cli := mfaSessionClient(t, account.SessionID)

	confirmCode, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)
	confirmRsp, err := cli.Post[modelmfa.TOTPConfirmRsp](t.Context(), confirmPath, modelmfa.TOTPConfirmReq{
		ChallengeID: challengeID,
		Code:        confirmCode,
		DeviceName:  "test-device-replay",
	})
	require.NoError(t, err)
	require.NotEmpty(t, confirmRsp.DeviceID)

	// The replay marker is shared across endpoints: the code consumed by
	// confirm cannot authorize an unbind within its validation window.
	_, err = cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
		DeviceID: confirmRsp.DeviceID,
		TOTPCode: confirmCode,
	})
	testutil.RequireError(t, err, http.StatusUnauthorized, "invalid verification")
	assertTOTPDeviceActive(t, confirmRsp.DeviceID)
}

func TestTOTPConfirmConcurrentDuplicate(t *testing.T) {
	account := newTOTPTestAccount(t, "totp_concurrent_user")
	challengeID, secret := createTOTPBindingChallenge(t, account.SessionID)

	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)

	// Clients are built on the main goroutine because the session helper
	// asserts through t, which must not run on spawned goroutines.
	clients := []*httpclient.Client{
		mfaSessionClient(t, account.SessionID),
		mfaSessionClient(t, account.SessionID),
	}
	results := make([]error, len(clients))
	var wg sync.WaitGroup
	for i, cli := range clients {
		wg.Add(1)
		go func(i int, cli *httpclient.Client) {
			defer wg.Done()
			_, results[i] = cli.Do(t.Context(), http.MethodPost, confirmPath, modelmfa.TOTPConfirmReq{
				ChallengeID: challengeID,
				Code:        code,
				DeviceName:  fmt.Sprintf("test-device-concurrent-%d", i),
			})
		}(i, cli)
	}
	wg.Wait()

	succeeded := 0
	for _, resultErr := range results {
		if resultErr == nil {
			succeeded++
		}
	}
	require.Equal(t, 1, succeeded, "exactly one concurrent confirm must win: %v", results)

	devices := make([]*modelmfa.TOTPDevice, 0)
	require.NoError(t, database.Database[*modelmfa.TOTPDevice](context.Background()).
		WithQuery(&modelmfa.TOTPDevice{UserID: account.UserID}).
		List(&devices))
	require.Len(t, devices, 1)
}

func TestTOTPDeviceUniqueSecretIndex(t *testing.T) {
	ctx := context.Background()
	secret := "UNIQUEINDEXSECRETUNIQUEINDEXSECRETUNIQUEINDEXSECRETA"

	first := &modelmfa.TOTPDevice{
		UserID:     "unique-index-user-1",
		DeviceName: "device-a",
		Secret:     secret,
		IsActive:   true,
	}
	require.NoError(t, database.Database[*modelmfa.TOTPDevice](ctx).Create(first))
	t.Cleanup(func() {
		_ = database.Database[*modelmfa.TOTPDevice](ctx).WithPurge(true).Delete(first)
	})

	duplicate := &modelmfa.TOTPDevice{
		UserID:     "unique-index-user-1",
		DeviceName: "device-b",
		Secret:     secret,
		IsActive:   true,
	}
	require.Error(t, database.Database[*modelmfa.TOTPDevice](ctx).Create(duplicate),
		"binding the same secret twice for one user must hit the unique index")

	otherUser := &modelmfa.TOTPDevice{
		UserID:     "unique-index-user-2",
		DeviceName: "device-c",
		Secret:     secret,
		IsActive:   true,
	}
	require.NoError(t, database.Database[*modelmfa.TOTPDevice](ctx).Create(otherUser),
		"the unique index scopes secrets per user, not globally")
	t.Cleanup(func() {
		_ = database.Database[*modelmfa.TOTPDevice](ctx).WithPurge(true).Delete(otherUser)
	})
}

func newTOTPTestAccount(t *testing.T, prefix string) totpTestAccount {
	t.Helper()

	account := totpTestAccount{
		Username: fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()),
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

	account.SessionID = loginSessionIDFromCookie(t, modeliamaccount.LoginReq{
		Username: account.Username,
		Password: account.Password,
	})
	return account
}

// mfaSessionClient returns a client that presents the given session id.
func mfaSessionClient(t *testing.T, sessionID string) *httpclient.Client {
	t.Helper()

	cli, err := httpclient.New(baseURL, httpclient.WithCookie(&http.Cookie{
		Name:  "session_id",
		Value: sessionID,
	}))
	require.NoError(t, err)
	return cli
}

func requestTOTPStatus(t *testing.T, sessionID string) *httpclient.Envelope {
	t.Helper()

	cli := mfaSessionClient(t, sessionID)
	resp, err := cli.Do(t.Context(), http.MethodGet, statusPath, nil)
	require.NoError(t, err)
	return resp
}

func createTOTPBindingChallenge(t *testing.T, sessionID string) (string, string) {
	t.Helper()

	cli := mfaSessionClient(t, sessionID)
	rsp, err := cli.Post[modelmfa.TOTPBindRsp](t.Context(), bindPath, nil)
	require.NoError(t, err)
	require.NotEmpty(t, rsp.ChallengeID)
	require.NotEmpty(t, rsp.OtpauthURL)
	return rsp.ChallengeID, extractSecretFromOtpauthURL(t, rsp.OtpauthURL)
}

func unbindTOTPDeviceWithBackupCode(t *testing.T, sessionID, deviceID, backupCode string) {
	t.Helper()

	cli := mfaSessionClient(t, sessionID)
	rsp, err := cli.Post[modelmfa.TOTPUnbindRsp](t.Context(), unbindPath, modelmfa.TOTPUnbindReq{
		DeviceID:   deviceID,
		BackupCode: backupCode,
	})
	require.NoError(t, err)
	require.Zero(t, rsp.DeviceCount, "the status fixture unbinds its only device")
}

func loginSessionIDFromCookie(t *testing.T, reqPayload modeliamaccount.LoginReq) string {
	t.Helper()

	cli, err := httpclient.New(baseURL, from(newClientAddress()))
	require.NoError(t, err)

	apiResp, err := cli.Do(t.Context(), http.MethodPost, loginPath, reqPayload)
	require.NoError(t, err)

	rsp := testutil.DecodeResp[modeliamaccount.LoginRsp](t, apiResp)
	require.False(t, rsp.ServerTime.IsZero())
	require.False(t, rsp.Session.ExpiresAt.IsZero())

	var data map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(apiResp.Data, &data), "response data: %s", string(apiResp.Data))
	require.NotContains(t, data, "session_id")

	cookie := apiResp.Cookie("session_id")
	require.NotNil(t, cookie, "session cookie not found")
	require.NotEmpty(t, cookie.Value)
	require.Regexp(t, `^[0-9a-f]{64}$`, cookie.Value)
	return cookie.Value
}

func extractSecretFromOtpauthURL(t *testing.T, otpauthURL string) string {
	t.Helper()

	key, err := otp.NewKeyFromURL(otpauthURL)
	require.NoError(t, err)
	require.NotEmpty(t, key.Secret())

	return key.Secret()
}

func assertBackupCodeHashesStored(t *testing.T, deviceID, secret string, backupCodes []string) {
	t.Helper()

	device := getTOTPDeviceForTest(t, deviceID)
	require.Len(t, device.BackupCodeHashes, len(backupCodes))
	for i, code := range backupCodes {
		normalizedCode := normalizeBackupCodeForTest(code)
		require.NotEqual(t, code, device.BackupCodeHashes[i])
		require.NotEqual(t, normalizedCode, device.BackupCodeHashes[i])
		// Recompute the digest independently: HMAC-SHA256 keyed by the owning
		// device's TOTP secret over the normalized code.
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(normalizedCode))
		require.Equal(t, hex.EncodeToString(mac.Sum(nil)), device.BackupCodeHashes[i])
	}
}

func assertBackupCodeHashCount(t *testing.T, deviceID string, want int) {
	t.Helper()

	device := getTOTPDeviceForTest(t, deviceID)
	require.Len(t, device.BackupCodeHashes, want)
}

func assertTOTPDeviceActive(t *testing.T, deviceID string) {
	t.Helper()

	device := getTOTPDeviceForTest(t, deviceID)
	require.True(t, device.IsActive)
}

func bindTOTPDeviceForTest(t *testing.T, sessionID, deviceName string) (string, string, []string) {
	t.Helper()

	cli := mfaSessionClient(t, sessionID)

	bindRsp, err := cli.Post[modelmfa.TOTPBindRsp](t.Context(), bindPath, nil)
	require.NoError(t, err)
	require.NotEmpty(t, bindRsp.ChallengeID)
	require.NotEmpty(t, bindRsp.OtpauthURL)
	secret := extractSecretFromOtpauthURL(t, bindRsp.OtpauthURL)

	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)

	confirmRsp, err := cli.Post[modelmfa.TOTPConfirmRsp](t.Context(), confirmPath, modelmfa.TOTPConfirmReq{
		ChallengeID: bindRsp.ChallengeID,
		Code:        code,
		DeviceName:  deviceName,
	})
	require.NoError(t, err)
	require.NotEmpty(t, confirmRsp.DeviceID)
	require.NotEmpty(t, confirmRsp.BackupCodes)

	return confirmRsp.DeviceID, secret, confirmRsp.BackupCodes
}

// nextPeriodTOTPCode returns a code from the next TOTP period. Replay
// protection consumes the current period's code at confirm time, so follow-up
// requests inside the same test period need the adjacent code, which
// Validate's default skew of one period still accepts.
func nextPeriodTOTPCode(t *testing.T, secret string) string {
	t.Helper()

	code, err := totp.GenerateCode(secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	return code
}

// failTOTPLoginForTest logs in with the account's correct password and a wrong
// recovery code, spending one attempt from the account's login budget.
func failTOTPLoginForTest(t *testing.T, account totpTestAccount) {
	t.Helper()

	cli, err := httpclient.New(baseURL, from(newClientAddress()))
	require.NoError(t, err)
	_, err = cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
		Username:   account.Username,
		Password:   account.Password,
		BackupCode: wrongBackupCode,
	})
	testutil.RequireError(t, err, http.StatusUnauthorized, "invalid backup code")
}

// failTOTPUnbindForTest asks to unbind deviceID with a wrong recovery code,
// spending one attempt from the session owner's unbind budget.
func failTOTPUnbindForTest(t *testing.T, cli *httpclient.Client, deviceID string) {
	t.Helper()

	_, err := cli.Do(t.Context(), http.MethodPost, unbindPath, modelmfa.TOTPUnbindReq{
		DeviceID:   deviceID,
		BackupCode: wrongBackupCode,
	})
	testutil.RequireError(t, err, http.StatusUnauthorized, "invalid verification")
	assertTOTPDeviceActive(t, deviceID)
}

func getTOTPDeviceForTest(t *testing.T, deviceID string) *modelmfa.TOTPDevice {
	t.Helper()

	device := new(modelmfa.TOTPDevice)
	require.NoError(t, database.Database[*modelmfa.TOTPDevice](context.Background()).Get(device, deviceID))
	return device
}

func normalizeBackupCodeForTest(code string) string {
	code = strings.TrimSpace(code)
	code = strings.ReplaceAll(code, "-", "")
	return strings.ToUpper(code)
}

// assertResponseDataArrayField asserts that the named data field is a JSON
// array and not null, which RequireDataFields alone does not cover.
func assertResponseDataArrayField(t *testing.T, resp *httpclient.Envelope, field string) {
	t.Helper()

	data := responseDataMap(t, resp)
	raw, ok := data[field]
	require.True(t, ok, "response data: %s", string(resp.Data))
	require.NotEqual(t, "null", strings.TrimSpace(string(raw)), "response data: %s", string(resp.Data))
	var values []json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &values), "response data: %s", string(resp.Data))
	require.NotNil(t, values, "response data: %s", string(resp.Data))
}

func responseDataMap(t *testing.T, resp *httpclient.Envelope) map[string]json.RawMessage {
	t.Helper()

	require.NotNil(t, resp)
	var data map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(resp.Data, &data), "response data: %s", string(resp.Data))
	return data
}
