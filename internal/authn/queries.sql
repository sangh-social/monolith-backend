-- name: UserStatus :one
SELECT status FROM authn.users WHERE id = $1;
