-- name: Claim :execrows
-- Waits while another transaction holds the same key. Adds nothing if that one
-- committed. The result is filled in by SaveResult before anyone can see the row.
INSERT INTO platform.idempotency_keys (user_id, key, request_hash, result)
VALUES (@user_id, @key, @request_hash, 'null')
ON CONFLICT (user_id, key) DO NOTHING;

-- name: SavedResult :one
SELECT request_hash, result FROM platform.idempotency_keys
WHERE user_id = @user_id AND key = @key;

-- name: SaveResult :exec
UPDATE platform.idempotency_keys SET result = @result
WHERE user_id = @user_id AND key = @key;

-- name: DeleteOld :execrows
DELETE FROM platform.idempotency_keys
WHERE (user_id, key) IN (
  SELECT o.user_id, o.key FROM platform.idempotency_keys o
  WHERE o.created_at < @created_before
  LIMIT @page_size
);
