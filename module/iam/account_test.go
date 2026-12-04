package iam_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/authn"
	"github.com/hydroan/gst/authz/rbac"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/logger"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamsession "github.com/hydroan/gst/internal/modulemodel/iam/session"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	serviceiamaccount "github.com/hydroan/gst/internal/moduleservice/iam/account"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
	"github.com/hydroan/gst/internal/testutil"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/hydroan/gst/testutil/iamtest"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// Column references for the credential fixture writes in the account tests;
// module test code carries no generated Cols vars.
var (
	colCredentialUserID   = gst.NewColumn[*modeliamaccount.PasswordCredential, string]("user_id")
	colMustChangePassword = gst.NewColumn[*modeliamaccount.PasswordCredential, bool]("must_change_password")
)

func TestAccountSignup(t *testing.T) {
	t.Run("signup", func(t *testing.T) {
		email := accountEmail("Acct.Signup")
		user := accountSignupUserWithEmail(t, "acct_signup", "12345678", email)

		require.NotEmpty(t, user.UserID)
		require.NotEmpty(t, user.Username)

		credential := accountRequirePasswordCredential(t, user.UserID)
		require.NoError(t, bcrypt.CompareHashAndPassword([]byte(credential.PasswordHash), []byte(user.Password)))
		require.False(t, credential.MustChangePassword)

		identity := accountRequireEmailIdentity(t, user.UserID)
		require.Equal(t, email, identity.Email)
		require.Equal(t, strings.ToLower(email), identity.NormalizedEmail)
		require.Nil(t, identity.VerifiedAt)
	})

	// A username is held to one rule wherever an account is made: the
	// whitespace around it dropped, there is one, and it holds at most the 50
	// characters its column keeps, counted in characters rather than bytes.
	t.Run("holds_the_username_to_the_rule", func(t *testing.T) {
		unique := strconv.FormatInt(time.Now().UnixNano(), 10)
		longest := strings.Repeat("名", 50-len(unique)) + unique

		rsp, err := accountNewClient(t).Post[modeliamaccount.SignupRsp](t.Context(), signupPath, accountSignupReq(" "+longest+"\t", "12345678", ""))
		require.NoError(t, err)
		require.Equal(t, longest, rsp.Username)

		for _, tt := range []struct {
			username string
			wantMsg  string
		}{
			{"名" + longest, "username must be at most 50 characters long"},
			{" \t ", "username is required"},
		} {
			_, err = accountNewClient(t).Post[modeliamaccount.SignupRsp](t.Context(), signupPath, accountSignupReq(tt.username, "12345678", ""))
			testutil.RequireError(t, err, http.StatusBadRequest, tt.wantMsg)
		}
	})

	// A password is held to its bounds wherever one is set: at least eight
	// characters, and at most the 72 bytes bcrypt hashes.
	t.Run("holds_the_password_to_its_bounds", func(t *testing.T) {
		for password, wantMsg := range map[string]string{
			"1234567":               "password must be at least 8 characters long",
			strings.Repeat("密", 25): "password must be at most 72 bytes long",
		} {
			_, err := accountNewClient(t).Post[modeliamaccount.SignupRsp](t.Context(), signupPath, accountSignupReq(accountNobody(), password, ""))
			testutil.RequireError(t, err, http.StatusBadRequest, wantMsg)
		}
	})

	// An email of nothing but whitespace is none, and another is held to the
	// rule of an address of at most the 191 characters its columns keep. A
	// refused one leaves no account behind.
	t.Run("holds_the_email_to_the_rule", func(t *testing.T) {
		user := accountSignupUserWithEmail(t, "acct_signup_blank_email", "12345678", " \t ")
		accountRequireNoEmailIdentity(t, user.UserID)

		// The 191 are characters, as the columns count them, however many
		// bytes they take.
		for _, longest := range []string{accountAddressOfLength(191, "a"), accountAddressOfLength(191, "名")} {
			user = accountSignupUserWithEmail(t, "acct_signup_longest_email", "12345678", longest)
			require.Equal(t, longest, accountRequireEmailIdentity(t, user.UserID).Email)
		}

		for email, wantMsg := range map[string]string{
			"not-an-address":                 "email must be a valid email address",
			"Sample <user@example.com>":      "email must be a valid email address",
			accountAddressOfLength(192, "a"): "email must be at most 191 characters long",
		} {
			username := accountNobody()
			_, err := accountNewClient(t).Post[modeliamaccount.SignupRsp](t.Context(), signupPath, accountSignupReq(username, "12345678", email))
			testutil.RequireError(t, err, http.StatusBadRequest, wantMsg)
			accountRequireNoUser(t, username)
		}
	})

	// An email another account has is refused with a sentence of its own,
	// whatever case it is written in, and the account is not made.
	t.Run("refuses_an_email_in_use", func(t *testing.T) {
		email := accountEmail("acct.signup.taken")
		accountSignupUserWithEmail(t, "acct_signup_email_owner", "12345678", email)

		username := accountNobody()
		_, err := accountNewClient(t).Post[modeliamaccount.SignupRsp](t.Context(), signupPath, accountSignupReq(username, "12345678", strings.ToUpper(email)))
		testutil.RequireError(t, err, http.StatusConflict, "email is already in use")
		accountRequireNoUser(t, username)
	})

	// The route is public and writes a user at every success, so an address
	// attempts it only so often: thirty times in the hour its first attempt
	// opened, whatever came of them, the addresses of one IPv6 /64 counting
	// as one.
	t.Run("refuses_the_address_past_its_attempts", func(t *testing.T) {
		const attempts = 30

		network := newClientNetwork()
		signup := func(host string, req modeliamaccount.SignupReq) error {
			_, err := accountClientAt(t, network+host).Post[modeliamaccount.SignupRsp](t.Context(), signupPath, req)
			return err
		}
		valid := func() modeliamaccount.SignupReq {
			return modeliamaccount.SignupReq{Username: accountNobody(), Password: "12345678", RePassword: "12345678"}
		}

		// The attempts refused for what they ask count like the one that
		// signs up.
		require.NoError(t, signup("::1", valid()))
		for i := range attempts - 1 {
			err := signup(fmt.Sprintf(":ffff::%x", i+1), modeliamaccount.SignupReq{Username: accountNobody(), Password: "12345678", RePassword: "87654321"})
			testutil.RequireError(t, err, http.StatusBadRequest, "passwords do not match")
		}

		testutil.RequireError(t, signup("::2", valid()), http.StatusTooManyRequests, "too many signup attempts")

		// Nobody at another address is refused.
		accountSignupUser(t, "acct_signup_elsewhere", "12345678")
	})
}

