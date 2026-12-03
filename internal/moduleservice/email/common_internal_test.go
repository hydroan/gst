package serviceemail

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/gst" //gst:import no public package builds a ServiceContext by hand
	modelemail "github.com/hydroan/gst/internal/modulemodel/email"
	"github.com/hydroan/gst/internal/requestctx" //gst:import no public package builds request metadata by hand
	"github.com/hydroan/gst/logger"
	"github.com/hydroan/gst/service"
	"github.com/stretchr/testify/require"
)

type testCacheEntry[T any] struct {
	value     T
	expiresAt time.Time
}

type testCache[T any] struct {
	items map[string]testCacheEntry[T]
}

func newTestCache[T any]() *testCache[T] {
	return &testCache[T]{items: make(map[string]testCacheEntry[T])}
}

func newEmailServiceContext(userID string) *gst.ServiceContext {
	baseCtx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{
		UserID: userID,
	}))
	return gst.NewServiceContext(nil, baseCtx, service.Create)
}

func (c *testCache[T]) Get(_ context.Context, key string) (T, error) {
	var zero T
	entry, ok := c.items[key]
	if !ok {
		return zero, gst.ErrEntryNotFound
	}
	if !entry.expiresAt.IsZero() && !entry.expiresAt.After(emailNow()) {
		delete(c.items, key)
		return zero, gst.ErrEntryNotFound
	}
	return entry.value, nil
}

func (c *testCache[T]) Set(_ context.Context, key string, value T, ttl time.Duration) error {
	entry := testCacheEntry[T]{value: value}
	if ttl > 0 {
		entry.expiresAt = emailNow().Add(ttl)
	}
	c.items[key] = entry
	return nil
}

func (c *testCache[T]) Delete(_ context.Context, key string) error {
	delete(c.items, key)
	return nil
}

func (c *testCache[T]) Exists(ctx context.Context, key string) (bool, error) {
	_, err := c.Get(ctx, key)
	return err == nil, nil
}

// Len reports the number of stored entries. It is a test-only helper on the
// concrete fake, not part of the gst.Cache contract.
func (c *testCache[T]) Len() int {
	return len(c.items)
}

type testEmailSender struct {
	last       emailDelivery
	deliveries []emailDelivery
}

func (s *testEmailSender) Send(_ context.Context, delivery emailDelivery) error {
	s.last = delivery
	s.deliveries = append(s.deliveries, delivery)
	return nil
}

type testAccountGateway struct {
	findByEmail        func(*gst.ServiceContext, string) (*AccountSnapshot, error)
	getByID            func(*gst.ServiceContext, string) (*AccountSnapshot, error)
	verifyPassword     func(*gst.ServiceContext, string, string) error
	updatePassword     func(*gst.ServiceContext, string, string) error
	markEmailVerified  func(*gst.ServiceContext, string, time.Time) error
	applyEmailChange   func(*gst.ServiceContext, string, string, time.Time) error
	invalidateSessions func(*gst.ServiceContext, string)
}

func (p testAccountGateway) FindByEmail(ctx *gst.ServiceContext, email string) (*AccountSnapshot, error) {
	if p.findByEmail == nil {
		return nil, ErrAccountNotFound
	}
	return p.findByEmail(ctx, email)
}

func (p testAccountGateway) GetByID(ctx *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
	if p.getByID == nil {
		return nil, ErrAccountNotFound
	}
	return p.getByID(ctx, userID)
}

func (p testAccountGateway) VerifyPassword(ctx *gst.ServiceContext, userID, password string) error {
	if p.verifyPassword == nil {
		return ErrAccountAuthenticationFailed
	}
	return p.verifyPassword(ctx, userID, password)
}

func (p testAccountGateway) UpdatePassword(ctx *gst.ServiceContext, userID, newPassword string) error {
	if p.updatePassword == nil {
		return nil
	}
	return p.updatePassword(ctx, userID, newPassword)
}

func (p testAccountGateway) MarkEmailVerified(ctx *gst.ServiceContext, userID string, verifiedAt time.Time) error {
	if p.markEmailVerified == nil {
		return nil
	}
	return p.markEmailVerified(ctx, userID, verifiedAt)
}

func (p testAccountGateway) ApplyEmailChange(ctx *gst.ServiceContext, userID, newEmail string, changedAt time.Time) error {
	if p.applyEmailChange == nil {
		return nil
	}
	return p.applyEmailChange(ctx, userID, newEmail, changedAt)
}

func (p testAccountGateway) InvalidateSessions(ctx *gst.ServiceContext, userID string) {
	if p.invalidateSessions != nil {
		p.invalidateSessions(ctx, userID)
	}
}

func testEmailAccount(id, email string, verified bool) *AccountSnapshot {
	return &AccountSnapshot{
		ID:            id,
		Email:         email,
		Active:        true,
		EmailVerified: verified,
	}
}

