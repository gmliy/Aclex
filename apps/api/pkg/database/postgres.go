package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type DB struct {
	Pool *pgxpool.Pool
}

func Connect(ctx context.Context, databaseURL string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.MaxConns = 25
	cfg.MinConns = 2
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return &DB{Pool: pool}, nil
}

func (db *DB) Close() {
	if db != nil && db.Pool != nil {
		db.Pool.Close()
	}
}

func (db *DB) Health(ctx context.Context) error {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return db.Pool.Ping(c)
}

// EnsureAdminUser bootstraps the initial admin account if no users exist yet.
func (db *DB) EnsureAdminUser(ctx context.Context, email, username, password string) (string, error) {
	ensureSettings := func(userID string) error {
		_, err := db.Pool.Exec(ctx, `
			INSERT INTO user_settings (user_id) VALUES ($1::uuid) ON CONFLICT (user_id) DO NOTHING
		`, userID)
		return err
	}
	var id string
	err := db.Pool.QueryRow(ctx, `SELECT id::text FROM users WHERE email = $1 LIMIT 1`, email).Scan(&id)
	if err == nil {
		if serr := ensureSettings(id); serr != nil {
			return id, serr
		}
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	err = db.Pool.QueryRow(ctx, `
		SELECT id::text FROM users
		WHERE username = $1 OR role = 'admin'
		ORDER BY (username = $1) DESC, created_at ASC
		LIMIT 1
	`, username).Scan(&id)
	if err == nil {
		if serr := ensureSettings(id); serr != nil {
			return id, serr
		}
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	err = db.Pool.QueryRow(ctx, `
		INSERT INTO users (email, username, password_hash, role, membership_tier)
		VALUES ($1, $2, $3, 'admin', 'personal')
		ON CONFLICT (email) DO UPDATE SET username = EXCLUDED.username
		RETURNING id::text
	`, email, username, string(hash)).Scan(&id)
	if err != nil {
		return "", err
	}
	if serr := ensureSettings(id); serr != nil {
		return id, serr
	}
	return id, nil
}

// EnsureSchema applies idempotent forward-compatible schema additions and platform seeds
// so existing deployments upgrading to newer releases never fail before running migrations.
func (db *DB) EnsureSchema(ctx context.Context) error {
	if db == nil || db.Pool == nil {
		return nil
	}
	if _, err := db.Pool.Exec(ctx, `ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS avatar_url TEXT`); err != nil {
		return fmt.Errorf("ensure live_rooms.avatar_url: %w", err)
	}
	// Per-key Shortcuts save binding: save_to '' = follow the
	// owner's global auto-save setting, 'none' = phone only, otherwise
	// local/openlist/r2/s3/default; save_dir = bound directory/prefix.
	if _, err := db.Pool.Exec(ctx, `ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS save_to TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("ensure api_keys.save_to: %w", err)
	}
	if _, err := db.Pool.Exec(ctx, `ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS save_dir TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("ensure api_keys.save_dir: %w", err)
	}
	// Allow background finalizing chunks (ended_at IS NOT NULL) to coexist with
	// an active capturing session (ended_at IS NULL) for seamless rolling splits.
	if _, err := db.Pool.Exec(ctx, `
		DO $$
		BEGIN
			IF EXISTS (
				SELECT 1 FROM pg_indexes
				WHERE schemaname = current_schema()
				  AND indexname = 'idx_recording_sessions_one_active_per_room'
				  AND indexdef NOT LIKE '%ended_at IS NULL%'
			) THEN
				DROP INDEX idx_recording_sessions_one_active_per_room;
			END IF;
			CREATE UNIQUE INDEX IF NOT EXISTS idx_recording_sessions_one_active_per_room
				ON recording_sessions(live_room_id)
				WHERE status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL;
		END $$;
	`); err != nil {
		return fmt.Errorf("ensure recording_sessions active unique index: %w", err)
	}
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO platforms (code, name, category, engine, enabled, capabilities, version, health_status, domains)
		VALUES
			('weibo', '微博', 'multi', 'weibo-native', TRUE,
			 '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cover":true,"cookie_recommended":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['weibo.com', 'm.weibo.cn', 'weibo.cn', 'video.weibo.com']),
			('xiaohongshu', '小红书', 'multi', 'xiaohongshu-native', TRUE,
			 '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cover":true,"cookie_recommended":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['xiaohongshu.com', 'xhslink.com']),
			('pipixia', '皮皮虾', 'multi', 'pipixia-native', TRUE,
			 '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cover":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['pipix.com', 'h5.pipix.com', 'share.pipix.com']),
			('yy', 'YY直播', 'live', 'yy-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['yy.com', 'wap.yy.com']),
			('douyu', '斗鱼', 'live', 'douyu-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['douyu.com', 'm.douyu.com', 'yuba.douyu.com']),
			('netease_cc', '网易CC', 'live', 'netease-cc-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['cc.163.com']),
			('longzhu', '龙珠', 'live', 'longzhu-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['longzhu.com', 'star.longzhu.com', 'y.longzhu.com', 'm.longzhu.com']),
			('soop', 'SOOP', 'live', 'soop-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['sooplive.co.kr', 'sooplive.com', 'afreecatv.com']),
			('pandatv', 'PandaTV', 'live', 'pandatv-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['pandalive.co.kr']),
			('inke', '映客', 'live', 'inke-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['inke.cn', 'mlive.inke.cn']),
			('huajiao', '花椒', 'live', 'huajiao-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['huajiao.com', 'h.huajiao.com']),
			('v6cn', '六间房', 'live', 'v6cn-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['6.cn', 'v.6.cn', 'm.6.cn']),
			('jiuxiu', '九秀', 'live', 'jiuxiu-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['9xiu.com', 'm.9xiu.com']),
			('huya', '虎牙', 'live', 'huya-native', TRUE,
			 '{"live_status":true,"live_record":true}'::jsonb,
			 '1.0.0', 'healthy', ARRAY['huya.com', 'www.huya.com', 'm.huya.com'])
		ON CONFLICT (code) DO NOTHING
	`)
	if err != nil {
		return fmt.Errorf("ensure new platform rows: %w", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		CREATE INDEX IF NOT EXISTS idx_live_monitor_tasks_checked_at
			ON live_monitor_tasks(checked_at)
	`); err != nil {
		return fmt.Errorf("ensure live_monitor_tasks checked_at index: %w", err)
	}
	return nil
}
