package serviceiamaccount

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/database"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
	"github.com/hydroan/gst/service"
	"go.uber.org/zap"
)

// An address may attempt this many signups within the window its first
// attempt opened, whatever came of them. The route is public and writes a
// user at every success, so it is what a script filling the table with
// accounts calls; thirty an hour is past what the people behind one address
// sign up by hand, and little to such a script.
const (
	signupAttemptLimit  = 30
	signupAttemptWindow = time.Hour
)

type SignupService struct {
	service.Base[*modeliamaccount.Signup, *modeliamaccount.SignupReq, *modeliamaccount.SignupRsp]
}

func (s *SignupService) Create(ctx *gst.ServiceContext, req *modeliamaccount.SignupReq) (rsp *modeliamaccount.SignupRsp, err error) {
	log := s.WithContext(ctx, ctx.Phase())

	// The attempt is counted before it is looked at: one that is refused
	// further down has cost the address an attempt like one that signs up.
	if serviceiamsession.Store.RecordSignupAttempt(ctx, addressKey(ctx.ClientIP()), signupAttemptWindow) > signupAttemptLimit {
		return nil, gst.NewError(http.StatusTooManyRequests, tooManySignupAttemptsMsg)
	}

	// Validate input
	username := NormalizeUsername(req.Username)
	if err = ValidateUsername(username); err != nil {
		return nil, err
	}
	if req.Password == "" {
		return nil, gst.NewError(http.StatusBadRequest, passwordRequiredMsg)
	}
	if req.Password != req.RePassword {
		return nil, gst.NewError(http.StatusBadRequest, passwordsDoNotMatchMsg)
	}
	if err = validateNewAccountPassword(req.Password); err != nil {
		return nil, err
	}
	// An email of nothing but whitespace is none, as it is to an
	// administrator creating the account.
	email := strings.TrimSpace(req.Email)

	// Check if username already exists
	existingUsers := make([]*modeliamuser.User, 0)
	if err = database.Database[*modeliamuser.User](ctx).WithLimit(1).WithQuery(&modeliamuser.User{Username: username}).List(&existingUsers); err != nil {
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToCheckExistingUserMsg, err)
	}
	if len(existingUsers) > 0 {
		return nil, gst.NewError(http.StatusConflict, usernameAlreadyExistsMsg)
	}

	// Create new user
	newUser := &modeliamuser.User{
		Username: username,
	}

	// Save the user and password credential atomically. The write a
	// duplicate key stops tells which value is taken: the user's is its
	// username, the email identity's its address.
	if err = database.Transaction(ctx, func(ctx context.Context) error {
		if createErr := database.Database[*modeliamuser.User](ctx).Create(newUser); createErr != nil {
			return createErr
		}

		passwordCredential, createErr := NewPasswordCredential(ctx, newUser.ID, req.Password, false)
		if createErr != nil {
			return createErr
		}
		if createErr = database.Database[*modeliamaccount.PasswordCredential](ctx).Create(passwordCredential); createErr != nil {
			return createErr
		}
		if email == "" {
			return nil
		}

		emailIdentity, createErr := NewEmailIdentity(newUser.ID, email)
		if createErr != nil {
			return createErr
		}
		if createErr = database.Database[*modeliamaccount.EmailIdentity](ctx).Create(emailIdentity); createErr != nil {
			if errors.Is(createErr, database.ErrDuplicatedKey) {
				return gst.NewErrorWithCause(http.StatusConflict, emailAlreadyInUseMsg, createErr)
			}
			return createErr
		}
		return nil
	}); err != nil {
		// A refusal made inside, of the email the identity was to keep or of
		// the address it is already taken by, is the answer the client gets.
		// Its status and message are rebuilt here rather than passed through,
		// so this exit is one the service constructed and the cause keeps its
		// stack.
		var refusal *gst.Error
		if errors.As(err, &refusal) {
			return nil, gst.NewErrorWithCause(refusal.Status(), refusal.Msg(), err)
		}
		if errors.Is(err, database.ErrDuplicatedKey) {
			return nil, gst.NewErrorWithCause(http.StatusConflict, usernameAlreadyExistsMsg, err)
		}
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToCreateUserMsg, err)
	}

	log.Infoz("user created successfully", zap.String("username", username), zap.String("user_id", newUser.ID))

	return &modeliamaccount.SignupRsp{
		UserID:   newUser.ID,
		Username: newUser.Username,
		Message:  "User created successfully",
	}, nil
}
