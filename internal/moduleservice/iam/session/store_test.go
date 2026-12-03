package serviceiamsession_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst"
	modeliamsession "github.com/hydroan/gst/internal/modulemodel/iam/session"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/stretchr/testify/require"
)

func TestTouchSession(t *testing.T) {
	clearSessions(t)

	// The touch interval is the only throttle on the activity stamp, and it is
	// evaluated against the snapshot the caller already holds, so a touch inside
	// the interval must leave the stored snapshot exactly as it was.
	t.Run("skips_touch_inside_interval", func(t *testing.T) {
		now := time.Now().UTC()
		sessionID := "touch-session-recent"
		lastSeenAt := now.Add(-time.Second)
		session := modeliamsession.Session{
			ID:         sessionID,
			UserID:     "user-1",
			IssuedAt:   now.Add(-time.Hour),
			LastSeenAt: lastSeenAt,
			ExpiresAt:  now.Add(time.Hour),
		}
		require.NoError(t, gstredis.Cache[modeliamsession.Session]().Set(t.Context(), serviceiamsession.SessionDataKey(sessionID), session, time.Until(session.ExpiresAt)))

		require.NoError(t, serviceiamsession.Store.TouchSession(t.Context(), sessionID, session, now))

		stored, err := gstredis.Cache[modeliamsession.Session]().Get(t.Context(), serviceiamsession.SessionDataKey(sessionID))
		require.NoError(t, err)
		require.True(t, stored.LastSeenAt.Equal(lastSeenAt))
	})

	t.Run("writes_snapshot_and_index_outside_interval", func(t *testing.T) {
		now := time.Now().UTC()
		sessionID := "touch-session-stale"
		session := modeliamsession.Session{
			ID:         sessionID,
			UserID:     "user-1",
			IssuedAt:   now.Add(-time.Hour),
			LastSeenAt: now.Add(-time.Minute),
			ExpiresAt:  now.Add(time.Hour),
		}
		require.NoError(t, gstredis.Cache[modeliamsession.Session]().Set(t.Context(), serviceiamsession.SessionDataKey(sessionID), session, time.Until(session.ExpiresAt)))

		require.NoError(t, serviceiamsession.Store.TouchSession(t.Context(), sessionID, session, now))

		stored, err := gstredis.Cache[modeliamsession.Session]().Get(t.Context(), serviceiamsession.SessionDataKey(sessionID))
		require.NoError(t, err)
		require.True(t, stored.LastSeenAt.Equal(now))
		require.Equal(t, session.ExpiresAt.UnixMilli(), stored.ExpiresAt.UnixMilli())

		// The snapshot and the last-seen index carry the same activity time, which
		// is what lets the online-window query answer from the index alone.
		indexed, err := gstredis.ZRangeByScore(
			t.Context(),
			serviceiamsession.SessionIndexSeenKey(),
			strconv.FormatInt(now.UnixMilli(), 10),
			strconv.FormatInt(now.UnixMilli(), 10),
		)
		require.NoError(t, err)
		require.Contains(t, indexed, sessionID)
	})

	// A session revoked after the caller loaded it must stay revoked. The touch
	// still holds the snapshot from before the revocation, and writing it back
	// would restore the session until its original expiry — into the seen index
	// only, where the revocations that walk the user and all indexes can no
	// longer find it.
	t.Run("does_not_restore_a_session_revoked_after_it_was_loaded", func(t *testing.T) {
		now := time.Now().UTC()
		sessionID := "touch-session-revoked"
		session := modeliamsession.Session{
			ID:         sessionID,
			UserID:     "user-1",
			IssuedAt:   now.Add(-time.Hour),
			LastSeenAt: now.Add(-time.Minute),
			ExpiresAt:  now.Add(time.Hour),
		}
		require.NoError(t, gstredis.Cache[modeliamsession.Session]().Set(t.Context(), serviceiamsession.SessionDataKey(sessionID), session, time.Until(session.ExpiresAt)))
		require.NoError(t, serviceiamsession.Store.IndexSession(t.Context(), session))

		_, err := serviceiamsession.Store.DeleteSession(t.Context(), sessionID)
		require.NoError(t, err)

		require.NoError(t, serviceiamsession.Store.TouchSession(t.Context(), sessionID, session, now))

		_, err = gstredis.Cache[modeliamsession.Session]().Get(t.Context(), serviceiamsession.SessionDataKey(sessionID))
		require.ErrorIs(t, err, gst.ErrEntryNotFound, "the revoked snapshot must not be written back")
		for _, key := range []string{
			serviceiamsession.SessionIndexUserKey(session.UserID),
			serviceiamsession.SessionIndexAllKey(),
			serviceiamsession.SessionIndexSeenKey(),
		} {
			members, err := gstredis.ZRange(t.Context(), key, 0, -1)
			require.NoError(t, err)
			require.NotContains(t, members, sessionID, "index %s", key)
		}
	})
}