func requireServiceError(t *testing.T, err error, status int, message string) {
	t.Helper()

	var serviceErr *gst.Error
	require.ErrorAs(t, err, &serviceErr)
	require.Equal(t, status, serviceErr.Status())
	require.Equal(t, message, serviceErr.Msg())
}

func TestIssueLoadConsumeEmailFlow(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 8, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{1}, 64)))
	t.Cleanup(restore)

	token, issued, err := issueEmailFlow(context.Background(), iamEmailFlowKindVerification, iamEmailFlowState{
		Email:    " USER@Example.COM ",
		Metadata: map[string]any{"source": "signup"},
	})
	require.NoError(t, err)
	require.NotEmpty(t, token)
	require.Equal(t, iamEmailFlowKindVerification, issued.Kind)
	require.Equal(t, "user@example.com", issued.Email)
	require.Equal(t, now, issued.IssuedAt)
	require.Equal(t, now.Add(24*time.Hour), issued.ExpiresAt)

	loaded, err := loadEmailFlow(context.Background(), iamEmailFlowKindVerification, token)
	require.NoError(t, err)
	require.Equal(t, issued, loaded)

	consumed, err := consumeEmailFlow(context.Background(), iamEmailFlowKindVerification, token)
	require.NoError(t, err)
	require.Equal(t, issued, consumed)

	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindVerification, token)
	require.ErrorIs(t, err, errEmailFlowNotFound)
}

func TestLoadEmailFlowExpired(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 9, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{2}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindPasswordReset, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindPasswordReset,
		Email:     "user@example.com",
		IssuedAt:  now.Add(-2 * time.Minute),
		ExpiresAt: now.Add(-1 * time.Minute),
	}, 0)
	require.NoError(t, err)

	emailNow = func() time.Time { return now.Add(2 * time.Minute) }

	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindPasswordReset, token)
	require.ErrorIs(t, err, errEmailFlowExpired)
}

func TestReserveEmailThrottle(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{3}, 64)))
	t.Cleanup(restore)

	wait, err := reserveEmailThrottle(context.Background(), iamEmailFlowKindVerification, emailThrottleRequest, "USER@example.com", time.Minute)
	require.NoError(t, err)
	require.Zero(t, wait)

	wait, err = reserveEmailThrottle(context.Background(), iamEmailFlowKindVerification, emailThrottleRequest, "user@example.com", time.Minute)
	require.ErrorIs(t, err, errEmailFlowThrottled)
	require.Greater(t, wait, time.Duration(0))

	emailNow = func() time.Time { return now.Add(2 * time.Minute) }

	wait, err = reserveEmailThrottle(context.Background(), iamEmailFlowKindVerification, emailThrottleRequest, "user@example.com", time.Minute)
	require.NoError(t, err)
	require.Zero(t, wait)
}

func TestDispatchEmail(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 11, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{4}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	err := dispatchEmail(context.Background(), emailDelivery{To: "  USER@Example.COM  ", Subject: "Verify"})
	require.NoError(t, err)
	require.Equal(t, "user@example.com", sender.last.To)
	require.Equal(t, "Verify", sender.last.Subject)

	err = dispatchEmail(context.Background(), emailDelivery{})
	require.EqualError(t, err, "email recipient is required")
}

func TestPublicAcceptedMessage(t *testing.T) {
	require.Equal(t, "If the email is eligible, a verification message will be sent shortly.", publicAcceptedMessage(iamEmailFlowKindVerification))
	require.Equal(t, "If the email is eligible, a password reset message will be sent shortly.", publicAcceptedMessage(iamEmailFlowKindPasswordReset))
}

func TestEmailServiceContext(t *testing.T) {
	require.NotNil(t, emailServiceContext(nil))
	require.NotNil(t, emailServiceContext(&gst.ServiceContext{}))
}

func stubEmailGlobals(flowCache gst.Cache[iamEmailFlowState], throttleCache gst.Cache[emailThrottleRecord], now time.Time, reader *bytes.Reader) func() {
	previousFlowCache := emailFlowCache
	previousThrottleCache := emailThrottleCache
	previousNow := emailNow
	previousReader := emailRandomReader
	previousSender := activeEmailSender
	previousGateway := currentAccountGateway()

	emailFlowCache = func() gst.Cache[iamEmailFlowState] { return flowCache }
	emailThrottleCache = func() gst.Cache[emailThrottleRecord] { return throttleCache }
	emailNow = func() time.Time { return now }
	emailRandomReader = reader
	activeEmailSender = noopEmailSender{}
	SetAccountGateway(nil)

	return func() {
		emailFlowCache = previousFlowCache
		emailThrottleCache = previousThrottleCache
		emailNow = previousNow
		emailRandomReader = previousReader
		activeEmailSender = previousSender
		SetAccountGateway(previousGateway)
	}
}

