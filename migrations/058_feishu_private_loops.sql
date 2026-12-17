-- Fixed private schedules are never inserted into workflow, run or message
-- history. A zero next_run_us is terminal. During a run it is the lease
-- deadline. Each new claim advances revision and fences the previous worker.
CREATE TABLE IF NOT EXISTS feishu_private_loops (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  owner_user_id BIGINT NOT NULL,
  app_version BIGINT NOT NULL,
  sealed_input MEDIUMTEXT NOT NULL,
  sealed_result MEDIUMTEXT NOT NULL,
  interval_minutes INT NOT NULL,
  expires_at_us BIGINT NOT NULL,
  created_us BIGINT NOT NULL,
  next_run_us BIGINT NOT NULL,
  last_run_us BIGINT NOT NULL,
  revision BIGINT NOT NULL,
  state VARCHAR(16) NOT NULL,
  KEY idx_fs_loop_owner (owner_user_id),
  KEY idx_fs_loop_expiry (expires_at_us),
  KEY idx_fs_loop_due (next_run_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
