package serviceiamsession

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst"
	modeliamsession "github.com/hydroan/gst/internal/modulemodel/iam/session"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	"github.com/hydroan/gst/logger"
	gstredis "github.com/hydroan/gst/redis"
	"go.uber.org/zap"
)

// Store is the only path from IAM to Redis.
//
// Every session key, every index, and the user-state cache are reached through
// the methods below, and the key layout they use is private to this file. A
// caller therefore cannot address storage in a way the store does not offer,
// which is what lets the layout change without every call site agreeing to it —
// the previous arrangement, with exported key builders and Redis calls spread
// across a dozen files, could promise neither.
//
// The methods speak in sessions rather than in Redis commands. A caller asks to
// delete a session, not to delete a string and remove three sorted-set members,
// and the invariant that those happen together lives here rather than in each
// caller's memory.
var Store = store{}

type store struct{}

// The Redis key layout, in four namespaces.
//
// Every key names the role it plays before it names what it is keyed by, so a
// prefix scan can address one role at a time and no key is a prefix of another.
//
// The split between them follows what a key is scoped to rather than which code
// writes it. Everything a session owns is reclaimed by dropping
// sessionNamespace; the user-state cache, the login failure counters and the
// signup attempt counters sit outside it because they describe a user, the
// attempts at logging in and those at signing up, and outlive any session
// they affect.
const (
	sessionNamespace          = "iam:session"
	sessionDataNamespace      = sessionNamespace + ":data"
	sessionIndexNamespace     = sessionNamespace + ":index"
	sessionIndexUserNamespace = sessionIndexNamespace + ":user"
	sessionIndexAllNamespace  = sessionIndexNamespace + ":all"
	sessionIndexSeenNamespace = sessionIndexNamespace + ":seen"

	userNamespace      = "iam:user"
	userStateNamespace = userNamespace + ":state"

	loginNamespace               = "iam:login"
	loginFailureNamespace        = loginNamespace + ":failure"
	loginFailurePairNamespace    = loginFailureNamespace + ":pair"
	loginFailureAccountNamespace = loginFailureNamespace + ":account"
	loginFailureAddressNamespace = loginFailureNamespace + ":address"

	signupNamespace        = "iam:signup"
	signupAttemptNamespace = signupNamespace + ":attempt"
)

// sessionTouchInterval is how often a live session refreshes its activity
// stamp. It bounds both the write rate of TouchSession and how far a live
// session's LastSeenAt may lag the present.
const sessionTouchInterval = 30 * time.Second

func namespacedKey(namespace, id string) string {
	return fmt.Sprintf("%s:%s", namespace, id)
}

func sessionDataKey(sessionID string) string { return namespacedKey(sessionDataNamespace, sessionID) }

func sessionIndexUserKey(userID string) string {
	return namespacedKey(sessionIndexUserNamespace, userID)
}
func sessionIndexAllKey() string        { return sessionIndexAllNamespace }
func sessionIndexSeenKey() string       { return sessionIndexSeenNamespace }
func userStateKey(userID string) string { return namespacedKey(userStateNamespace, userID) }

// loginFailureKey returns the key of the failed logins of one scope: those
// from address against username; with an empty address, those against
// username from every address; with an empty username, those from address
// against every account. The address leads the key of a pair: it is an
// address or a network as netip prints one, which no username can make read
// as another.
func loginFailureKey(address, username string) string {
	switch {
	case address == "":
		return namespacedKey(loginFailureAccountNamespace, username)
	case username == "":
		return namespacedKey(loginFailureAddressNamespace, address)
	default:
		return namespacedKey(loginFailurePairNamespace, address+":"+username)
	}
}

// UserState is the mutable user state an authenticated request has to confirm
// before a session may keep going.
//
// It is cached separately from the session snapshot because it belongs to the
// user: one entry answers for every session that user holds, and it outlives
// any of them.
type UserState struct {
	Status             modeliamuser.UserStatus `json:"status"`
	MustChangePassword bool                    `json:"must_change_password"`
}

// ---------- session snapshots ----------