func TestAccountLogin(t *testing.T) {
	t.Run("login", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login", "12345678")
		user.SessionID = accountLoginUser(t, &user, user.Password)

		require.NotEmpty(t, user.SessionID)
		accountRequireUserSessionContains(t, user.UserID, user.SessionID)
	})

	t.Run("returns_authenticated_session", func(t *testing.T) {
		email := accountEmail("Acct.Login")
		user := accountSignupUserWithEmail(t, "acct_login_response", "12345678", email)

		cli := accountNewClient(t)

		rsp, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
		})
		require.NoError(t, err)

		require.False(t, rsp.ServerTime.IsZero())
		require.False(t, rsp.Session.IssuedAt.IsZero())
		require.False(t, rsp.Session.LastSeenAt.IsZero())
		require.False(t, rsp.Session.ExpiresAt.IsZero())
		require.Positive(t, rsp.Session.ExpiresInSeconds)
		require.True(t, rsp.Session.ExpiresAt.After(rsp.ServerTime))
		require.Equal(t, user.UserID, rsp.Principal.UserID)
		require.Equal(t, user.Username, rsp.Principal.Username)
		require.Equal(t, email, rsp.Principal.Email)
		require.False(t, rsp.Principal.MustChangePassword)
	})

	t.Run("sets_session_cookie", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_cookie", "12345678")
		cookie := accountLoginSessionCookieOverHTTPS(t, user.Username, user.Password)

		require.Equal(t, "session_id", cookie.Name)
		require.NotEmpty(t, cookie.Value)
		require.Equal(t, "/", cookie.Path)
		require.True(t, cookie.HttpOnly)
		require.True(t, cookie.Secure)
		require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
		require.Positive(t, cookie.MaxAge)
	})

	t.Run("counts_failed_attempts_and_clears_them_on_success", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_stats", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", user.Username)
		})

		// Every attempt comes from an address of its own, and the account
		// counts them all.
		for i := 1; i <= 3; i++ {
			accountRequireLoginRejected(t, user.Username, "wrong-password")
			require.EqualValues(t, i, serviceiamsession.Store.LoginFailures(t.Context(), "", user.Username))
		}

		sessionID := accountLoginUser(t, &user, user.Password)
		accountRequireUserSessionContains(t, user.UserID, sessionID)

		// Proving the password forgets the attempts that missed it, so a user
		// who eventually gets it right does not stay one attempt from a
		// refusal.
		require.Zero(t, serviceiamsession.Store.LoginFailures(t.Context(), "", user.Username))

		// The same holds for what one address failed against the account:
		// one attempt short of its limit twice over, with a login between,
		// the address is still let in.
		cli := accountNewClient(t)
		for range 2 {
			for range accountLoginFailureLimit - 1 {
				accountRequireLoginRejectedFrom(t, cli, user.Username, "wrong-password")
			}
			_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
				Username: user.Username,
				Password: user.Password,
			})
			require.NoError(t, err)
		}
	})

	// The sentence a failed attempt is refused with is the module's own, and
	// the module registers its translation: a process answering in Chinese
	// refuses the attempt in Chinese.
	t.Run("refuses_in_the_language_of_the_process", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_language", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", user.Username)
		})
		require.NoError(t, i18n.SetLanguage(i18n.Chinese))
		t.Cleanup(func() { require.NoError(t, i18n.SetLanguage(i18n.English)) })

		_, err := accountNewClient(t).Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: "wrong-password",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized, "用户名或密码错误")
	})

	// The count of one address against one account is what makes a password
	// expensive to guess at: without it the only cost of an attempt is the
	// bcrypt comparison, which an attacker is happy to pay a few million
	// times. It refuses the address that failed, and nobody else: an address
	// cannot keep the owner of an account out of it.
	t.Run("refuses_the_address_that_failed_too_often_against_the_account", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_lockout", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", user.Username)
		})

		guesser := accountNewClient(t)
		for range accountLoginFailureLimit {
			accountRequireLoginRejectedFrom(t, guesser, user.Username, "wrong-password")
		}
		// The correct password is refused too: the refusal is about what the
		// address did, not about the credential offered this time.
		accountRequireLoginRejectedFrom(t, guesser, user.Username, user.Password)

		// The attempts past the limit are refused uncounted. Counted, these
		// would reach the total that refuses the account from everywhere, and
		// one address would have locked the owner out.
		for range accountLoginFailureTotal {
			accountRequireLoginRejectedFrom(t, guesser, user.Username, "wrong-password")
		}
		require.EqualValues(t, accountLoginFailureLimit, serviceiamsession.Store.LoginFailures(t.Context(), "", user.Username))

		// The owner logs in from an address of their own, and that login
		// forgives the address that failed nothing.
		require.NotEmpty(t, accountLoginUser(t, &user, user.Password))
		accountRequireLoginRejectedFrom(t, guesser, user.Username, user.Password)
	})

	// The total of an account bounds the guesses spread over many addresses,
	// none of which fails often enough to be refused on its own.
	t.Run("refuses_the_account_everywhere_past_its_failures_from_every_address", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_account_total", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", user.Username)
		})

		for range accountLoginFailureTotal {
			accountRequireLoginRejected(t, user.Username, "wrong-password")
		}
		// An address that never failed is refused the correct password, in
		// the words of a wrong one.
		accountRequireLoginRejected(t, user.Username, user.Password)

		// Clearing the count is what its window running out would do, and
		// the account works again immediately after.
		serviceiamsession.Store.ClearLoginFailures(t.Context(), "", user.Username)
		require.NotEmpty(t, accountLoginUser(t, &user, user.Password))
	})

	// The total of an address bounds the one password tried against many
	// accounts, none of which collects enough failures to be refused itself.
	t.Run("refuses_the_address_past_its_failures_against_every_account", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_address_total", "12345678")
		other := accountSignupUser(t, "acct_login_address_total_other", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", other.Username)
		})

		// The names tried count alike, whether an account stands behind them
		// or not.
		sprayer := accountNewClient(t)
		accountRequireLoginRejectedFrom(t, sprayer, other.Username, "wrong-password")
		nobody := accountNobody()
		accountRequireLoginRejectedFrom(t, sprayer, nobody, "wrong-password")
		for range accountLoginFailureTotal - 2 {
			accountRequireLoginRejectedFrom(t, sprayer, accountNobody(), "wrong-password")
		}
		// A name without an account gets no total of its own: only the
		// counts of the address keep it.
		require.Zero(t, serviceiamsession.Store.LoginFailures(t.Context(), "", nobody))

		// The address is refused whatever it asks for now, the correct
		// password of an account it never tried included, and told so.
		_, err := sprayer.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
		})
		testutil.RequireError(t, err, http.StatusTooManyRequests, "too many failed login attempts")

		// Nobody at another address is.
		require.NotEmpty(t, accountLoginUser(t, &user, user.Password))
	})

	// A login forgets what its address failed against the account it proved,
	// and nothing of what the address failed elsewhere: whoever holds one
	// account could otherwise clear the total of their address at will.
	t.Run("keeps_the_failures_of_an_address_against_other_accounts_when_it_logs_in", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_keeps_total", "12345678")

		cli := accountNewClient(t)
		for range accountLoginFailureTotal - 1 {
			accountRequireLoginRejectedFrom(t, cli, accountNobody(), "wrong-password")
		}
		_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
		})
		require.NoError(t, err)

		// One more failure is the one that refuses the address.
		accountRequireLoginRejectedFrom(t, cli, accountNobody(), "wrong-password")
		_, err = cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
		})
		testutil.RequireError(t, err, http.StatusTooManyRequests)
	})

	// An address refused for one name stops being counted for it, so that
	// hammering at one name, with or without an account behind it, costs the
	// address what its limit against that name is and no more.
	t.Run("counts_an_address_no_further_against_one_name_than_its_limit", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_per_name", "12345678")
		other := accountSignupUser(t, "acct_login_per_name_other", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", other.Username)
		})

		cli := accountNewClient(t)
		nobody := accountNobody()
		for range accountLoginFailureTotal {
			accountRequireLoginRejectedFrom(t, cli, nobody, "wrong-password")
			accountRequireLoginRejectedFrom(t, cli, other.Username, "wrong-password")
		}

		// Twice the limit of one name was counted, short of the total that
		// refuses the address.
		_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
		})
		require.NoError(t, err)
	})

	// The attempts made at an account while it is refused from everywhere
	// are not counted, so its owner, who kept trying the correct password
	// meanwhile, is let in from the same address the moment the account is.
	t.Run("holds_no_attempt_at_a_refused_account_against_its_address", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_refused", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", user.Username)
		})
		for range accountLoginFailureTotal {
			accountRequireLoginRejected(t, user.Username, "wrong-password")
		}

		owner := accountNewClient(t)
		for range accountLoginFailureLimit + 1 {
			accountRequireLoginRejectedFrom(t, owner, user.Username, user.Password)
		}
		require.EqualValues(t, accountLoginFailureTotal, serviceiamsession.Store.LoginFailures(t.Context(), "", user.Username))

		// Clearing the total is what its window running out would do.
		serviceiamsession.Store.ClearLoginFailures(t.Context(), "", user.Username)
		_, err := owner.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
		})
		require.NoError(t, err)
	})

	// An IPv6 client is typically handed a /64 whole and may send from any
	// address of it, so the addresses of one count as one.
	t.Run("counts_an_ipv6_client_by_its_64", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_ipv6", "12345678")
		t.Cleanup(func() {
			serviceiamsession.Store.ClearLoginFailures(context.Background(), "", user.Username)
		})

		network := newClientNetwork()
		for i := range accountLoginFailureLimit {
			accountRequireLoginRejectedFrom(t, accountClientAt(t, fmt.Sprintf("%s:ffff::%x", network, i+1)), user.Username, "wrong-password")
		}
		accountRequireLoginRejectedFrom(t, accountClientAt(t, network+"::1"), user.Username, user.Password)

		// An address of another /64 is another client.
		require.NotEmpty(t, accountLoginUser(t, &user, user.Password))
	})

	// The whitespace around a username is dropped at login, as where the
	// account was made.
	t.Run("drops_the_whitespace_around_the_username", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_padded", "12345678")
		_, sessionID := accountLoginClient(t, " "+user.Username+"\t", user.Password)
		require.NotEmpty(t, sessionID)
	})

	// A disabled or locked account is told so only to whoever proves its
	// password. Anyone else gets the reply every failed attempt gets, and the
	// attempt counts as one, so a name and a guess tell nothing of the account.
	t.Run("tells_the_status_only_to_whoever_proves_the_password", func(t *testing.T) {
		user := accountSignupUser(t, "acct_login_status", "12345678")
		stored := userLoadByUsername(t, user.Username)

		for status, wantMsg := range map[modeliamuser.UserStatus]string{
			modeliamuser.UserStatusInactive: "account disabled",
			modeliamuser.UserStatusLocked:   "account locked",
		} {
			stored.Status = status
			require.NoError(t, database.Database[*modeliamuser.User](t.Context()).WithoutHook().WithSelect(colUsername, colUserStatus).Update(stored))

			accountRequireLoginRejected(t, user.Username, "wrong-password")
			_, err := accountNewClient(t).Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
				Username: user.Username,
				Password: user.Password,
			})
			testutil.RequireError(t, err, http.StatusForbidden, wantMsg)
		}
		require.Equal(t, int64(2), serviceiamsession.Store.LoginFailures(t.Context(), "", user.Username))
	})
}