// TestLoadSessionTellsAnUnreadableValueFromAMissingOne pins the answers of
// LoadSession to what the store holds: ErrSnapshotUnreadable for a value that
// is not a snapshot, which the authentication deletes rather than answering
// 500 for, and ErrEntryNotFound once the key is gone.
func TestLoadSessionTellsAnUnreadableValueFromAMissingOne(t *testing.T) {
	clearSessions(t)

	sessionID := "load-session-unreadable"
	key := serviceiamsession.SessionDataKey(sessionID)
	require.NoError(t, gstredis.Set(t.Context(), key, "not a snapshot", time.Hour))
	_, err := serviceiamsession.Store.LoadSession(t.Context(), sessionID)
	// The mark is the errors package's own: testify's ErrorIs asks the
	// standard library, which does not see it.
	require.True(t, errors.Is(err, serviceiamsession.ErrSnapshotUnreadable), "%v", err)
	require.ErrorContains(t, err, "invalid character", "the decoder's own error stays behind the mark")

	require.NoError(t, gstredis.Del(t.Context(), key))
	_, err = serviceiamsession.Store.LoadSession(t.Context(), sessionID)
	require.ErrorIs(t, err, gst.ErrEntryNotFound)
}

func TestIndexSessionSetsIndexTTL(t *testing.T) {
	const lifetime = time.Hour

	previousExpiration := serviceiamsession.GetSessionExpiration()
	serviceiamsession.SetSessionExpiration(lifetime)
	t.Cleanup(func() {
		serviceiamsession.SetSessionExpiration(previousExpiration)
	})

	t.Run("every_index_expires", func(t *testing.T) {
		clearSessions(t)

		now := time.Now().UTC()
		session := modeliamsession.Session{
			ID:         "ttl-session",
			UserID:     "user-ttl",
			IssuedAt:   now,
			LastSeenAt: now,
			ExpiresAt:  now.Add(lifetime),
		}
		require.NoError(t, serviceiamsession.Store.IndexSession(t.Context(), session))

		for _, key := range []string{serviceiamsession.SessionIndexUserKey(session.UserID), serviceiamsession.SessionIndexAllKey()} {
			ttl, err := gstredis.TTL(t.Context(), key)
			require.NoError(t, err)
			require.LessOrEqual(t, ttl, lifetime, key)
			require.Greater(t, ttl, lifetime-time.Minute, key)
		}

		// The last-seen index is scored by activity rather than by expiry, so it
		// has to outlive the sessions themselves by one touch interval.
		seenTTL, err := gstredis.TTL(t.Context(), serviceiamsession.SessionIndexSeenKey())
		require.NoError(t, err)
		require.Greater(t, seenTTL, lifetime)
	})

	t.Run("short_lived_session_keeps_shared_index_alive", func(t *testing.T) {
		clearSessions(t)

		now := time.Now().UTC()
		longLived := modeliamsession.Session{
			ID:         "ttl-session-long",
			UserID:     "user-shared-ttl",
			IssuedAt:   now,
			LastSeenAt: now,
			ExpiresAt:  now.Add(lifetime),
		}
		require.NoError(t, serviceiamsession.Store.IndexSession(t.Context(), longLived))

		shortLived := longLived
		shortLived.ID = "ttl-session-short"
		shortLived.ExpiresAt = now.Add(time.Minute)
		require.NoError(t, serviceiamsession.Store.IndexSession(t.Context(), shortLived))

		// A shared index belongs to every member, so the one with the least time
		// left must not decide when the whole index is reclaimed.
		for _, key := range []string{serviceiamsession.SessionIndexUserKey(longLived.UserID), serviceiamsession.SessionIndexAllKey()} {
			ttl, err := gstredis.TTL(t.Context(), key)
			require.NoError(t, err)
			require.Greater(t, ttl, lifetime-time.Minute, key)
		}
	})
}

func TestIndexSessionPrunesStaleSeenIndex(t *testing.T) {
	clearSessions(t)

	previousExpiration := serviceiamsession.GetSessionExpiration()
	serviceiamsession.SetSessionExpiration(time.Hour)
	t.Cleanup(func() {
		serviceiamsession.SetSessionExpiration(previousExpiration)
	})

	now := time.Now().UTC()
	staleSessionID := "stale-last-seen-session"
	retainedSessionID := "retained-last-seen-session"
	currentSessionID := "current-session"
	require.NoError(t, gstredis.ZAdd(t.Context(), serviceiamsession.SessionIndexSeenKey(), float64(now.Add(-2*time.Hour).UnixMilli()), staleSessionID))
	require.NoError(t, gstredis.ZAdd(t.Context(), serviceiamsession.SessionIndexSeenKey(), float64(now.Add(-30*time.Minute).UnixMilli()), retainedSessionID))

	session := modeliamsession.Session{
		ID:         currentSessionID,
		UserID:     "user-1",
		IssuedAt:   now.Add(-time.Minute),
		LastSeenAt: now,
		ExpiresAt:  now.Add(time.Hour),
	}
	require.NoError(t, serviceiamsession.Store.IndexSession(t.Context(), session))

	seenIndexSessionIDs, err := gstredis.ZRange(t.Context(), serviceiamsession.SessionIndexSeenKey(), 0, -1)
	require.NoError(t, err)
	require.NotContains(t, seenIndexSessionIDs, staleSessionID)
	require.Contains(t, seenIndexSessionIDs, retainedSessionID)
	require.Contains(t, seenIndexSessionIDs, currentSessionID)
}