// errSnapshotUnreadable marks a stored session value that is not a snapshot:
// bytes the store answered with that do not decode, which no retry changes.
var errSnapshotUnreadable = errors.New("session snapshot cannot be read")

// LoadSession returns the stored snapshot of a session: gst.ErrEntryNotFound
// when the store holds none, an error marked errSnapshotUnreadable when what
// it holds is not a snapshot, and the store's own error when it did not
// answer. The value is read raw and decoded here, where the last two tell
// apart; the typed cache answers a value it cannot decode and a store it
// cannot reach with the same error. SaveSession and TouchSession write the
// snapshot the same way, so one codec reads and writes it.
func (store) LoadSession(ctx context.Context, sessionID string) (modeliamsession.Session, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return modeliamsession.Session{}, gst.ErrEntryNotFound
	}
	data, err := gstredis.Get(ctx, sessionDataKey(sessionID))
	if err != nil {
		if errors.Is(err, gstredis.ErrKeyNotExists) {
			return modeliamsession.Session{}, gst.ErrEntryNotFound
		}
		return modeliamsession.Session{}, err
	}
	var current modeliamsession.Session
	if err = json.Unmarshal(data, &current); err != nil {
		return modeliamsession.Session{}, errors.Mark(err, errSnapshotUnreadable)
	}
	return current, nil
}

// deleteUnreadableSnapshot removes the stored value of a session that is not
// a snapshot, and the index members keyed by its id. The owner's index keeps
// its member: the owner is only known from the snapshot, and a member no
// snapshot backs is what every read of an index prunes.
func deleteUnreadableSnapshot(ctx context.Context, sessionID string) error {
	if err := gstredis.Del(ctx, sessionDataKey(sessionID)); err != nil {
		return err
	}
	return Store.DropSessionIndexes(ctx, "", sessionID)
}

// SaveSession writes a session snapshot with the given lifetime.
func (store) SaveSession(ctx context.Context, sessionData modeliamsession.Session, ttl time.Duration) error {
	if sessionData.ID == "" {
		return gst.NewError(http.StatusInternalServerError, sessionIDRequiredMsg)
	}
	if ttl < 0 {
		return gst.NewError(http.StatusInternalServerError, sessionTTLNegativeMsg)
	}
	payload, err := json.Marshal(sessionData)
	if err != nil {
		return gst.NewErrorWithCause(http.StatusInternalServerError, failedToStoreSessionMsg, err)
	}
	if err = gstredis.Set(ctx, sessionDataKey(sessionData.ID), payload, ttl); err != nil {
		return gst.NewErrorWithCause(http.StatusInternalServerError, failedToStoreSessionMsg, err)
	}
	return nil
}

// DeleteSession removes a session snapshot and every index member pointing at
// it, and returns the snapshot it deleted.
//
// The snapshot is read before the delete because the indexes are keyed by the
// owner it names; without it the per-user index could not be cleaned and would
// keep a member no snapshot backs.
func (store) DeleteSession(ctx context.Context, sessionID string) (modeliamsession.Session, error) {
	if sessionID == "" {
		return modeliamsession.Session{}, nil
	}

	sessionData, err := Store.LoadSession(ctx, sessionID)
	if err != nil {
		return modeliamsession.Session{}, err
	}
	if err = gstredis.Del(ctx, sessionDataKey(sessionID)); err != nil {
		return sessionData, err
	}
	if err = Store.DropSessionIndexes(ctx, sessionData.UserID, sessionID); err != nil {
		return sessionData, err
	}

	return sessionData, nil
}

// ---------- session indexes ----------