func TestInvalidKind(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{5}, 64)))
	t.Cleanup(restore)

	_, _, err := issueEmailFlow(context.Background(), iamEmailFlowKind("unknown"), iamEmailFlowState{})
	require.ErrorIs(t, err, errEmailFlowKindInvalid)

	_, err = reserveEmailThrottle(context.Background(), iamEmailFlowKind("unknown"), emailThrottleRequest, "user@example.com", time.Minute)
	require.ErrorIs(t, err, errEmailFlowKindInvalid)
}

func TestMissingTokenReturnsNotFound(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{6}, 64)))
	t.Cleanup(restore)

	_, err := loadEmailFlow(context.Background(), iamEmailFlowKindVerification, " ")
	require.True(t, errors.Is(err, errEmailFlowNotFound))
}

func TestVerificationRequestCreateReturnsProviderConfigurationError(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 15, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{26}, 64)))
	t.Cleanup(restore)
	SetAccountGateway(nil)
	t.Cleanup(func() {
		SetAccountGateway(nil)
	})
	// The service logs to a file under a scratch directory, read back once
	// the logger is flushed.
	logDir := t.TempDir()
	original := config.App
	config.App = new(config.Config)
	config.App.Logger.Dir = logDir
	t.Cleanup(func() { config.App = original })
	log := logger.New("service.log")

	svc := &VerificationRequestService{}
	svc.Logger = log
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	_, err := svc.Create(ctx, &modelemail.VerificationRequestReq{Email: "user@example.com"})

	requireServiceError(t, err, 500, "email account gateway is not configured")
	require.ErrorIs(t, err, ErrAccountGatewayNotConfigured)

	// The entry states the failure in its message and carries the cause in a
	// field of its own.
	require.NoError(t, log.ZapLogger().Sync())
	data, err := os.ReadFile(filepath.Join(logDir, "service.log"))
	require.NoError(t, err)
	var entry map[string]any
	require.NoError(t, json.Unmarshal(data, &entry))
	require.Equal(t, "email account gateway is not configured", entry["msg"])
	require.Equal(t, ErrAccountGatewayNotConfigured.Error(), entry["error"])
}

func TestVerificationRequestCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 30, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{11}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "user@example.com", email)
			return testEmailAccount("user-verify-1", "user@example.com", false), nil
		},
	})

	svc := &VerificationRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationRequestReq{Email: " USER@example.com "})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindVerification), rsp.Msg)
	require.Equal(t, "user@example.com", sender.last.To)
	require.Equal(t, "Email verification", sender.last.Subject)
	require.NotEmpty(t, sender.last.Data["token"])
	require.Equal(t, "user-verify-1", sender.last.Data["user_id"])
	require.Equal(t, 1, flowCache.Len())
}

func TestVerificationRequestCreateVerifiedAccount(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 45, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{12}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-verify-2", "user@example.com", true), nil
		},
	})

	svc := &VerificationRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationRequestReq{Email: "user@example.com"})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindVerification), rsp.Msg)
	require.Equal(t, 0, flowCache.Len())
	require.Empty(t, sender.last.To)
}

func TestVerificationRequestCreateUnknownAccount(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 47, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{15}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "user@example.com", email)
			return nil, ErrAccountNotFound
		},
	})

	svc := &VerificationRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationRequestReq{Email: "user@example.com"})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindVerification), rsp.Msg)
	require.Equal(t, 0, flowCache.Len())
	require.Empty(t, sender.deliveries)
}

func TestVerificationResendCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 50, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{13}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "user@example.com", email)
			return testEmailAccount("user-verify-3", "user@example.com", false), nil
		},
	})

	svc := &VerificationResendService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationResendReq{Email: " USER@example.com "})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindVerification), rsp.Msg)
	require.Equal(t, "user@example.com", sender.last.To)
	require.Equal(t, "Email verification", sender.last.Subject)
	require.Equal(t, 1, flowCache.Len())
}

func TestVerificationResendCreateUnknownAccount(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 52, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{16}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "user@example.com", email)
			return nil, ErrAccountNotFound
		},
	})

	svc := &VerificationResendService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationResendReq{Email: "user@example.com"})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindVerification), rsp.Msg)
	require.Equal(t, 0, flowCache.Len())
	require.Empty(t, sender.deliveries)
}

func TestVerificationResendCreateThrottled(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 55, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{14}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-verify-4", "user@example.com", false), nil
		},
	})

	err := throttleCache.Set(t.Context(), emailThrottleKey(iamEmailFlowKindVerification, emailThrottleResend, "user@example.com"), emailThrottleRecord{
		Kind:        iamEmailFlowKindVerification,
		Action:      emailThrottleResend,
		Scope:       "user@example.com",
		CreatedAt:   now,
		AvailableAt: now.Add(30 * time.Second),
	}, time.Minute)
	require.NoError(t, err)

	svc := &VerificationResendService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationResendReq{Email: "user@example.com"})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindVerification), rsp.Msg)
	require.Equal(t, 0, flowCache.Len())
	require.Empty(t, sender.last.To)
}

func TestVerificationConfirmCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 58, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{15}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindVerification, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindVerification,
		UserID:    "user-verify-5",
		Email:     "user@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(24 * time.Hour),
	}, 24*time.Hour)
	require.NoError(t, err)

	var verifiedUserID string
	var verifiedAt time.Time
	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			require.Equal(t, "user-verify-5", userID)
			return testEmailAccount("user-verify-5", "user@example.com", false), nil
		},
		markEmailVerified: func(_ *gst.ServiceContext, userID string, at time.Time) error {
			verifiedUserID = userID
			verifiedAt = at
			return nil
		},
	})

	svc := &VerificationConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationConfirmReq{Token: token})
	require.NoError(t, err)
	require.True(t, rsp.Verified)
	require.Equal(t, "email verified successfully", rsp.Msg)
	require.Equal(t, "user-verify-5", verifiedUserID)
	require.Equal(t, now, verifiedAt)
	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindVerification, token)
	require.ErrorIs(t, err, errEmailFlowNotFound)
}

func TestVerificationConfirmCreateInvalidToken(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 13, 59, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{16}, 64)))
	t.Cleanup(restore)

	svc := &VerificationConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationConfirmReq{Token: "missing"})
	require.NoError(t, err)
	require.False(t, rsp.Verified)
	require.Equal(t, "invalid or expired verification token", rsp.Msg)
}

func TestVerificationConfirmCreateAlreadyVerified(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 1, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{17}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindVerification, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindVerification,
		UserID:    "user-verify-6",
		Email:     "user@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(24 * time.Hour),
	}, 24*time.Hour)
	require.NoError(t, err)

	SetAccountGateway(testAccountGateway{
		getByID: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-verify-6", "user@example.com", true), nil
		},
		markEmailVerified: func(*gst.ServiceContext, string, time.Time) error {
			t.Fatalf("MarkEmailVerified should not be called for already verified account")
			return nil
		},
	})

	svc := &VerificationConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.VerificationConfirmReq{Token: token})
	require.NoError(t, err)
	require.True(t, rsp.Verified)
	require.Equal(t, "email already verified", rsp.Msg)
}

func TestChangeRequestCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 5, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{18}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			require.Equal(t, "user-change-1", userID)
			return testEmailAccount("user-change-1", "old@example.com", false), nil
		},
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "new@example.com", email)
			return nil, ErrAccountNotFound
		},
		verifyPassword: func(_ *gst.ServiceContext, userID, password string) error {
			require.Equal(t, "user-change-1", userID)
			require.Equal(t, "current-password", password)
			return nil
		},
	})

	svc := &ChangeRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := newEmailServiceContext("user-change-1")

	rsp, err := svc.Create(ctx, &modelemail.ChangeRequestReq{
		NewEmail:        " NEW@example.com ",
		CurrentPassword: "current-password",
	})
	require.NoError(t, err)
	require.Equal(t, "email change request submitted successfully", rsp.Msg)
	require.Equal(t, 2, flowCache.Len())
	require.Len(t, sender.deliveries, 2)
	require.Equal(t, "new@example.com", sender.deliveries[0].To)
	require.Equal(t, "Email change confirmation", sender.deliveries[0].Subject)
	require.Equal(t, "old@example.com", sender.deliveries[1].To)
	require.Equal(t, "Email change cancellation", sender.deliveries[1].Subject)
}

func TestChangeRequestCreateEmailAlreadyUsed(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 6, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{19}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	var passwordVerified bool
	SetAccountGateway(testAccountGateway{
		getByID: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-change-2", "old@example.com", false), nil
		},
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-change-other", "new@example.com", false), nil
		},
		verifyPassword: func(*gst.ServiceContext, string, string) error {
			passwordVerified = true
			return nil
		},
	})

	svc := &ChangeRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := newEmailServiceContext("user-change-2")

	_, err := svc.Create(ctx, &modelemail.ChangeRequestReq{
		NewEmail:        "new@example.com",
		CurrentPassword: "current-password",
	})
	require.EqualError(t, err, "new email is already in use")
	require.Zero(t, flowCache.Len())
	require.Empty(t, sender.deliveries)
	require.False(t, passwordVerified)
}

func TestChangeResendCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 7, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{20}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			require.Equal(t, "user-change-3", userID)
			return testEmailAccount("user-change-3", "old@example.com", false), nil
		},
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "new@example.com", email)
			return nil, ErrAccountNotFound
		},
	})

	svc := &ChangeResendService{}
	svc.Logger = logger.Fallback("service")
	ctx := newEmailServiceContext("user-change-3")

	rsp, err := svc.Create(ctx, &modelemail.ChangeResendReq{NewEmail: " NEW@example.com "})
	require.NoError(t, err)
	require.Equal(t, "email change confirmation resent successfully", rsp.Msg)
	require.Equal(t, 1, flowCache.Len())
	require.Len(t, sender.deliveries, 1)
	require.Equal(t, "new@example.com", sender.deliveries[0].To)
	require.Equal(t, "Email change confirmation", sender.deliveries[0].Subject)
}