// The limits IAM ships with, which the tests run under: a failed login is
// counted from one address against one account up to the first, and against
// an account from every address, and from an address against every account,
// up to the second.
const (
	accountLoginFailureLimit = 5
	accountLoginFailureTotal = 20
)

// accountNobody returns a username no account has.
func accountNobody() string {
	return fmt.Sprintf("acct_nobody_%d", time.Now().UnixNano())
}

// accountRequireLoginRejected asserts a login attempt from an address of its
// own is refused (see accountRequireLoginRejectedFrom).
func accountRequireLoginRejected(t *testing.T, username, password string) {
	t.Helper()

	accountRequireLoginRejectedFrom(t, accountNewClient(t), username, password)
}

// accountRequireLoginRejectedFrom asserts a login attempt through cli, from
// the address cli is at, is refused, and refused with the one reply every
// failed attempt gets.
//
// The reply is asserted rather than assumed: a refusal that announced what it
// is for would let anyone tell an account that exists from one that does not
// by failing against a guess.
func accountRequireLoginRejectedFrom(t *testing.T, cli *httpclient.Client, username, password string) {
	t.Helper()

	_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
	})
	testutil.RequireError(t, err, http.StatusUnauthorized, "invalid username or password")
}

// TestAccountSeededCredentialLogsIn covers NewPasswordCredential, the way a
// project writes the password of an account it seeds: a user row written
// through the database chain beside the credential it returns logs in with
// that password and no other, and the must-change flag the credential was
// created with reaches the principal.
func TestAccountSeededCredentialLogsIn(t *testing.T) {
	ctx := context.Background()
	username := fmt.Sprintf("acct_seeded_%d", time.Now().UnixNano())
	user := &modeliamuser.User{Username: username, Status: modeliamuser.UserStatusActive}
	require.NoError(t, database.Database[*modeliamuser.User](ctx).Create(user))
	credential, err := serviceiamaccount.NewPasswordCredential(ctx, user.ID, "12345678", true)
	require.NoError(t, err)
	require.NoError(t, database.Database[*modeliamaccount.PasswordCredential](ctx).Create(credential))

	cli := accountNewClient(t)
	rsp, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{Username: username, Password: "12345678"})
	require.NoError(t, err)
	require.Equal(t, user.ID, rsp.Principal.UserID)
	require.True(t, rsp.Principal.MustChangePassword, "the flag the credential was created with has to reach the principal")

	accountRequireLoginRejected(t, username, "87654321")
}