// IndexSession adds a session to every index and refreshes the index lifetimes.
//
// The user and global indexes are scored by ExpiresAt so read paths can drop
// spent members before loading snapshots; the seen index is scored by
// LastSeenAt so an online-window query can answer from the index alone.
//
// Pruning keeps each index's contents honest and the ttl keeps the key itself
// from outliving every session it names. The two are not interchangeable: Redis
// expires whole keys and never individual sorted-set members, so without the
// sweep an index accumulates ids that resolve to nothing, and without the ttl
// an index nobody reads is never reclaimed at all.
//
// Every index is a shared key, so its lifetime is a property of the module and
// not of the session being written: it comes from the configured session
// lifetime rather than from this session's remaining time. Deriving it from the
// member would let a session with little time left cut short a key that older,
// longer-lived members still depend on.
//
// A partial write is undone. An index missing a live session is a session that
// cannot be listed or revoked, which is worse than a login that failed.
func (store) IndexSession(ctx context.Context, sessionData modeliamsession.Session) error {
	if sessionData.UserID == "" || sessionData.ID == "" {
		return nil
	}
	// A login is the one moment cheap enough to sweep the global seen index on;
	// failing to sweep is no reason to fail the login.
	_ = pruneIndex(ctx, sessionIndexSeenKey(), seenIndexCutoff(time.Now()))
	if time.Until(sessionData.ExpiresAt) <= 0 {
		return errors.New("session expired")
	}

	score := float64(sessionData.ExpiresAt.UnixMilli())
	userKey := sessionIndexUserKey(sessionData.UserID)
	if err := gstredis.ZAdd(ctx, userKey, score, sessionData.ID); err != nil {
		return indexSessionError(err)
	}

	undo := func() { _ = Store.DropSessionIndexes(ctx, sessionData.UserID, sessionData.ID) }
	if err := gstredis.ZAdd(ctx, sessionIndexAllKey(), score, sessionData.ID); err != nil {
		undo()
		return indexSessionError(err)
	}
	if err := gstredis.ZAdd(ctx, sessionIndexSeenKey(), float64(sessionData.LastSeenAt.UnixMilli()), sessionData.ID); err != nil {
		undo()
		return indexSessionError(err)
	}
	if err := gstredis.Expire(ctx, userKey, indexRetention()); err != nil {
		undo()
		return indexSessionError(err)
	}
	if err := gstredis.Expire(ctx, sessionIndexAllKey(), indexRetention()); err != nil {
		undo()
		return indexSessionError(err)
	}
	if err := gstredis.Expire(ctx, sessionIndexSeenKey(), seenIndexRetention()); err != nil {
		undo()
		return indexSessionError(err)
	}
	return nil
}

func indexSessionError(err error) error {
	return errors.Wrap(err, "failed to index session")
}

// DropSessionIndexes removes a session id from every index pointing at it.
//
// An empty userID skips the per-user index, for callers holding nothing but a
// member of a global index and no snapshot to name its owner.
func (store) DropSessionIndexes(ctx context.Context, userID, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	if userID != "" {
		if err := gstredis.ZRem(ctx, sessionIndexUserKey(userID), sessionID); err != nil {
			return dropIndexError(err)
		}
	}
	if err := gstredis.ZRem(ctx, sessionIndexAllKey(), sessionID); err != nil {
		return dropIndexError(err)
	}
	if err := gstredis.ZRem(ctx, sessionIndexSeenKey(), sessionID); err != nil {
		return dropIndexError(err)
	}
	return nil
}

// DropUserSessionIndexMember removes one id from a user's index without
// touching the global ones.
//
// It exists for a member that is wrong rather than spent: an id indexed under a
// user the snapshot says it does not belong to. The global indexes still name
// it correctly, so they are left alone.
func (store) DropUserSessionIndexMember(ctx context.Context, userID, sessionID string) error {
	if userID == "" || sessionID == "" {
		return nil
	}
	if err := gstredis.ZRem(ctx, sessionIndexUserKey(userID), sessionID); err != nil {
		return dropIndexError(err)
	}
	return nil
}

func dropIndexError(err error) error {
	return gst.NewErrorWithCause(http.StatusInternalServerError, failedToRemoveSessionIndexMsg, err)
}

// ListUserSessionIDs returns the indexed session ids of a user, spent members
// swept first.
func (store) ListUserSessionIDs(ctx context.Context, userID string) ([]string, error) {
	if userID == "" {
		return make([]string, 0), nil
	}
	userKey := sessionIndexUserKey(userID)
	if err := pruneIndex(ctx, userKey, time.Now()); err != nil {
		return nil, err
	}
	sessionIDs, err := gstredis.ZRange(ctx, userKey, 0, -1)
	if err != nil {
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToListUserSessionsMsg, err)
	}
	return sessionIDs, nil
}

