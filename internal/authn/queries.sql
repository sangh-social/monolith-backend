-- name: CreateSession :exec
INSERT INTO authn.sessions (id, user_id, refresh_token_hash, expires_at, created_at)
VALUES (@id, @user_id, @refresh_token_hash, @expires_at, @now);

-- name: ActiveSession :one
-- Runs on every request. No row means the user must sign in again.
SELECT s.id FROM authn.sessions s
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

-- name: DeleteOldSessions :execrows
DELETE FROM authn.sessions
WHERE id IN (
  SELECT o.id FROM authn.sessions o
  WHERE o.expires_at < @ended_before OR o.revoked_at < @ended_before
  LIMIT @page_size
);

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

-- name: RestoreUser :one
UPDATE authn.users SET status = 'active', deleted_at = NULL WHERE id = @id
RETURNING *;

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