// TestAccountCreateAccount covers CreateAccount, the way a project writes a
// baseline account, and iamtest.Login, the way a project's tests log one in.
func TestAccountCreateAccount(t *testing.T) {
	ctx := context.Background()

	// The user row gets its id on insert, the account logs in with the
	// password written and no other, the must-change flag the credential was
	// created with reaches the principal, and a nil user is refused.
	t.Run("logs_in", func(t *testing.T) {
		username := fmt.Sprintf("acct_created_%d", time.Now().UnixNano())
		user := &modeliamuser.User{Username: username, Status: modeliamuser.UserStatusActive}
		require.NoError(t, serviceiamaccount.CreateAccount(ctx, user, "12345678", true))
		require.NotEmpty(t, user.ID, "the insert has to hand the id back")

		account := iamtest.Login(t, modeliamaccount.LoginReq{Username: username, Password: "12345678"})
		require.Equal(t, user.ID, account.UserID)
		require.Equal(t, username, account.Username)
		require.NotEmpty(t, account.SessionID)
		rsp, err := accountNewClient(t).Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{Username: username, Password: "12345678"})
		require.NoError(t, err)
		require.True(t, rsp.Principal.MustChangePassword, "the flag the credential was created with has to reach the principal")

		accountRequireLoginRejected(t, username, "87654321")
		require.Error(t, serviceiamaccount.CreateAccount(ctx, nil, "12345678", false))
	})

	// The username is held to the rule a signup's is: written without the
	// whitespace around it, and refused when none is left or it holds more
	// than the 50 characters its column keeps.
	t.Run("holds_the_username_to_the_rule", func(t *testing.T) {
		username := fmt.Sprintf("acct_created_padded_%d", time.Now().UnixNano())
		user := &modeliamuser.User{Username: " " + username + "\t", Status: modeliamuser.UserStatusActive}
		require.NoError(t, serviceiamaccount.CreateAccount(ctx, user, "12345678", false))
		require.Equal(t, username, user.Username)
		require.Equal(t, user.ID, userLoadByUsername(t, username).ID)

		for _, tt := range []struct {
			username string
			wantMsg  string
		}{
			{" \t ", "username is required"},
			{strings.Repeat("a", 51), "username must be at most 50 characters long"},
		} {
			var refusal *gst.Error
			require.ErrorAs(t, serviceiamaccount.CreateAccount(ctx, &modeliamuser.User{Username: tt.username}, "12345678", false), &refusal)
			require.Equal(t, http.StatusBadRequest, refusal.Status())
			require.Equal(t, tt.wantMsg, refusal.Msg())
		}
	})
}

func TestAccountLogout(t *testing.T) {
	user := accountSignupUser(t, "acct_logout", "12345678")
	user.SessionID = accountLoginUser(t, &user, user.Password)
	accountRequireUserSessionContains(t, user.UserID, user.SessionID)

	t.Run("logout", func(t *testing.T) {
		cli := accountSessionClient(t, user.SessionID)

		rsp, err := cli.Post[modeliamaccount.LogoutRsp](t.Context(), logoutPath, nil)
		require.NoError(t, err)
		require.NotEmpty(t, rsp.Msg)

		accountRequireSessionNotFound(t, user.SessionID)
		accountRequireUserSessionNotContains(t, user.UserID, user.SessionID)
	})

	t.Run("unauthorized_after_logout", func(t *testing.T) {
		cli := accountSessionClient(t, user.SessionID)

		_, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		testutil.RequireError(t, err, http.StatusUnauthorized)
	})

	t.Run("login_again", func(t *testing.T) {
		user.SessionID = accountLoginUser(t, &user, user.Password)
		require.NotEmpty(t, user.SessionID)
	})

	t.Run("returns_error_when_session_index_delete_fails", func(t *testing.T) {
		brokenIndexUser := accountSignupUser(t, "acct_logout_broken_index", "12345678")
		brokenIndexUser.SessionID = accountLoginUser(t, &brokenIndexUser, brokenIndexUser.Password)

		userSessionKey := accountUserSessionIndexKey(t, brokenIndexUser.UserID)
		// This case deliberately corrupts the user session index below. Repair
		// it afterwards: a string left where a zset belongs makes every later
		// read of that key fail, and nothing else clears it.
		t.Cleanup(func() {
			require.NoError(t, gstredis.Del(context.Background(), userSessionKey))
			require.NoError(t, serviceiamsession.Store.DropSessionIndexes(context.Background(), "", brokenIndexUser.SessionID))
			_, _ = serviceiamsession.Store.DeleteSession(context.Background(), brokenIndexUser.SessionID)
			_ = serviceiamsession.Store.DeleteUserSessions(context.Background(), brokenIndexUser.UserID)
		})

		require.NoError(t, gstredis.Del(t.Context(), userSessionKey))
		require.NoError(t, gstredis.Set(t.Context(), userSessionKey, "not-a-zset", time.Hour))

		cli := accountSessionClient(t, brokenIndexUser.SessionID)

		_, err := cli.Post[modeliamaccount.LogoutRsp](t.Context(), logoutPath, nil)
		testutil.RequireError(t, err, http.StatusInternalServerError, "failed to log out")
	})
}