func TestChangeResendCreateThrottled(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 8, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{21}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		getByID: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-change-4", "old@example.com", false), nil
		},
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return nil, ErrAccountNotFound
		},
	})

	err := throttleCache.Set(t.Context(), emailThrottleKey(iamEmailFlowKindChangeConfirm, emailThrottleResend, "new@example.com"), emailThrottleRecord{
		Kind:        iamEmailFlowKindChangeConfirm,
		Action:      emailThrottleResend,
		Scope:       "new@example.com",
		CreatedAt:   now,
		AvailableAt: now.Add(30 * time.Second),
	}, time.Minute)
	require.NoError(t, err)

	svc := &ChangeResendService{}
	svc.Logger = logger.Fallback("service")
	ctx := newEmailServiceContext("user-change-4")

	rsp, err := svc.Create(ctx, &modelemail.ChangeResendReq{NewEmail: "new@example.com"})
	require.NoError(t, err)
	require.Equal(t, "email change confirmation resent successfully", rsp.Msg)
	require.Zero(t, flowCache.Len())
	require.Empty(t, sender.deliveries)
}

func TestChangeConfirmCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 9, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{22}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindChangeConfirm, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindChangeConfirm,
		UserID:    "user-change-5",
		OldEmail:  "old@example.com",
		NewEmail:  "new@example.com",
		Email:     "new@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(30 * time.Minute),
	}, 30*time.Minute)
	require.NoError(t, err)

	var changedUserID string
	var changedEmail string
	var changedAt time.Time
	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			require.Equal(t, "user-change-5", userID)
			return testEmailAccount("user-change-5", "old@example.com", false), nil
		},
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "new@example.com", email)
			return nil, ErrAccountNotFound
		},
		applyEmailChange: func(_ *gst.ServiceContext, userID, newEmail string, at time.Time) error {
			changedUserID = userID
			changedEmail = newEmail
			changedAt = at
			return nil
		},
	})

	svc := &ChangeConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.ChangeConfirmReq{Token: token})
	require.NoError(t, err)
	require.True(t, rsp.Changed)
	require.Equal(t, "email changed successfully", rsp.Msg)
	require.Equal(t, "user-change-5", changedUserID)
	require.Equal(t, "new@example.com", changedEmail)
	require.Equal(t, now, changedAt)
	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindChangeConfirm, token)
	require.ErrorIs(t, err, errEmailFlowNotFound)
}

// TestChangeConfirmCreateAnswersTheRefusalOfTheGateway covers an address the
// account store refuses to keep: its refusal is the answer, as the gateway
// built it, while a failure of any other kind is one of the server.
func TestChangeConfirmCreateAnswersTheRefusalOfTheGateway(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 20, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{24}, 64)))
	t.Cleanup(restore)

	svc := &ChangeConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	for _, tt := range []struct {
		applied    error
		wantStatus int
		wantMsg    string
	}{
		{gst.NewError(http.StatusBadRequest, "address refused by the account store"), http.StatusBadRequest, "address refused by the account store"},
		{errors.New("account store unreachable"), http.StatusInternalServerError, failedToUpdateEmailChangeStateMsg},
	} {
		token, err := newEmailFlowToken()
		require.NoError(t, err)
		require.NoError(t, flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindChangeConfirm, token), iamEmailFlowState{
			Kind:      iamEmailFlowKindChangeConfirm,
			UserID:    "user-change-9",
			OldEmail:  "old@example.com",
			NewEmail:  "new@example.com",
			Email:     "new@example.com",
			IssuedAt:  now,
			ExpiresAt: now.Add(30 * time.Minute),
		}, 30*time.Minute))
		SetAccountGateway(testAccountGateway{
			getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
				return testEmailAccount(userID, "old@example.com", false), nil
			},
			applyEmailChange: func(*gst.ServiceContext, string, string, time.Time) error {
				return tt.applied
			},
		})

		_, err = svc.Create(ctx, &modelemail.ChangeConfirmReq{Token: token})
		requireServiceError(t, err, tt.wantStatus, tt.wantMsg)
	}
}

