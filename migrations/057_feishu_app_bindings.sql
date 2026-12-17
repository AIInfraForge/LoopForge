-- One row reserves both unique keys while the user tests the credentials.
-- Version zero is an expiring first claim. A positive version is permanent,
-- including when disabled. A pending rotation never replaces a live secret.
CREATE TABLE IF NOT EXISTS feishu_app_bindings (
  owner_user_id BIGINT NOT NULL PRIMARY KEY,
  app_id VARCHAR(128) NOT NULL,
  secret_version BIGINT NOT NULL,
  sealed_secret TEXT NOT NULL,
  enabled TINYINT(1) NOT NULL,
  version BIGINT NOT NULL,
  updated_at DATETIME(3) NOT NULL,
  ticket_hash VARCHAR(64) NOT NULL,
  pending_secret TEXT NOT NULL,
  expires_at_us BIGINT NOT NULL,
  UNIQUE KEY uq_feishu_app_id (app_id),
  KEY idx_feishu_expiry (expires_at_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- The login cookie never enters the database. Revocation is shared by all
-- API instances until the cookie itself expires.
CREATE TABLE IF NOT EXISTS feishu_revoked_sessions (
  session_hash VARCHAR(64) NOT NULL PRIMARY KEY,
  expires_at_us BIGINT NOT NULL,
  KEY idx_feishu_session_expiry (expires_at_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
