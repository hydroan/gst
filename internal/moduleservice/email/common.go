package serviceemail

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/go-playground/validator/v10"
	"github.com/hydroan/gst"
	gstredis "github.com/hydroan/gst/redis"
)

type iamEmailFlowKind string

const (
	iamEmailFlowKindVerification  iamEmailFlowKind = "verification"
	iamEmailFlowKindPasswordReset iamEmailFlowKind = "password_reset"
	iamEmailFlowKindChangeConfirm iamEmailFlowKind = "change_confirm"
	iamEmailFlowKindChangeCancel  iamEmailFlowKind = "change_cancel"
)

type emailThrottleAction string

const (
	emailThrottleRequest emailThrottleAction = "request"
	emailThrottleResend  emailThrottleAction = "resend"
)

type iamEmailFlowState struct {
	Kind      iamEmailFlowKind `json:"kind"`
	UserID    string           `json:"user_id,omitempty"`
	Email     string           `json:"email,omitempty"`
	NewEmail  string           `json:"new_email,omitempty"`
	OldEmail  string           `json:"old_email,omitempty"`
	Metadata  map[string]any   `json:"metadata,omitempty"`
	IssuedAt  time.Time        `json:"issued_at"`
	ExpiresAt time.Time        `json:"expires_at"`
}

type emailThrottleRecord struct {
	Kind        iamEmailFlowKind    `json:"kind"`
	Action      emailThrottleAction `json:"action"`
	Scope       string              `json:"scope"`
	CreatedAt   time.Time           `json:"created_at"`
	AvailableAt time.Time           `json:"available_at"`
}

type emailPolicy struct {
	VerificationTokenTTL  time.Duration
	PasswordResetTokenTTL time.Duration
	ChangeTokenTTL        time.Duration
	RequestCooldown       time.Duration
	ResendCooldown        time.Duration
}

