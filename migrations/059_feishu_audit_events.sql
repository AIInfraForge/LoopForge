-- Private audit metadata only. Match the owner-scoped history lookup and the
-- separate expiry sweep. No raw request, document, credential or model output.
CREATE TABLE IF NOT EXISTS feishu_audit_events (
  id VARCHAR(26) NOT NULL PRIMARY KEY,
  owner_user_id BIGINT NOT NULL,
  created_us BIGINT NOT NULL,
  `action` VARCHAR(16) NOT NULL,
  `source` VARCHAR(8) NOT NULL,
  version BIGINT NOT NULL,
  sandbox VARCHAR(8) NOT NULL,
  project_hash VARCHAR(16) NOT NULL,
  resource_hash VARCHAR(16) NOT NULL,
  runner_hash VARCHAR(16) NOT NULL,
  app_hash VARCHAR(16) NOT NULL,
  stage VARCHAR(16) NOT NULL,
  success TINYINT(1) NOT NULL,
  KEY idx_fs_audit_owner_time (owner_user_id, created_us, id),
  KEY idx_fs_audit_time (created_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
