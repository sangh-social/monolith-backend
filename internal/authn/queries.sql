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