func TestAccountLoginSecondFactorVerifier(t *testing.T) {
	t.Cleanup(func() { authn.SetLoginSecondFactorVerifier(nil) })

	user := accountSignupUser(t, "acct_login_verifier", "12345678")

	var mu sync.Mutex
	var allow bool
	var gotUserID string
	var gotFactor authn.LoginSecondFactor
	authn.SetLoginSecondFactorVerifier(func(_ *gst.ServiceContext, userID string, factor authn.LoginSecondFactor) error {
		mu.Lock()
		defer mu.Unlock()
		gotUserID = userID
		gotFactor = factor
		if allow {
			return nil
		}
		return gst.NewError(http.StatusUnauthorized, authn.SecondFactorRequiredMsg)
	})

	t.Run("verifier_rejection_blocks_login", func(t *testing.T) {
		cli := accountNewClient(t)

		_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: user.Password,
			TOTPCode: "654321",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized, authn.SecondFactorRequiredMsg)

		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, user.UserID, gotUserID)
		require.Equal(t, authn.LoginSecondFactor{TOTPCode: "654321"}, gotFactor)
	})

	t.Run("verifier_runs_only_after_first_factor_passed", func(t *testing.T) {
		mu.Lock()
		gotUserID = ""
		mu.Unlock()

		cli := accountNewClient(t)
		_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: "wrong-password",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized)

		mu.Lock()
		defer mu.Unlock()
		require.Empty(t, gotUserID)
	})

	t.Run("verifier_pass_allows_login", func(t *testing.T) {
		mu.Lock()
		allow = true
		mu.Unlock()

		user.SessionID = accountLoginUser(t, &user, user.Password)
		require.NotEmpty(t, user.SessionID)
	})
}

func TestAccountLoginObservers(t *testing.T) {
	var mu sync.Mutex
	var events []authn.LoginEvent
	remove := authn.AddLoginObserver(func(_ *gst.ServiceContext, event authn.LoginEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	})
	t.Cleanup(remove)

	takeEvents := func() []authn.LoginEvent {
		mu.Lock()
		defer mu.Unlock()
		taken := events
		events = nil
		return taken
	}

	user := accountSignupUser(t, "acct_login_observer", "12345678")

	t.Run("successful_login_notifies_succeeded", func(t *testing.T) {
		takeEvents()

		user.SessionID = accountLoginUser(t, &user, user.Password)

		got := takeEvents()
		require.Len(t, got, 1)
		event := got[0]
		require.Equal(t, authn.LoginEventSucceeded, event.Kind)
		require.Equal(t, user.UserID, event.UserID)
		require.Equal(t, user.Username, event.Username)
		require.NotEmpty(t, event.ClientIP)
		require.False(t, event.At.IsZero())
		require.Equal(t, time.UTC, event.At.Location())
	})

	t.Run("failed_password_notifies_failed_with_resolved_user", func(t *testing.T) {
		takeEvents()

		cli := accountNewClient(t)
		_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: user.Username,
			Password: "wrong-password",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized)

		got := takeEvents()
		require.Len(t, got, 1)
		event := got[0]
		require.Equal(t, authn.LoginEventFailed, event.Kind)
		require.Equal(t, user.UserID, event.UserID)
		require.Equal(t, user.Username, event.Username)
	})

	t.Run("unknown_username_notifies_failed_without_user_id", func(t *testing.T) {
		takeEvents()

		cli := accountNewClient(t)
		_, err := cli.Post[modeliamaccount.LoginRsp](t.Context(), loginPath, modeliamaccount.LoginReq{
			Username: "acct_login_observer_missing",
			Password: "12345678",
		})
		testutil.RequireError(t, err, http.StatusUnauthorized)

		got := takeEvents()
		require.Len(t, got, 1)
		require.Equal(t, authn.LoginEventFailed, got[0].Kind)
		require.Empty(t, got[0].UserID)
		require.Equal(t, "acct_login_observer_missing", got[0].Username)
	})

	t.Run("logout_notifies_logged_out", func(t *testing.T) {
		user.SessionID = accountLoginUser(t, &user, user.Password)
		takeEvents()

		cli := accountSessionClient(t, user.SessionID)
		_, err := cli.Post[modeliamaccount.LogoutRsp](t.Context(), logoutPath, nil)
		require.NoError(t, err)

		got := takeEvents()
		require.Len(t, got, 1)
		event := got[0]
		require.Equal(t, authn.LoginEventLoggedOut, event.Kind)
		require.Equal(t, user.UserID, event.UserID)
		require.Equal(t, user.Username, event.Username)
	})
}