// ListAllSessionIDs returns every indexed session id, spent members swept
// first.
func (store) ListAllSessionIDs(ctx context.Context) ([]string, error) {
	if err := pruneIndex(ctx, sessionIndexAllKey(), time.Now()); err != nil {
		return nil, err
	}
	sessionIDs, err := gstredis.ZRange(ctx, sessionIndexAllKey(), 0, -1)
	if err != nil {
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToListSessionsMsg, err)
	}
	return sessionIDs, nil
}

// ListSeenSessionIDs returns the session ids last active at or after since.
//
// These are candidates, not answers: the seen index can outlive the snapshots
// it names, so callers still load and validate each one.
func (store) ListSeenSessionIDs(ctx context.Context, since time.Time) ([]string, error) {
	if since.IsZero() {
		return make([]string, 0), nil
	}
	// Sweeping is hygiene for a query that already filters by score, so its
	// failure is not this caller's answer to give.
	_ = pruneIndex(ctx, sessionIndexSeenKey(), seenIndexCutoff(time.Now()))
	sessionIDs, err := gstredis.ZRangeByScore(
		ctx,
		sessionIndexSeenKey(),
		strconv.FormatInt(since.UnixMilli(), 10),
		"+inf",
	)
	if err != nil {
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToListOnlineSessionsMsg, err)
	}
	return sessionIDs, nil
}

// pruneIndex removes members scored before cutoff from an index.
//
// The cutoff is what the caller's index means by stale, because the two index
// families are scored differently: the user and global indexes carry ExpiresAt,
// so anything scored before now is spent; the seen index carries LastSeenAt, so
// staleness is bounded by seenIndexCutoff instead.
func pruneIndex(ctx context.Context, key string, cutoff time.Time) error {
	if err := gstredis.ZRemRangeByScore(ctx, key, "-inf", strconv.FormatInt(cutoff.UnixMilli(), 10)); err != nil {
		return gst.NewErrorWithCause(http.StatusInternalServerError, failedToPruneExpiredSessionsMsg, err)
	}
	return nil
}

// indexRetention is how long an index key has to outlive the write that last
// extended it before nothing it holds can describe a live session.
//
// A session cannot outlive the configured lifetime, so an index scored by
// ExpiresAt is spent one lifetime after its newest member was added.
func indexRetention() time.Duration {
	return GetSessionExpiration()
}

// seenIndexRetention is the same span for the seen index, which is scored by
// activity rather than by expiry.
//
// A live session's LastSeenAt lags the present by at most one touch interval,
// because that is how often it is refreshed, so the seen index stays meaningful
// for one interval longer than the session lifetime itself.
func seenIndexRetention() time.Duration {
	return GetSessionExpiration() + sessionTouchInterval
}

// seenIndexCutoff returns the activity timestamp before which a member of the
// seen index cannot belong to a live session. It is the member-level
// counterpart of seenIndexRetention, and both read the same span so a member
// and the key holding it cannot disagree about staleness.
func seenIndexCutoff(now time.Time) time.Time {
	return now.Add(-seenIndexRetention())
}

// ---------- activity ----------