func TestChangeConfirmCreateCanceled(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 10, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{23}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	flow := iamEmailFlowState{
		Kind:      iamEmailFlowKindChangeConfirm,
		UserID:    "user-change-6",
		OldEmail:  "old@example.com",
		NewEmail:  "new@example.com",
		Email:     "new@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(30 * time.Minute),
	}
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindChangeConfirm, token), flow, 30*time.Minute)
	require.NoError(t, err)
	require.NoError(t, markEmailChangeCanceled(context.Background(), flow))

	SetAccountGateway(testAccountGateway{
		getByID: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			t.Fatalf("GetByID should not be called for canceled flow")
			return nil, gst.NewError(http.StatusBadRequest, "unexpected GetByID call")
		},
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			t.Fatalf("FindByEmail should not be called for canceled flow")
			return nil, gst.NewError(http.StatusBadRequest, "unexpected FindByEmail call")
		},
		applyEmailChange: func(*gst.ServiceContext, string, string, time.Time) error {
			t.Fatalf("ApplyEmailChange should not be called for canceled flow")
			return nil
		},
	})

	svc := &ChangeConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.ChangeConfirmReq{Token: token})
	require.NoError(t, err)
	require.False(t, rsp.Changed)
	require.Equal(t, "email change was canceled", rsp.Msg)
}

func TestChangeCancelCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 11, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{24}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	flow := iamEmailFlowState{
		Kind:      iamEmailFlowKindChangeCancel,
		UserID:    "user-change-7",
		OldEmail:  "old@example.com",
		NewEmail:  "new@example.com",
		Email:     "old@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(30 * time.Minute),
	}
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindChangeCancel, token), flow, 30*time.Minute)
	require.NoError(t, err)

	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			require.Equal(t, "user-change-7", userID)
			return testEmailAccount("user-change-7", "old@example.com", false), nil
		},
	})

	svc := &ChangeCancelService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.ChangeCancelReq{Token: token})
	require.NoError(t, err)
	require.True(t, rsp.Canceled)
	require.Equal(t, "email change canceled successfully", rsp.Msg)

	canceled, err := emailChangeCanceled(context.Background(), flow.UserID, flow.OldEmail, flow.NewEmail)
	require.NoError(t, err)
	require.True(t, canceled)
}

func TestChangeRequestCreateClearsCancellationMarker(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 12, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{25}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	oldEmail := "old@example.com"

	require.NoError(t, markEmailChangeCanceled(context.Background(), iamEmailFlowState{
		UserID:    "user-change-8",
		OldEmail:  oldEmail,
		NewEmail:  "new@example.com",
		ExpiresAt: now.Add(30 * time.Minute),
	}))

	SetAccountGateway(testAccountGateway{
		getByID: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return testEmailAccount("user-change-8", oldEmail, false), nil
		},
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return nil, ErrAccountNotFound
		},
		verifyPassword: func(*gst.ServiceContext, string, string) error {
			return nil
		},
	})

	svc := &ChangeRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := newEmailServiceContext("user-change-8")

	rsp, err := svc.Create(ctx, &modelemail.ChangeRequestReq{
		NewEmail:        "new@example.com",
		CurrentPassword: "current-password",
	})
	require.NoError(t, err)
	require.Equal(t, "email change request submitted successfully", rsp.Msg)

	canceled, err := emailChangeCanceled(context.Background(), "user-change-8", oldEmail, "new@example.com")
	require.NoError(t, err)
	require.False(t, canceled)
}

// TestFlowsRefuseWhatIsNoEmailAddress pins that every flow taking an email
// address refuses what is none once the whitespace around it is dropped: text
// that is no address, an address under a display name, and whitespace alone.
// The refusal comes before an account is looked up, a throttle slot reserved,
// a flow issued or a mail sent.
func TestFlowsRefuseWhatIsNoEmailAddress(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 30, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{31}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			return testEmailAccount(userID, "old@example.com", true), nil
		},
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			t.Errorf("an account was looked up by %q", email)
			return nil, ErrAccountNotFound
		},
	})

	verificationRequest := &VerificationRequestService{}
	verificationRequest.Logger = logger.Fallback("service")
	verificationResend := &VerificationResendService{}
	verificationResend.Logger = logger.Fallback("service")
	passwordResetRequest := &PasswordResetRequestService{}
	passwordResetRequest.Logger = logger.Fallback("service")
	changeRequest := &ChangeRequestService{}
	changeRequest.Logger = logger.Fallback("service")
	changeResend := &ChangeResendService{}
	changeResend.Logger = logger.Fallback("service")
	publicCtx := gst.NewServiceContext(nil, nil, service.Create)
	accountCtx := newEmailServiceContext("user-refused-1")

	for _, tt := range []struct {
		address    string
		wantPublic string
		wantChange string
	}{
		{"not-an-address", "email must be a valid email address", "new email must be a valid email address"},
		{"Sample <user@example.com>", "email must be a valid email address", "new email must be a valid email address"},
		{"   ", "email must be a valid email address", "new email is required"},
		{testAddressOfLength(255, "a"), "email must be a valid email address", "new email must be a valid email address"},
	} {
		_, err := verificationRequest.Create(publicCtx, &modelemail.VerificationRequestReq{Email: tt.address})
		requireServiceError(t, err, http.StatusBadRequest, tt.wantPublic)
		_, err = verificationResend.Create(publicCtx, &modelemail.VerificationResendReq{Email: tt.address})
		requireServiceError(t, err, http.StatusBadRequest, tt.wantPublic)
		_, err = passwordResetRequest.Create(publicCtx, &modelemail.PasswordResetRequestReq{Email: tt.address})
		requireServiceError(t, err, http.StatusBadRequest, tt.wantPublic)
		_, err = changeRequest.Create(accountCtx, &modelemail.ChangeRequestReq{NewEmail: tt.address, CurrentPassword: "current-pass9"})
		requireServiceError(t, err, http.StatusBadRequest, tt.wantChange)
		_, err = changeResend.Create(accountCtx, &modelemail.ChangeResendReq{NewEmail: tt.address})
		requireServiceError(t, err, http.StatusBadRequest, tt.wantChange)
	}

	require.Equal(t, 0, flowCache.Len(), "no flow is issued")
	require.Equal(t, 0, throttleCache.Len(), "no throttle slot is reserved")
	require.Empty(t, sender.deliveries, "no mail is sent")
}