func TestAccountChangePassword(t *testing.T) {
	user := accountSignupUser(t, "acct_changepwd", "12345678")
	newPassword := "123456789"
	user.SessionID = accountLoginUser(t, &user, user.Password)
	otherSessionID := accountLoginUser(t, &user, user.Password)
	accountRequireUserSessionContains(t, user.UserID, user.SessionID)
	accountRequireUserSessionContains(t, user.UserID, otherSessionID)

	t.Run("rejects_empty_old_password", func(t *testing.T) {
		invalidUser := accountSignupUser(t, "acct_changepwd_empty_old", "12345678")
		invalidUser.SessionID = accountLoginUser(t, &invalidUser, invalidUser.Password)

		cli := accountSessionClient(t, invalidUser.SessionID)

		_, err := cli.Post[modeliamaccount.ChangePasswordRsp](t.Context(), changepasswordPath, modeliamaccount.ChangePasswordReq{
			OldPassword: "",
			NewPassword: newPassword,
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "old password is required")
	})

	t.Run("rejects_empty_new_password", func(t *testing.T) {
		invalidUser := accountSignupUser(t, "acct_changepwd_empty_new", "12345678")
		invalidUser.SessionID = accountLoginUser(t, &invalidUser, invalidUser.Password)

		cli := accountSessionClient(t, invalidUser.SessionID)

		_, err := cli.Post[modeliamaccount.ChangePasswordRsp](t.Context(), changepasswordPath, modeliamaccount.ChangePasswordReq{
			OldPassword: invalidUser.Password,
			NewPassword: "",
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "new password is required")
	})

	t.Run("rejects_short_new_password", func(t *testing.T) {
		invalidUser := accountSignupUser(t, "acct_changepwd_short_new", "12345678")
		invalidUser.SessionID = accountLoginUser(t, &invalidUser, invalidUser.Password)

		cli := accountSessionClient(t, invalidUser.SessionID)

		_, err := cli.Post[modeliamaccount.ChangePasswordRsp](t.Context(), changepasswordPath, modeliamaccount.ChangePasswordReq{
			OldPassword: invalidUser.Password,
			NewPassword: "1234567",
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "password must be at least 8 characters long")
	})

	t.Run("succeeds_when_current_session_snapshot_is_unreadable", func(t *testing.T) {
		syncFailUser := accountSignupUser(t, "acct_changepwd_sync_fail", "12345678")
		syncFailUser.SessionID = accountLoginUser(t, &syncFailUser, syncFailUser.Password)
		syncFailPassword := "syncpass9"

		session, err := serviceiamsession.Store.LoadSession(t.Context(), syncFailUser.SessionID)
		require.NoError(t, err)

		credential := accountRequirePasswordCredential(t, syncFailUser.UserID)
		credential.MustChangePassword = true
		require.NoError(t, database.Database[*modeliamaccount.PasswordCredential](context.Background()).
			WithoutHook().
			WithSelect(colCredentialUserID, colMustChangePassword).
			Update(credential))

		serviceCtx := accountNewServiceContext(
			serviceiamsession.WithCurrentSession(t.Context(), syncFailUser.SessionID, session),
			http.MethodPost,
			"/api/iam/change-password",
			syncFailUser.SessionID,
			apiaction.Create,
		)
		require.NoError(t, gstredis.Set(t.Context(), accountSessionDataKey(t, syncFailUser.SessionID), "not-a-session", time.Hour))

		svc := &serviceiamaccount.ChangePasswordService{}
		svc.Logger = logger.Fallback("service")

		resp, err := svc.Create(serviceCtx, &modeliamaccount.ChangePasswordReq{
			OldPassword: syncFailUser.Password,
			NewPassword: syncFailPassword,
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotEmpty(t, resp.Msg)

		changed := accountRequirePasswordCredential(t, syncFailUser.UserID)
		require.NoError(t, bcrypt.CompareHashAndPassword([]byte(changed.PasswordHash), []byte(syncFailPassword)))
		require.False(t, changed.MustChangePassword)
	})

	// The password is written before any session is revoked, so a revoke that
	// fails reports a password that did change. The reverse order would report
	// the same failure for a password that had not changed at all, having
	// already logged the user out of the devices it was changing it for.
	t.Run("keeps_new_password_when_revoking_other_sessions_fails", func(t *testing.T) {
		revokeFailUser := accountSignupUser(t, "acct_changepwd_revoke_fail", "12345678")
		revokeFailUser.SessionID = accountLoginUser(t, &revokeFailUser, revokeFailUser.Password)
		revokeFailOtherSessionID := accountLoginUser(t, &revokeFailUser, revokeFailUser.Password)
		revokeFailPassword := "revokepass9"

		session, err := serviceiamsession.Store.LoadSession(t.Context(), revokeFailUser.SessionID)
		require.NoError(t, err)

		// The other session's snapshot is left unreadable, which is what the
		// revoke below trips over. The current session is skipped by the revoke,
		// so it has to be a different one for this to reach the failure at all.
		otherSessionKey := accountSessionDataKey(t, revokeFailOtherSessionID)
		require.NoError(t, gstredis.Set(t.Context(), otherSessionKey, "not-a-session", time.Hour))
		// Only this user's wreckage is cleared. The subtests around this one
		// share a session of their own, so purging the store would take theirs
		// with it.
		t.Cleanup(func() {
			require.NoError(t, gstredis.Del(context.Background(), otherSessionKey))
			require.NoError(t, serviceiamsession.Store.DropSessionIndexes(context.Background(), revokeFailUser.UserID, revokeFailOtherSessionID))
			require.NoError(t, serviceiamsession.Store.DeleteUserSessions(context.Background(), revokeFailUser.UserID))
		})

		serviceCtx := accountNewServiceContext(
			serviceiamsession.WithCurrentSession(t.Context(), revokeFailUser.SessionID, session),
			http.MethodPost,
			"/api/iam/change-password",
			revokeFailUser.SessionID,
			apiaction.Create,
		)
		svc := &serviceiamaccount.ChangePasswordService{}
		svc.Logger = logger.Fallback("service")

		_, err = svc.Create(serviceCtx, &modeliamaccount.ChangePasswordReq{
			OldPassword: revokeFailUser.Password,
			NewPassword: revokeFailPassword,
		})
		require.Error(t, err)

		var serviceErr *gst.Error
		require.True(t, errors.As(err, &serviceErr))
		require.Equal(t, http.StatusInternalServerError, serviceErr.Status())

		changed := accountRequirePasswordCredential(t, revokeFailUser.UserID)
		require.NoError(t, bcrypt.CompareHashAndPassword([]byte(changed.PasswordHash), []byte(revokeFailPassword)))
	})

	t.Run("change_password", func(t *testing.T) {
		cli := accountSessionClient(t, user.SessionID)

		rsp, err := cli.Post[modeliamaccount.ChangePasswordRsp](t.Context(), changepasswordPath, modeliamaccount.ChangePasswordReq{
			OldPassword: user.Password,
			NewPassword: newPassword,
		})
		require.NoError(t, err)
		require.NotEmpty(t, rsp.Msg)
	})

	t.Run("keeps_current_session_and_revokes_other_sessions", func(t *testing.T) {
		accountRequireUserSessionContains(t, user.UserID, user.SessionID)
		accountRequireSessionNotFound(t, otherSessionID)
		accountRequireUserSessionNotContains(t, user.UserID, otherSessionID)
	})

	t.Run("login_with_new_password", func(t *testing.T) {
		user.SessionID = accountLoginUser(t, &user, newPassword)
		require.NotEmpty(t, user.SessionID)
	})

	t.Run("user_status_forbidden_without_admin_permission", func(t *testing.T) {
		cli := accountSessionClient(t, user.SessionID)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(user.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})
}

func TestAccountResetPassword(t *testing.T) {
	actor := accountSignupUser(t, "acct_reset_actor", "12345678")
	actor.SessionID = accountLoginUser(t, &actor, actor.Password)
	rootSessionID := accountLoginRoot(t)

	victim := accountSignupUser(t, "acct_reset_victim", "87654321")
	resetPass := "resetpass9"
	finalPass := "finalpass9"
	victimSessionBeforeReset := ""
	victimSessionAfterReset := ""

	t.Run("forbidden_without_admin_permission", func(t *testing.T) {
		cli := accountSessionClient(t, actor.SessionID)

		_, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      victim.UserID,
			NewPassword: resetPass,
		})
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})

	t.Run("victim_login_before_reset", func(t *testing.T) {
		victimSessionBeforeReset = accountLoginUser(t, &victim, victim.Password)
		require.NotEmpty(t, victimSessionBeforeReset)
		accountRequireUserSessionContains(t, victim.UserID, victimSessionBeforeReset)
	})

	t.Run("rejects_empty_target_user_id", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      "",
			NewPassword: resetPass,
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "user_id is required")
	})

	t.Run("rejects_empty_new_password", func(t *testing.T) {
		invalidVictim := accountSignupUser(t, "acct_reset_empty_new", "87654321")

		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      invalidVictim.UserID,
			NewPassword: "",
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "new password is required")
	})

	t.Run("rejects_short_new_password", func(t *testing.T) {
		invalidVictim := accountSignupUser(t, "acct_reset_short_new", "87654321")

		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      invalidVictim.UserID,
			NewPassword: "1234567",
		})
		testutil.RequireError(t, err, http.StatusBadRequest, "password must be at least 8 characters long")
	})

	t.Run("missing_target_returns_not_found", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      "missing-reset-password-target",
			NewPassword: resetPass,
		})
		testutil.RequireError(t, err, http.StatusNotFound, "user not found")
	})

	t.Run("returns_error_when_session_revoke_fails", func(t *testing.T) {
		brokenIndexVictim := accountSignupUser(t, "acct_reset_broken_index", "87654321")
		brokenSessionID := accountLoginUser(t, &brokenIndexVictim, brokenIndexVictim.Password)

		userSessionKey := accountUserSessionIndexKey(t, brokenIndexVictim.UserID)
		// See the note in TestAccountLogout: the corrupted index has to be
		// repaired here, nothing else clears it.
		t.Cleanup(func() {
			require.NoError(t, gstredis.Del(context.Background(), userSessionKey))
			require.NoError(t, serviceiamsession.Store.DropSessionIndexes(context.Background(), "", brokenSessionID))
			_, _ = serviceiamsession.Store.DeleteSession(context.Background(), brokenSessionID)
			_ = serviceiamsession.Store.DeleteUserSessions(context.Background(), brokenIndexVictim.UserID)
		})

		require.NoError(t, gstredis.Del(t.Context(), userSessionKey))
		require.NoError(t, gstredis.Set(t.Context(), userSessionKey, "not-a-zset", time.Hour))

		cli := accountSessionClient(t, rootSessionID)

		_, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      brokenIndexVictim.UserID,
			NewPassword: resetPass,
		})
		testutil.RequireError(t, err, http.StatusInternalServerError, "failed to revoke user sessions")
	})

	t.Run("reset_success", func(t *testing.T) {
		cli := accountSessionClient(t, rootSessionID)

		rsp, err := cli.Post[modeliamaccount.ResetPasswordRsp](t.Context(), resetpasswordPath, modeliamaccount.ResetPasswordReq{
			UserID:      victim.UserID,
			NewPassword: resetPass,
		})
		require.NoError(t, err)
		require.NotEmpty(t, rsp.Msg)
	})

	t.Run("victim_session_invalid_after_reset", func(t *testing.T) {
		accountRequireSessionNotFound(t, victimSessionBeforeReset)
		accountRequireUserSessionNotContains(t, victim.UserID, victimSessionBeforeReset)

		cli := accountSessionClient(t, victimSessionBeforeReset)

		_, err := cli.Get[modeliamsession.CurrentGetRsp](t.Context(), currentPath)
		testutil.RequireError(t, err, http.StatusUnauthorized)
	})

	t.Run("victim_login_after_reset", func(t *testing.T) {
		victimSessionAfterReset = accountLoginUser(t, &victim, resetPass)
		require.NotEmpty(t, victimSessionAfterReset)
	})

	t.Run("must_change_password_blocks_admin_user_patch", func(t *testing.T) {
		cli := accountSessionClient(t, victimSessionAfterReset)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
		testutil.RequireError(t, err, http.StatusForbidden, "password change required")
	})

	t.Run("victim_change_password", func(t *testing.T) {
		cli := accountSessionClient(t, victimSessionAfterReset)

		rsp, err := cli.Post[modeliamaccount.ChangePasswordRsp](t.Context(), changepasswordPath, modeliamaccount.ChangePasswordReq{
			OldPassword: resetPass,
			NewPassword: finalPass,
		})
		require.NoError(t, err)
		require.NotEmpty(t, rsp.Msg)
	})

	t.Run("victim_account_status_forbidden_without_admin_permission_after_change_password", func(t *testing.T) {
		cli := accountSessionClient(t, victimSessionAfterReset)

		_, err := cli.Patch[modeliamuser.AdminUserPatchRsp](t.Context(), adminUserPath(victim.UserID), modeliamuser.AdminUserPatchReq{Status: new(modeliamuser.UserStatusActive)})
		testutil.RequireError(t, err, http.StatusForbidden, "permission denied")
	})
}