// TouchSession refreshes LastSeenAt for a session at most once per touch
// interval, and only while the session is still stored.
//
// The interval is enforced against the snapshot the caller already holds, so a
// request inside the interval costs nothing: the comparison happens before any
// Redis command is sent, and that is what keeps a per-request activity stamp
// from turning into a per-request snapshot rewrite.
//
// Concurrent requests that all read the same interval-old snapshot each write,
// rather than one of them taking a lock and the rest standing down. They write
// timestamps milliseconds apart into a field nothing reads for ordering, so the
// last write winning is the whole of the resolution the field needs.
func (store) TouchSession(ctx context.Context, sessionID string, sessionData modeliamsession.Session, now time.Time) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	if now.Sub(sessionData.LastSeenAt) < sessionTouchInterval {
		return nil
	}

	ttl := time.Until(sessionData.ExpiresAt)
	if ttl <= 0 {
		_, _ = Store.DeleteSession(ctx, sessionID)
		return gst.ErrEntryNotFound
	}

	sessionData.LastSeenAt = now
	payload, err := json.Marshal(sessionData)
	if err != nil {
		return touchSessionError(errors.WithStack(err))
	}
	// Only a snapshot that is still stored is refreshed. The caller loaded this
	// one before the write and the session may have been revoked since; a plain
	// set would put it back until its original expiry, and back into the seen
	// index alone, out of reach of the revocations that walk the user and all
	// indexes. A snapshot already gone stays gone: this request was
	// authenticated before the revocation, and the next one finds nothing to
	// load. The value is the JSON LoadSession reads the snapshot back from.
	written, err := gstredis.SetXX(ctx, sessionDataKey(sessionID), string(payload), ttl)
	if err != nil {
		return touchSessionError(err)
	}
	if !written {
		return nil
	}
	if err = gstredis.ZAdd(ctx, sessionIndexSeenKey(), float64(now.UnixMilli()), sessionID); err != nil {
		return touchSessionError(err)
	}
	_ = pruneIndex(ctx, sessionIndexSeenKey(), seenIndexCutoff(now))
	return nil
}

func touchSessionError(err error) error {
	return gst.NewErrorWithCause(http.StatusInternalServerError, failedToTouchSessionMsg, err)
}

// ---------- bulk revocation ----------

// DeleteUserSessions revokes every session a user holds and drops the cached
// user state along with them.
//
// A snapshot the index names but Redis no longer has is a stale member, not a
// failure: it is swept and the remaining sessions are still deleted, which is
// what keeps the operation idempotent for a caller retrying after a partial
// run.
func (store) DeleteUserSessions(ctx context.Context, userID string) error {
	if userID == "" {
		return nil
	}
	Store.DropUserState(ctx, userID)

	if err := deleteUserSessions(ctx, userID, ""); err != nil {
		return err
	}
	if err := gstredis.Del(ctx, sessionIndexUserKey(userID)); err != nil {
		return gst.NewErrorWithCause(http.StatusInternalServerError, failedToDeleteUserSessionIndexMsg, err)
	}
	return nil
}

// DeleteUserSessionsExcept revokes every session a user holds but one.
//
// The kept session's index member is why the index key survives here while
// DeleteUserSessions drops it outright.
func (store) DeleteUserSessionsExcept(ctx context.Context, userID, keepSessionID string) error {
	if userID == "" {
		return nil
	}
	return deleteUserSessions(ctx, userID, keepSessionID)
}

func deleteUserSessions(ctx context.Context, userID, keepSessionID string) error {
	sessionIDs, err := Store.ListUserSessionIDs(ctx, userID)
	if err != nil {
		return err
	}

	for i := range sessionIDs {
		sessionID := sessionIDs[i]
		if sessionID == "" || sessionID == keepSessionID {
			continue
		}
		if _, err = Store.DeleteSession(ctx, sessionID); err != nil {
			if errors.Is(err, gst.ErrEntryNotFound) {
				_ = Store.DropSessionIndexes(ctx, userID, sessionID)
				continue
			}
			return gst.NewErrorWithCause(http.StatusInternalServerError, failedToDeleteSessionMsg, err)
		}
	}
	return nil
}

// ---------- user state ----------

// LoadUserState returns the cached user state, reporting whether it was there.
//
// A cache that cannot be read is reported as a miss rather than as an error:
// the caller's fallback is to read the database, which is the answer the cache
// was standing in for anyway.
func (store) LoadUserState(ctx context.Context, userID string) (UserState, bool) {
	state, err := gstredis.Cache[UserState]().Get(ctx, userStateKey(userID))
	if err == nil {
		return state, true
	}
	if !errors.Is(err, gst.ErrEntryNotFound) {
		logStoreWarning("failed to load iam user state cache", userID, err)
	}
	return UserState{}, false
}

