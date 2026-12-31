-- +goose Up
CREATE TABLE platform.idempotency_keys (           -- saved in the same transaction as the create
  user_id      uuid NOT NULL CONSTRAINT fk_idempotency_keys_user REFERENCES authn.users (id),
  key          text NOT NULL CONSTRAINT ck_idempotency_keys_key CHECK (char_length(key) BETWEEN 1 AND 64),
  request_hash bytea NOT NULL,                     -- same key, different request: 422 idempotency_key_reused
  result       jsonb NOT NULL,                     -- the Service result, not the HTTP response
  created_at   timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT pk_idempotency_keys PRIMARY KEY (user_id, key)
);

CREATE UNLOGGED TABLE platform.rate_limits (       -- no crash log: cheap writes; emptied on a crash or restart
  bucket       text NOT NULL,                      -- 'write:<user id>', 'login_code_ip:<address or IPv6 /64>', ...
  window_start timestamptz NOT NULL,
  count        int NOT NULL DEFAULT 1,
  CONSTRAINT pk_rate_limits PRIMARY KEY (bucket, window_start)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.idempotency_keys, platform.rate_limits TO sangh_app;

-- +goose Down
DROP TABLE platform.rate_limits, platform.idempotency_keys;
