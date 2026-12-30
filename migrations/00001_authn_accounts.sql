-- +goose Up
CREATE EXTENSION IF NOT EXISTS citext;

CREATE SCHEMA authn;
GRANT USAGE ON SCHEMA authn TO sangh_app;

CREATE TABLE authn.users (
  id                 uuid CONSTRAINT pk_users PRIMARY KEY,
  handle             citext                        -- null until onboarding completes
                     CONSTRAINT uq_users_handle UNIQUE
                     -- cast to text, because citext would also match capitals
                     CONSTRAINT ck_users_handle CHECK (handle::text ~ '^[a-z0-9_.]{3,20}$'),
  name               text CONSTRAINT ck_users_name CHECK (char_length(name) BETWEEN 1 AND 60),
  bio                text CONSTRAINT ck_users_bio CHECK (char_length(bio) <= 150),
  photo_media_id     uuid,                         -- foreign key added with the media table
  provider_photo_url text,                         -- Google photo, shown until the user picks one
  status             text NOT NULL DEFAULT 'active'
                     CONSTRAINT ck_users_status CHECK (status IN ('active', 'suspended', 'deleted')),
  age_confirmed_at   timestamptz,                  -- user confirmed 18+; no date of birth stored
  handle_changed_at  timestamptz,
  onboarded_at       timestamptz,
  deleted_at         timestamptz,
  created_at         timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_users_deleted_at CHECK ((status = 'deleted') = (deleted_at IS NOT NULL)),
  CONSTRAINT ck_users_onboarded CHECK (status = 'deleted' OR onboarded_at IS NULL
    OR (handle IS NOT NULL AND name IS NOT NULL AND age_confirmed_at IS NOT NULL))
);

CREATE TABLE authn.auth_identities (               -- one user can have several ways to sign in
  id                      uuid CONSTRAINT pk_auth_identities PRIMARY KEY,
  user_id                 uuid NOT NULL CONSTRAINT fk_auth_identities_user REFERENCES authn.users (id),
  provider                text NOT NULL
                          CONSTRAINT ck_auth_identities_provider CHECK (provider IN ('google', 'apple', 'email')),
  provider_id             text NOT NULL,           -- Google or Apple user id; for email, the lowercase address
  verified_email          citext,                  -- a verified email already in use signs into that account
  apple_refresh_token_enc bytea,                   -- AES-GCM with a key id; revoked on account deletion
  created_at              timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_auth_identities_provider UNIQUE (provider, provider_id)
);
CREATE INDEX ix_auth_identities_user_id ON authn.auth_identities (user_id);
CREATE INDEX ix_auth_identities_verified_email ON authn.auth_identities (verified_email);

CREATE TABLE authn.login_codes (
  id         uuid CONSTRAINT pk_login_codes PRIMARY KEY,
  email_hash bytea NOT NULL,                       -- HMAC-SHA256 of the lowercase email; the address is not stored
  code_hash  bytea NOT NULL,                       -- HMAC-SHA256 of email + 6-digit code, with a server key
  attempts   smallint NOT NULL DEFAULT 0           -- wrong tries; cancelled at 5
             CONSTRAINT ck_login_codes_attempts CHECK (attempts <= 5),
  expires_at timestamptz NOT NULL,                 -- 10 minutes
  used_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
-- Only the newest code for an email is valid.
CREATE INDEX ix_login_codes_email_hash_created_at ON authn.login_codes (email_hash, created_at DESC);

CREATE TABLE authn.sessions (
  id                 uuid CONSTRAINT pk_sessions PRIMARY KEY,
  user_id            uuid NOT NULL CONSTRAINT fk_sessions_user REFERENCES authn.users (id),
  device_id          uuid,                         -- set when the app registers its device; logout deletes that device
  refresh_token_hash bytea NOT NULL CONSTRAINT uq_sessions_refresh_token_hash UNIQUE,
  previous_hash      bytea,                        -- the token before the last rotation
  rotated_at         timestamptz,                  -- reusing previous_hash within 60 s gets a fresh pair; later reuse ends the session
  expires_at         timestamptz NOT NULL,         -- sliding: now + 30 days on every refresh
  revoked_at         timestamptz,
  created_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_sessions_user_id ON authn.sessions (user_id) WHERE revoked_at IS NULL;

CREATE TABLE authn.devices (
  id           uuid CONSTRAINT pk_devices PRIMARY KEY, -- created by the app on first launch
  user_id      uuid NOT NULL CONSTRAINT fk_devices_user REFERENCES authn.users (id),
  fcm_token    text NOT NULL CONSTRAINT uq_devices_fcm_token UNIQUE,
  platform     text NOT NULL CONSTRAINT ck_devices_platform CHECK (platform IN ('android', 'ios')),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_devices_user_id ON authn.devices (user_id);

-- No DELETE on users and auth_identities: accounts are only ever soft-deleted.
GRANT SELECT, INSERT, UPDATE ON authn.users, authn.auth_identities TO sangh_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON authn.login_codes, authn.sessions, authn.devices TO sangh_app;

-- The deep health check compares this with the build.
GRANT SELECT ON public.goose_db_version TO sangh_app;

-- +goose Down
DROP TABLE authn.devices, authn.sessions, authn.login_codes, authn.auth_identities, authn.users;
DROP SCHEMA authn;
DROP EXTENSION citext;