type emailDelivery struct {
	To       string         `json:"to"`
	Subject  string         `json:"subject,omitempty"`
	TextBody string         `json:"text_body,omitempty"`
	HTMLBody string         `json:"html_body,omitempty"`
	Template string         `json:"template,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
}

type iamEmailDeliverySender interface {
	Send(context.Context, emailDelivery) error
}

type noopEmailSender struct{}

func (noopEmailSender) Send(context.Context, emailDelivery) error { return nil }

var (
	errEmailFlowNotFound    = errors.New("email flow not found")
	errEmailFlowExpired     = errors.New("email flow expired")
	errEmailFlowThrottled   = errors.New("email flow throttled")
	errEmailFlowKindInvalid = errors.New("email flow kind invalid")

	defaultEmailPolicy = emailPolicy{
		VerificationTokenTTL:  24 * time.Hour,
		PasswordResetTokenTTL: 30 * time.Minute,
		ChangeTokenTTL:        30 * time.Minute,
		RequestCooldown:       1 * time.Minute,
		ResendCooldown:        30 * time.Second,
	}

	emailNow                                  = func() time.Time { return time.Now().UTC() }
	emailRandomReader                         = rand.Reader
	emailFlowCache                            = func() gst.Cache[iamEmailFlowState] { return gstredis.Cache[iamEmailFlowState]() }
	emailThrottleCache                        = func() gst.Cache[emailThrottleRecord] { return gstredis.Cache[emailThrottleRecord]() }
	activeEmailSender  iamEmailDeliverySender = noopEmailSender{}
)

func dispatchEmail(ctx context.Context, delivery emailDelivery) error {
	delivery.To = normalizeEmailScope(delivery.To)
	if delivery.To == "" {
		return errors.New("email recipient is required")
	}
	return activeEmailSender.Send(ctx, delivery)
}

func issueEmailFlow(ctx context.Context, kind iamEmailFlowKind, flow iamEmailFlowState) (string, iamEmailFlowState, error) {
	if !validEmailFlowKind(kind) {
		return "", iamEmailFlowState{}, errEmailFlowKindInvalid
	}
	ttl := defaultEmailPolicy.tokenTTL(kind)

	token, err := newEmailFlowToken()
	if err != nil {
		return "", iamEmailFlowState{}, errors.Wrap(err, "generate email flow token")
	}

	now := emailNow()
	flow.Kind = kind
	flow.Email = normalizeEmailScope(flow.Email)
	flow.NewEmail = normalizeEmailScope(flow.NewEmail)
	flow.OldEmail = normalizeEmailScope(flow.OldEmail)
	flow.IssuedAt = now
	flow.ExpiresAt = now.Add(ttl)

	if err = emailFlowCache().Set(ctx, emailFlowKey(kind, token), flow, ttl); err != nil {
		return "", iamEmailFlowState{}, errors.Wrap(err, "store email flow")
	}

	return token, flow, nil
}

func loadEmailFlow(ctx context.Context, kind iamEmailFlowKind, token string) (iamEmailFlowState, error) {
	if !validEmailFlowKind(kind) {
		return iamEmailFlowState{}, errEmailFlowKindInvalid
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return iamEmailFlowState{}, errEmailFlowNotFound
	}

	flow, err := emailFlowCache().Get(ctx, emailFlowKey(kind, token))
	if err != nil {
		if errors.Is(err, gst.ErrEntryNotFound) {
			return iamEmailFlowState{}, errEmailFlowNotFound
		}
		return iamEmailFlowState{}, errors.Wrap(err, "load email flow")
	}
	if flow.Kind != kind {
		return iamEmailFlowState{}, errEmailFlowKindInvalid
	}
	if !flow.ExpiresAt.IsZero() && !flow.ExpiresAt.After(emailNow()) {
		_ = emailFlowCache().Delete(ctx, emailFlowKey(kind, token))
		return iamEmailFlowState{}, errEmailFlowExpired
	}

	return flow, nil
}

func consumeEmailFlow(ctx context.Context, kind iamEmailFlowKind, token string) (iamEmailFlowState, error) {
	flow, err := loadEmailFlow(ctx, kind, token)
	if err != nil {
		return iamEmailFlowState{}, err
	}
	if err = discardEmailFlow(ctx, kind, token); err != nil {
		return iamEmailFlowState{}, err
	}
	return flow, nil
}

// discardEmailFlow deletes the flow of kind that token names, spending the
// token.
func discardEmailFlow(ctx context.Context, kind iamEmailFlowKind, token string) error {
	if err := emailFlowCache().Delete(ctx, emailFlowKey(kind, strings.TrimSpace(token))); err != nil {
		return errors.Wrap(err, "consume email flow")
	}
	return nil
}

func reserveEmailThrottle(ctx context.Context, kind iamEmailFlowKind, action emailThrottleAction, scope string, cooldown time.Duration) (time.Duration, error) {
	if !validEmailFlowKind(kind) {
		return 0, errEmailFlowKindInvalid
	}
	if cooldown <= 0 {
		cooldown = defaultEmailPolicy.cooldown(action)
	}
	scope = normalizeEmailScope(scope)
	if scope == "" {
		return 0, errors.New("email throttle scope is required")
	}

	key := emailThrottleKey(kind, action, scope)
	record, err := emailThrottleCache().Get(ctx, key)
	if err == nil {
		if wait := record.AvailableAt.Sub(emailNow()); wait > 0 {
			return wait, errEmailFlowThrottled
		}
	} else if !errors.Is(err, gst.ErrEntryNotFound) {
		return 0, errors.Wrap(err, "load email throttle")
	}

	now := emailNow()
	record = emailThrottleRecord{
		Kind:        kind,
		Action:      action,
		Scope:       scope,
		CreatedAt:   now,
		AvailableAt: now.Add(cooldown),
	}
	if err = emailThrottleCache().Set(ctx, key, record, cooldown); err != nil {
		return 0, errors.Wrap(err, "store email throttle")
	}

	return 0, nil
}

func publicAcceptedMessage(kind iamEmailFlowKind) string {
	switch kind {
	case iamEmailFlowKindPasswordReset:
		return "If the email is eligible, a password reset message will be sent shortly."
	default:
		return "If the email is eligible, a verification message will be sent shortly."
	}
}

func emailFlowKey(kind iamEmailFlowKind, token string) string {
	return strings.Join([]string{"iam", "email", "flow", string(kind), strings.TrimSpace(token)}, ":")
}

func emailThrottleKey(kind iamEmailFlowKind, action emailThrottleAction, scope string) string {
	return strings.Join([]string{"iam", "email", "throttle", string(kind), string(action), normalizeEmailScope(scope)}, ":")
}

func newEmailFlowToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := io.ReadFull(emailRandomReader, buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func emailServiceContext(ctx *gst.ServiceContext) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func normalizeEmailScope(scope string) string {
	return strings.ToLower(strings.TrimSpace(scope))
}

// normalizeAccountEmail normalizes an email address loaded from the host user
// store.
func normalizeAccountEmail(email string) string {
	return normalizeEmailScope(email)
}

// addressRules judges an address by the rules of go-playground/validator,
// the library a binding tag is read by.
var addressRules = validator.New()

// maxEmailAddressLength is the length of the longest address SMTP carries, in
// the octets RFC 5321 counts it in: a path, the address and the two angle
// brackets around it, is at most 256 octets. The rules of the library count a
// length in characters, which an address beyond ASCII has fewer of.
const maxEmailAddressLength = 254

// isEmailAddress reports whether email, an address normalized by
// normalizeEmailScope, is an email address, by the rule a binding tag names
// email, short enough for SMTP to carry: at most 254 octets. The flows judge
// the address here and the request types declare it required and no more: a
// rule of theirs would judge the address as it was sent, the whitespace
// around it included, where a flow takes the address it holds.
func isEmailAddress(email string) bool {
	return len(email) <= maxEmailAddressLength && addressRules.Var(email, "required,email") == nil
}

func validEmailFlowKind(kind iamEmailFlowKind) bool {
	switch kind {
	case iamEmailFlowKindVerification, iamEmailFlowKindPasswordReset, iamEmailFlowKindChangeConfirm, iamEmailFlowKindChangeCancel:
		return true
	default:
		return false
	}
}

func (p emailPolicy) tokenTTL(kind iamEmailFlowKind) time.Duration {
	switch kind {
	case iamEmailFlowKindVerification:
		if p.VerificationTokenTTL > 0 {
			return p.VerificationTokenTTL
		}
	case iamEmailFlowKindPasswordReset:
		if p.PasswordResetTokenTTL > 0 {
			return p.PasswordResetTokenTTL
		}
	case iamEmailFlowKindChangeConfirm, iamEmailFlowKindChangeCancel:
		if p.ChangeTokenTTL > 0 {
			return p.ChangeTokenTTL
		}
	}
	return 30 * time.Minute
}

func (p emailPolicy) cooldown(action emailThrottleAction) time.Duration {
	switch action {
	case emailThrottleResend:
		if p.ResendCooldown > 0 {
			return p.ResendCooldown
		}
	default:
		if p.RequestCooldown > 0 {
			return p.RequestCooldown
		}
	}
	return 30 * time.Second
}
