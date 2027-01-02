-- name: CreateSession :exec
INSERT INTO authn.sessions (id, user_id, refresh_token_hash, expires_at, created_at)
VALUES (@id, @user_id, @refresh_token_hash, @expires_at, @now);

-- name: ActiveSession :one
-- Runs on every request. No row means the user must sign in again.
SELECT (u.onboarded_at IS NOT NULL)::boolean AS onboarded FROM authn.sessions s
JOIN authn.users u ON u.id = s.user_id
WHERE s.id = @id AND s.user_id = @user_id
  AND s.revoked_at IS NULL AND s.expires_at > @now AND u.status = 'active';

-- name: LockActiveSession :one
SELECT s.user_id, s.refresh_token_hash, s.previous_hash, s.rotated_at FROM authn.sessions s
JOIN authn.users u ON u.id = s.user_id
WHERE s.id = @id AND s.revoked_at IS NULL AND s.expires_at > @now AND u.status = 'active'
FOR UPDATE OF s;

-- name: RotateRefreshToken :exec
UPDATE authn.sessions
SET previous_hash = refresh_token_hash, rotated_at = @now,
    refresh_token_hash = @refresh_token_hash, expires_at = @expires_at
WHERE id = @id;

-- name: ReplaceRefreshToken :exec
-- For a token used again within the grace period. previous_hash and rotated_at
-- stay, so using it does not extend the period.
UPDATE authn.sessions
SET refresh_token_hash = @refresh_token_hash, expires_at = @expires_at
WHERE id = @id;

-- name: EndSession :exec
-- Also deletes the phone's device, so it gets no more pushes.
WITH ended AS (
  UPDATE authn.sessions s SET revoked_at = @now::timestamptz
  WHERE s.id = @id AND s.revoked_at IS NULL
  RETURNING s.user_id, s.device_id
)
DELETE FROM authn.devices d USING ended e
WHERE d.id = e.device_id AND d.user_id = e.user_id;

-- name: DeleteOldSessions :one
-- Also deletes the devices of sessions that expired, and returns the number of
-- sessions. Ending a session has already deleted its device, and the phone may have
-- registered again since.
WITH old AS (
  DELETE FROM authn.sessions
  WHERE id IN (
    SELECT o.id FROM authn.sessions o
    WHERE o.expires_at < @ended_before OR o.revoked_at < @ended_before
    LIMIT @page_size
  )
  RETURNING user_id, device_id, revoked_at
), devices AS (
  DELETE FROM authn.devices d USING old
  WHERE d.id = old.device_id AND d.user_id = old.user_id AND old.revoked_at IS NULL
)
SELECT count(*) FROM old;

-- name: LockEmail :exec
-- Until the transaction ends, others that lock the same email wait. It stops two
-- sign-ins at once from creating two accounts for one email.
SELECT pg_advisory_xact_lock(hashtextextended('authn.email:' || @email::text, 0));

-- name: NewestLoginCodeTime :one
SELECT created_at FROM authn.login_codes
WHERE email_hash = @email_hash
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: CreateLoginCode :exec
INSERT INTO authn.login_codes (id, email_hash, code_hash, expires_at, created_at)
VALUES (@id, @email_hash, @code_hash, @expires_at, @now);

-- name: LockNewestLoginCode :one
-- The lock makes guesses sent at the same time take turns, so each one counts.
SELECT id, code_hash, attempts, expires_at, used_at FROM authn.login_codes
WHERE email_hash = @email_hash
ORDER BY created_at DESC, id DESC LIMIT 1
FOR UPDATE;

-- name: CountWrongTry :exec
UPDATE authn.login_codes SET attempts = attempts + 1 WHERE id = @id;

-- name: UseLoginCode :exec
UPDATE authn.login_codes SET used_at = @now::timestamptz WHERE id = @id;

-- name: DeleteLoginCode :exec
DELETE FROM authn.login_codes WHERE id = @id;

-- name: DeleteOldLoginCodes :execrows
DELETE FROM authn.login_codes
WHERE id IN (SELECT o.id FROM authn.login_codes o WHERE o.expires_at < @expired_before LIMIT @page_size);

-- name: UserByIdentity :one
SELECT user_id FROM authn.auth_identities
WHERE provider = @provider AND provider_id = @provider_id;

-- name: UserByVerifiedEmail :one
SELECT user_id FROM authn.auth_identities
WHERE verified_email = @email::citext
ORDER BY created_at, id LIMIT 1;

-- name: CreateIdentity :exec
INSERT INTO authn.auth_identities (id, user_id, provider, provider_id, verified_email, created_at)
VALUES (@id, @user_id, @provider, @provider_id, @verified_email, @now);