// SaveUserState caches the user state for the configured ttl.
//
// A cache that refuses the write is not an error the caller has to answer for:
// the state it was given is already the truth, and the next request pays for a
// database read instead.
func (store) SaveUserState(ctx context.Context, userID string, state UserState) {
	if err := gstredis.Cache[UserState]().Set(ctx, userStateKey(userID), state, GetSessionUserStateTTL()); err != nil {
		logStoreWarning("failed to cache iam user state", userID, err)
	}
}

// DropUserState invalidates the cached user state of a user.
//
// Anything that changes a user's status, credentials, or existence has to call
// this, or the change only takes effect once the entry expires on its own.
// Best-effort by design: callers run it after a change that already happened,
// so a Redis failure must not fail their request, and the ttl is the backstop.
func (store) DropUserState(ctx context.Context, userID string) {
	if userID == "" {
		return
	}
	_ = gstredis.Del(ctx, userStateKey(userID))
}

// ---------- login failures ----------

// LoginFailures returns how many failed logins one scope has on record: those
// from address against username; with an empty address, those against
// username from every address; with an empty username, those from address
// against every account. With neither there is no scope, and it returns zero.
//
// A counter that cannot be read answers zero. The alternative is refusing every
// login while Redis is unwell, which turns a degraded cache into an outage, and
// the account is still protected by the password itself.
func (store) LoginFailures(ctx context.Context, address, username string) int64 {
	if address == "" && username == "" {
		return 0
	}
	key := loginFailureKey(address, username)
	count, err := gstredis.GetInt(ctx, key)
	if err != nil {
		if !errors.Is(err, gstredis.ErrKeyNotExists) {
			logStoreWarning("failed to read iam login failure count", key, err)
		}
		return 0
	}
	return count
}

// RecordLoginFailure counts one failed login in the scope address and
// username name, the one LoginFailures reads with them, and returns its new
// total.
//
// The window starts at the first failure and is not extended by later ones, so
// a scope refused for its failures is always let in again a fixed time after
// they began. Extending it on every attempt would let an attacker hold an
// account locked indefinitely by continuing to fail against it.
//
// A failure that cannot be counted is logged and answers zero: it refuses
// nothing, as a count that cannot be read does.
func (store) RecordLoginFailure(ctx context.Context, address, username string, window time.Duration) int64 {
	if address == "" && username == "" {
		return 0
	}
	key := loginFailureKey(address, username)
	count, err := gstredis.IncrFixedWindow(ctx, key, window)
	if err != nil {
		logStoreWarning("failed to count iam login failure", key, err)
		return 0
	}
	return count
}

// ClearLoginFailures forgets the failed logins of the scope address and
// username name, the one LoginFailures reads with them.
func (store) ClearLoginFailures(ctx context.Context, address, username string) {
	if address == "" && username == "" {
		return
	}
	_ = gstredis.Del(ctx, loginFailureKey(address, username))
}

// ---------- signup attempts ----------

// RecordSignupAttempt counts one attempt at signing up from address and
// returns how many its window holds, this one included.
//
// The window opens with the first attempt and is not extended by later ones,
// so an address refused for its attempts is always let sign up again a fixed
// time after they began.
//
// An attempt that cannot be counted is logged and answers zero: signing up
// does not stop while Redis is unwell.
func (store) RecordSignupAttempt(ctx context.Context, address string, window time.Duration) int64 {
	key := namespacedKey(signupAttemptNamespace, address)
	count, err := gstredis.IncrFixedWindow(ctx, key, window)
	if err != nil {
		logStoreWarning("failed to count iam signup attempt", key, err)
		return 0
	}
	return count
}

// logStoreWarning reports a storage failure the caller is not expected to act
// on, which is why it is logged here rather than returned.
//
// It writes to the application logger rather than to zap's global. The global
// mirrors to stdout and is what the framework's own startup and middleware use;
// this is service code, and its output belongs in the application log with the
// rest of what a request did.
//
// logger.App() stays nil until logger initialization, so storage reached before
// then must not require a configured logger to stay safe.
func logStoreWarning(msg, subject string, err error) {
	if logger.App() == nil {
		return
	}
	logger.App().Warnz(msg, zap.String("subject", subject), zap.Error(err))
}
