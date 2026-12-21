-- Rollback 000003 platform alignment.
-- WARNING: dropping cookie_account discards detected account labels, and
-- deleting the twitter platform cascades to its credentials/adapters.

UPDATE platforms SET name = 'Douyin' WHERE code = 'douyin' AND name = '抖音';
UPDATE platforms SET name = 'Kuaishou' WHERE code = 'kuaishou' AND name = '快手';

DELETE FROM platforms WHERE code = 'twitter';

ALTER TABLE platforms DROP COLUMN IF EXISTS cookie_account;