// TestIsEmailAddressTakesTheLongestAddressSMTPCarries pins the length an
// address is held to: the 254 octets of the longest one SMTP carries, and not
// one more, counted in octets rather than in the characters they spell.
func TestIsEmailAddressTakesTheLongestAddressSMTPCarries(t *testing.T) {
	require.True(t, isEmailAddress(testAddressOfLength(254, "a")))
	require.False(t, isEmailAddress(testAddressOfLength(255, "a")))
	// 200 characters and 328 octets: each of the 64 of the local part takes
	// three.
	require.False(t, isEmailAddress(testAddressOfLength(200, "名")))
}

// testAddressOfLength returns an address of length characters, for a length
// from 198 to 260: a local part of 64 characters, all of them letter, and a
// domain of labels of at most the 63 characters a label holds.
func testAddressOfLength(length int, letter string) string {
	return strings.Repeat(letter, 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", length-197) + ".com"
}

func TestPasswordResetRequestCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 14, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(_ *gst.ServiceContext, email string) (*AccountSnapshot, error) {
			require.Equal(t, "user@example.com", email)
			return testEmailAccount("user-1", "user@example.com", false), nil
		},
	})

	svc := &PasswordResetRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.PasswordResetRequestReq{Email: " USER@example.com "})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindPasswordReset), rsp.Msg)
	require.Equal(t, "user@example.com", sender.last.To)
	require.Equal(t, "Password reset", sender.last.Subject)
	require.NotEmpty(t, sender.last.Data["token"])
	require.Equal(t, "user-1", sender.last.Data["user_id"])
	require.Equal(t, 1, flowCache.Len())
}

func TestPasswordResetRequestCreateUnknownAccount(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 15, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{8}, 64)))
	t.Cleanup(restore)

	sender := new(testEmailSender)
	activeEmailSender = sender

	SetAccountGateway(testAccountGateway{
		findByEmail: func(*gst.ServiceContext, string) (*AccountSnapshot, error) {
			return nil, ErrAccountNotFound
		},
	})

	svc := &PasswordResetRequestService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.PasswordResetRequestReq{Email: "user@example.com"})
	require.NoError(t, err)
	require.Equal(t, publicAcceptedMessage(iamEmailFlowKindPasswordReset), rsp.Msg)
	require.Equal(t, 0, flowCache.Len())
	require.Empty(t, sender.last.To)
}

func TestPasswordResetConfirmCreate(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 16, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{9}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	err = flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindPasswordReset, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindPasswordReset,
		UserID:    "user-2",
		Email:     "user@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(30 * time.Minute),
	}, 30*time.Minute)
	require.NoError(t, err)

	var resetUserID string
	var updatePassword string
	var (
		invalidated    string
		invalidatedCtx *gst.ServiceContext
	)
	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			require.Equal(t, "user-2", userID)
			return testEmailAccount("user-2", "user@example.com", false), nil
		},
		updatePassword: func(_ *gst.ServiceContext, userID, newPassword string) error {
			resetUserID = userID
			updatePassword = newPassword
			return nil
		},
		invalidateSessions: func(ctx *gst.ServiceContext, userID string) {
			invalidated, invalidatedCtx = userID, ctx
		},
	})

	svc := &PasswordResetConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.PasswordResetConfirmReq{
		Token:       token,
		NewPassword: "new-password-123",
	})
	require.NoError(t, err)
	require.True(t, rsp.Reset)
	require.Equal(t, "password reset successfully", rsp.Msg)
	require.Equal(t, "user-2", resetUserID)
	require.Equal(t, "new-password-123", updatePassword)
	require.Equal(t, "user-2", invalidated)
	// The revoke runs on the request's own context, which is what keeps it
	// attributed to the reset that caused it instead of to nothing.
	require.Same(t, ctx, invalidatedCtx)
	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindPasswordReset, token)
	require.ErrorIs(t, err, errEmailFlowNotFound)
}