-- name: CreateUser :exec
INSERT INTO authn.users (id, name, provider_photo_url, created_at)
VALUES (@id, @name, @provider_photo_url, @now);

-- name: LockUser :one
SELECT * FROM authn.users WHERE id = @id FOR NO KEY UPDATE;

-- name: User :one
SELECT * FROM authn.users WHERE id = @id;

-- name: SaveProfile :exec
-- Writes every field, so read the user with LockUser first.
UPDATE authn.users
SET handle = @handle, handle_changed_at = @handle_changed_at, name = @name, bio = @bio,
    photo_media_id = @photo_media_id, provider_photo_url = @provider_photo_url,
    age_confirmed_at = @age_confirmed_at, onboarded_at = @onboarded_at
WHERE id = @id;

-- name: HandleTaken :one
-- A deleted account keeps its handle. The user's own does not count as taken.
SELECT EXISTS (SELECT 1 FROM authn.users WHERE handle = @handle::citext AND id <> @user_id);

-- name: RestoreUser :one
UPDATE authn.users SET status = 'active', deleted_at = NULL WHERE id = @id
RETURNING *;

-- name: DeleteUser :exec
UPDATE authn.users SET status = 'deleted', deleted_at = @now::timestamptz WHERE id = @id;

-- name: EndAllSessions :exec
UPDATE authn.sessions SET revoked_at = @now::timestamptz
WHERE user_id = @user_id AND revoked_at IS NULL;

-- name: DeleteAllDevices :exec
DELETE FROM authn.devices WHERE user_id = @user_id;

-- name: Identities :many
SELECT provider, verified_email FROM authn.auth_identities
WHERE user_id = @user_id
ORDER BY created_at, id;

-- name: CancelLoginCodes :exec
UPDATE authn.login_codes SET used_at = @now::timestamptz
WHERE email_hash = @email_hash AND used_at IS NULL;

-- name: SaveAppleToken :exec
UPDATE authn.auth_identities SET apple_refresh_token_enc = @apple_refresh_token_enc
WHERE provider = 'apple' AND provider_id = @provider_id;

-- name: NextAppleToken :one
-- The next token to revoke, by provider_id. None if the account is not deleted,
-- because it then still needs them.
SELECT i.provider_id, i.apple_refresh_token_enc FROM authn.auth_identities i
JOIN authn.users u ON u.id = i.user_id
WHERE i.user_id = @user_id AND i.provider = 'apple' AND i.apple_refresh_token_enc IS NOT NULL
  AND u.status = 'deleted' AND i.provider_id > @after
ORDER BY i.provider_id LIMIT 1;

-- name: ClearAppleToken :exec
-- Only the token that was revoked: signing in may have saved a new one since.
UPDATE authn.auth_identities SET apple_refresh_token_enc = NULL
WHERE provider = 'apple' AND provider_id = @provider_id
  AND apple_refresh_token_enc = @revoked::bytea;

-- name: LockPushToken :exec
-- Until the transaction ends, others that register the same push token wait, so
-- two devices never try to save it at once.
SELECT pg_advisory_xact_lock(hashtextextended('authn.push:' || @fcm_token::text, 0));

-- name: LinkDevice :execrows
UPDATE authn.sessions SET device_id = @device_id::uuid
WHERE id = @id AND revoked_at IS NULL;

-- name: UnlinkDevice :exec
-- The device follows the session that registered it last. So an older session of the
-- same phone, which never signed out, cannot delete it, nor keep it alive.
UPDATE authn.sessions SET device_id = NULL
WHERE user_id = @user_id AND device_id = @device_id::uuid AND id <> @id AND revoked_at IS NULL;

-- name: DeleteMovedDevice :exec
-- A push token belongs to one phone. Whoever had it before, under another device id
-- or as another user, is no longer on that phone.
DELETE FROM authn.devices
WHERE fcm_token = @fcm_token AND (id <> @id OR user_id <> @user_id);

-- name: SaveDevice :execrows
-- Changes nothing if the device belongs to someone else.
INSERT INTO authn.devices (id, user_id, fcm_token, platform, last_seen_at, created_at)
VALUES (@id, @user_id, @fcm_token, @platform, @now, @now)
ON CONFLICT (id) DO UPDATE
SET fcm_token = EXCLUDED.fcm_token, platform = EXCLUDED.platform, last_seen_at = EXCLUDED.last_seen_at
WHERE devices.user_id = EXCLUDED.user_id;

-- name: DeleteDevice :exec
DELETE FROM authn.devices WHERE id = @id AND user_id = @user_id;