type accountTestUser struct {
	UserID    string
	Username  string
	Password  string
	Email     string
	SessionID string
}

const accountTestUserAgent = "gst-account-test"

func accountSignupUser(t *testing.T, prefix, password string) accountTestUser {
	t.Helper()

	return accountSignupUserWithEmail(t, prefix, password, "")
}

func accountSignupUserWithEmail(t *testing.T, prefix, password, email string) accountTestUser {
	t.Helper()

	user := accountTestUser{
		Username: fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()),
		Password: password,
		Email:    email,
	}

	cli := accountNewClient(t)

	rsp, err := cli.Post[modeliamaccount.SignupRsp](t.Context(), signupPath, modeliamaccount.SignupReq{
		Username:   user.Username,
		Password:   user.Password,
		RePassword: user.Password,
		Email:      user.Email,
	})
	require.NoError(t, err)
	require.Equal(t, user.Username, rsp.Username)
	require.NotEmpty(t, rsp.UserID)
	require.NotEmpty(t, rsp.Message)
	user.UserID = rsp.UserID

	return user
}

// accountSignupReq returns the signup of username with password, typed the
// same both times, and email.
func accountSignupReq(username, password, email string) modeliamaccount.SignupReq {
	return modeliamaccount.SignupReq{Username: username, Password: password, RePassword: password, Email: email}
}

// accountEmail returns an address no other call returns, local and a number
// at a domain written in capitals: the address an identity keeps as it was
// sent and the one it is looked up by tell apart.
func accountEmail(local string) string {
	return fmt.Sprintf("%s.%d@Example.COM", local, time.Now().UnixNano())
}

// accountAddressOfLength returns an address of length characters, for a
// length from 134 to 196, that no other call returns: a local part of 64
// characters, letter repeated up to a number, and a domain of labels of at
// most the 63 characters a label holds.
func accountAddressOfLength(length int, letter string) string {
	unique := strconv.FormatInt(time.Now().UnixNano(), 10)
	local := strings.Repeat(letter, 64-len(unique)) + unique
	return local + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", length-133) + ".com"
}

// accountRequireNoUser asserts no account is stored under username.
func accountRequireNoUser(t *testing.T, username string) {
	t.Helper()

	users := make([]*modeliamuser.User, 0)
	require.NoError(t, database.Database[*modeliamuser.User](context.Background()).
		WithQuery(&modeliamuser.User{Username: username}).
		List(&users))
	require.Empty(t, users)
}