// TestPasswordResetConfirmCreateAnswersTheRefusalOfTheGateway covers a
// password the account store refuses: its refusal is the answer, as the
// gateway built it, no session is revoked, and the link stays usable until a
// password the store takes is sent with it.
func TestPasswordResetConfirmCreateAnswersTheRefusalOfTheGateway(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 16, 30, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{11}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	require.NoError(t, flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindPasswordReset, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindPasswordReset,
		UserID:    "user-3",
		Email:     "user@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(30 * time.Minute),
	}, 30*time.Minute))

	var invalidated []string
	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			return testEmailAccount(userID, "user@example.com", false), nil
		},
		updatePassword: func(_ *gst.ServiceContext, _, newPassword string) error {
			if newPassword == "short" {
				return gst.NewError(http.StatusBadRequest, "password refused by the account store")
			}
			return nil
		},
		invalidateSessions: func(_ *gst.ServiceContext, userID string) {
			invalidated = append(invalidated, userID)
		},
	})

	svc := &PasswordResetConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	_, err = svc.Create(ctx, &modelemail.PasswordResetConfirmReq{Token: token, NewPassword: "short"})
	requireServiceError(t, err, http.StatusBadRequest, "password refused by the account store")
	require.Empty(t, invalidated, "no session is revoked for a password that was not set")
	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindPasswordReset, token)
	require.NoError(t, err, "the link stays usable")

	rsp, err := svc.Create(ctx, &modelemail.PasswordResetConfirmReq{Token: token, NewPassword: "new-password-123"})
	require.NoError(t, err)
	require.True(t, rsp.Reset)
	require.Equal(t, []string{"user-3"}, invalidated)
	_, err = loadEmailFlow(context.Background(), iamEmailFlowKindPasswordReset, token)
	require.ErrorIs(t, err, errEmailFlowNotFound)
}

// TestPasswordResetConfirmCreateAnswersALinkItCouldNotSpend covers a link
// the flow store fails to delete once the password is set: the reset is
// answered as a failure of the server, and the sessions of the account are
// revoked all the same.
func TestPasswordResetConfirmCreateAnswersALinkItCouldNotSpend(t *testing.T) {
	flowCache := &undeletableCache[iamEmailFlowState]{testCache: newTestCache[iamEmailFlowState]()}
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 16, 45, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{12}, 64)))
	t.Cleanup(restore)

	token, err := newEmailFlowToken()
	require.NoError(t, err)
	require.NoError(t, flowCache.Set(t.Context(), emailFlowKey(iamEmailFlowKindPasswordReset, token), iamEmailFlowState{
		Kind:      iamEmailFlowKindPasswordReset,
		UserID:    "user-4",
		Email:     "user@example.com",
		IssuedAt:  now,
		ExpiresAt: now.Add(30 * time.Minute),
	}, 30*time.Minute))

	var invalidated []string
	SetAccountGateway(testAccountGateway{
		getByID: func(_ *gst.ServiceContext, userID string) (*AccountSnapshot, error) {
			return testEmailAccount(userID, "user@example.com", false), nil
		},
		invalidateSessions: func(_ *gst.ServiceContext, userID string) {
			invalidated = append(invalidated, userID)
		},
	})

	svc := &PasswordResetConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	_, err = svc.Create(ctx, &modelemail.PasswordResetConfirmReq{Token: token, NewPassword: "new-password-123"})
	requireServiceError(t, err, http.StatusInternalServerError, failedToConsumePasswordResetFlowMsg)
	require.Equal(t, []string{"user-4"}, invalidated)
}

// undeletableCache is a testCache that fails every delete.
type undeletableCache[T any] struct {
	*testCache[T]
}

func (c *undeletableCache[T]) Delete(context.Context, string) error {
	return errors.New("flow store unavailable")
}

func TestPasswordResetConfirmCreateInvalidToken(t *testing.T) {
	flowCache := newTestCache[iamEmailFlowState]()
	throttleCache := newTestCache[emailThrottleRecord]()
	now := time.Date(2026, 3, 31, 17, 0, 0, 0, time.UTC)
	restore := stubEmailGlobals(flowCache, throttleCache, now, bytes.NewReader(bytes.Repeat([]byte{10}, 64)))
	t.Cleanup(restore)

	svc := &PasswordResetConfirmService{}
	svc.Logger = logger.Fallback("service")
	ctx := gst.NewServiceContext(nil, nil, service.Create)

	rsp, err := svc.Create(ctx, &modelemail.PasswordResetConfirmReq{
		Token:       "missing",
		NewPassword: "new-password-123",
	})
	require.NoError(t, err)
	require.False(t, rsp.Reset)
	require.Equal(t, "invalid or expired password reset token", rsp.Msg)
}
