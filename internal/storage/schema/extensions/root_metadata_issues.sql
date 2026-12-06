-- Bounded candidate index for the release-line membership hot path. Always
-- retain the JSON predicate at read time: long historical values share prefixes.
SET @has_column = (SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS
 WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'issues' AND COLUMN_NAME = 'metadata_root_bead_id');
SET @sql = IF(@has_column = 0, 'ALTER TABLE issues ADD COLUMN metadata_root_bead_id VARCHAR(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin GENERATED ALWAYS AS (LEFT(JSON_UNQUOTE(JSON_EXTRACT(metadata, ''$."gc.root_bead_id"'')), 255)) STORED', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_index = (SELECT COUNT(*) FROM INFORMATION_SCHEMA.STATISTICS
 WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'issues' AND INDEX_NAME = 'idx_issues_root_metadata');
SET @sql = IF(@has_index = 0, 'CREATE INDEX idx_issues_root_metadata ON issues (metadata_root_bead_id)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