// TestLoginFailuresAreCountedByScopeWithinTheWindowTheFirstOpened pins the
// three counts of a failed login: one address against one account, the
// account from every address and the address against every account are
// counted apart, and each runs out a fixed time after its first failure,
// which later failures do not move.
func TestLoginFailuresAreCountedByScopeWithinTheWindowTheFirstOpened(t *testing.T) {
	require.NoError(t, serviceiamsession.Store.Purge(t.Context()))

	const window = time.Second
	const address, username = "198.51.100.7", "sample-user"
	scopes := [][2]string{{address, username}, {"", username}, {address, ""}}

	require.EqualValues(t, 1, serviceiamsession.Store.RecordLoginFailure(t.Context(), address, username, window))
	require.EqualValues(t, 1, serviceiamsession.Store.RecordLoginFailure(t.Context(), "", username, window))
	require.EqualValues(t, 1, serviceiamsession.Store.RecordLoginFailure(t.Context(), address, "", window))
	require.EqualValues(t, 2, serviceiamsession.Store.RecordLoginFailure(t.Context(), address, "", window))
	require.EqualValues(t, 1, serviceiamsession.Store.LoginFailures(t.Context(), address, username))
	require.EqualValues(t, 1, serviceiamsession.Store.LoginFailures(t.Context(), "", username))
	require.EqualValues(t, 2, serviceiamsession.Store.LoginFailures(t.Context(), address, ""))
	require.Zero(t, serviceiamsession.Store.LoginFailures(t.Context(), address, "another-user"))
	require.Zero(t, serviceiamsession.Store.LoginFailures(t.Context(), "", ""), "no scope is named")
	// The keys are the ones the document of the module lists.
	for _, key := range []string{
		"iam:login:failure:pair:" + address + ":" + username,
		"iam:login:failure:account:" + username,
		"iam:login:failure:address:" + address,
	} {
		ttl, err := gstredis.TTL(t.Context(), key)
		require.NoError(t, err)
		require.NotEqual(t, gstredis.TTLKeyNotExists, ttl, "the key %q", key)
	}

	// A failure halfway through the window does not carry the counts past
	// the end of it.
	time.Sleep(window / 2)
	for _, scope := range scopes {
		serviceiamsession.Store.RecordLoginFailure(t.Context(), scope[0], scope[1], window)
	}
	time.Sleep(window/2 + 100*time.Millisecond)
	for _, scope := range scopes {
		require.Zero(t, serviceiamsession.Store.LoginFailures(t.Context(), scope[0], scope[1]), "the scope %q", scope)
	}

	// Clearing a scope forgets it and no other.
	for _, scope := range scopes {
		serviceiamsession.Store.RecordLoginFailure(t.Context(), scope[0], scope[1], time.Minute)
	}
	serviceiamsession.Store.ClearLoginFailures(t.Context(), address, username)
	require.Zero(t, serviceiamsession.Store.LoginFailures(t.Context(), address, username))
	require.EqualValues(t, 1, serviceiamsession.Store.LoginFailures(t.Context(), "", username))
	require.EqualValues(t, 1, serviceiamsession.Store.LoginFailures(t.Context(), address, ""))
}

// TestSignupAttemptsAreCountedByAddressWithinTheWindowTheFirstOpened pins
// the count of the attempts at signing up: every address has its own, and it
// runs out a fixed time after its first attempt, which later attempts do not
// move.
func TestSignupAttemptsAreCountedByAddressWithinTheWindowTheFirstOpened(t *testing.T) {
	require.NoError(t, serviceiamsession.Store.Purge(t.Context()))

	const window = time.Second
	const address = "198.51.100.7"

	require.EqualValues(t, 1, serviceiamsession.Store.RecordSignupAttempt(t.Context(), address, window))
	require.EqualValues(t, 1, serviceiamsession.Store.RecordSignupAttempt(t.Context(), "2001:db8:1:2::/64", window))
	// The key is the one the document of the module lists.
	ttl, err := gstredis.TTL(t.Context(), "iam:signup:attempt:"+address)
	require.NoError(t, err)
	require.NotEqual(t, gstredis.TTLKeyNotExists, ttl)

	time.Sleep(window / 2)
	require.EqualValues(t, 2, serviceiamsession.Store.RecordSignupAttempt(t.Context(), address, window))
	time.Sleep(window/2 + 100*time.Millisecond)
	require.EqualValues(t, 1, serviceiamsession.Store.RecordSignupAttempt(t.Context(), address, window))
}