// accountRequireNoEmailIdentity asserts the user has no email identity.
func accountRequireNoEmailIdentity(t *testing.T, userID string) {
	t.Helper()

	identities := make([]*modeliamaccount.EmailIdentity, 0)
	require.NoError(t, database.Database[*modeliamaccount.EmailIdentity](context.Background()).
		WithQuery(&modeliamaccount.EmailIdentity{UserID: userID}).
		List(&identities))
	require.Empty(t, identities)
}

func accountRequirePasswordCredential(t *testing.T, userID string) *modeliamaccount.PasswordCredential {
	t.Helper()

	credentials := make([]*modeliamaccount.PasswordCredential, 0, 1)
	require.NoError(t, database.Database[*modeliamaccount.PasswordCredential](context.Background()).
		WithQuery(&modeliamaccount.PasswordCredential{UserID: userID}).
		List(&credentials))
	require.Len(t, credentials, 1)
	return credentials[0]
}

func accountRequireEmailIdentity(t *testing.T, userID string) *modeliamaccount.EmailIdentity {
	t.Helper()

	identities := make([]*modeliamaccount.EmailIdentity, 0, 1)
	require.NoError(t, database.Database[*modeliamaccount.EmailIdentity](context.Background()).
		WithQuery(&modeliamaccount.EmailIdentity{UserID: userID}).
		List(&identities))
	require.Len(t, identities, 1)
	return identities[0]
}

func accountLoginUser(t *testing.T, user *accountTestUser, password string) string {
	t.Helper()

	_, sessionID := accountLoginClient(t, user.Username, password)
	return sessionID
}

func accountLoginRoot(t *testing.T) string {
	t.Helper()

	_, sessionID := accountLoginClient(t, rbac.UserRoot, rootPassword)
	t.Cleanup(func() {
		_ = serviceiamsession.Store.DeleteUserSessions(context.Background(), rbac.UserRoot)
	})
	return sessionID
}

// accountNewClient returns a service-level client with the test user agent,
// at a client address of its own: what it fails to log in as, and what it
// signs up, is held against no other client of the tests.
func accountNewClient(t *testing.T) *httpclient.Client {
	t.Helper()

	return accountClientAt(t, newClientAddress())
}

// accountClientAt returns a service-level client with the test user agent
// that the server takes to be at address.
func accountClientAt(t *testing.T, address string) *httpclient.Client {
	t.Helper()

	cli, err := httpclient.New(baseURL, httpclient.WithUserAgent(accountTestUserAgent), from(address))
	require.NoError(t, err)
	return cli
}

// accountLoginClient logs in and returns the authenticated client (the session
// cookie lives in its jar) together with the session id for storage asserts.
func accountLoginClient(t *testing.T, username, password string) (*httpclient.Client, string) {
	t.Helper()

	cli := accountNewClient(t)
	resp, err := cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
	})
	require.NoError(t, err)
	cookie := resp.Cookie("session_id")
	require.NotNil(t, cookie, "session cookie not found")
	return cli, cookie.Value
}

// accountLoginSessionCookieOverHTTPS logs in behind a simulated HTTPS proxy
// and returns the raw session cookie for attribute asserts.
func accountLoginSessionCookieOverHTTPS(t *testing.T, username, password string) *http.Cookie {
	t.Helper()

	header := http.Header{}
	header.Set("X-Forwarded-Proto", "https")
	cli, err := httpclient.New(baseURL,
		httpclient.WithUserAgent(accountTestUserAgent), httpclient.WithHeader(header))
	require.NoError(t, err)

	resp, err := cli.Do(t.Context(), http.MethodPost, loginPath, modeliamaccount.LoginReq{
		Username: username,
		Password: password,
	})
	require.NoError(t, err)

	cookie := resp.Cookie("session_id")
	require.NotNil(t, cookie, "session cookie not found")
	return cookie
}

// accountSessionClient returns a client presenting the given session id, for
// cases that hold a raw session id (revoked sessions, cross-user checks).
func accountSessionClient(t *testing.T, sessionID string) *httpclient.Client {
	t.Helper()

	cli, err := httpclient.New(baseURL,
		httpclient.WithUserAgent(accountTestUserAgent),
		httpclient.WithCookie(&http.Cookie{Name: "session_id", Value: sessionID}))
	require.NoError(t, err)
	return cli
}

func accountNewServiceContext(baseCtx context.Context, method, path, sessionID string, phase apiaction.Phase) *gst.ServiceContext {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ginCtx, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest(method, path, nil).WithContext(baseCtx)
	req.Header.Set("User-Agent", accountTestUserAgent)
	req.AddCookie(&http.Cookie{
		Name:  serviceiamsession.SessionCookieName,
		Value: sessionID,
	})
	ginCtx.Request = req
	return gst.NewServiceContext(ginCtx, nil, phase)
}

func accountRequireSessionNotFound(t *testing.T, sessionID string) {
	t.Helper()

	_, err := serviceiamsession.Store.LoadSession(t.Context(), sessionID)
	require.ErrorIs(t, err, gst.ErrEntryNotFound)
}

func accountRequireUserSessionContains(t *testing.T, userID, sessionID string) {
	t.Helper()

	userSessionIDs, err := serviceiamsession.Store.ListUserSessionIDs(t.Context(), userID)
	require.NoError(t, err)
	require.Contains(t, userSessionIDs, sessionID)
}

func accountRequireUserSessionNotContains(t *testing.T, userID, sessionID string) {
	t.Helper()

	userSessionIDs, err := serviceiamsession.Store.ListUserSessionIDs(t.Context(), userID)
	require.NoError(t, err)
	require.NotContains(t, userSessionIDs, sessionID)
}

// accountUserSessionIndexKey, and the helper after it, spell out the Redis
// keys the store keeps private.
//
// They exist for the cases that plant broken storage — an index that is not a
// sorted set, a snapshot that is not a session — which no method of the store
// can express, because no correct caller would ever ask for it.
//
// The spelling is guarded rather than trusted. The caller has just logged in,
// so the key is known to exist; if the store's layout moves out from under
// these literals the guard fails here, instead of letting a test quietly
// corrupt a key nothing reads and pass for the wrong reason.
func accountUserSessionIndexKey(t *testing.T, userID string) string {
	t.Helper()

	return accountRequireExistingKey(t, "iam:session:index:user:"+userID)
}

func accountSessionDataKey(t *testing.T, sessionID string) string {
	t.Helper()

	return accountRequireExistingKey(t, "iam:session:data:"+sessionID)
}

func accountRequireExistingKey(t *testing.T, key string) string {
	t.Helper()

	ttl, err := gstredis.TTL(t.Context(), key)
	require.NoError(t, err)
	require.NotEqual(t, gstredis.TTLKeyNotExists, ttl, "key %q does not exist: the store's key layout changed", key)
	return key
}
