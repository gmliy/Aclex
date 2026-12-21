package config

import "testing"

func TestLoadDiskWatermarkDefaults(t *testing.T) {
	t.Setenv("DISK_MIN_FREE_GB", "")
	t.Setenv("DISK_MAX_USED_PERCENT", "")
	cfg := Load()
	if cfg.DiskMinFreeGB != 5 || cfg.DiskMaxUsedPercent != 90 {
		t.Fatalf("defaults = %v GB / %v%%, want 5/90", cfg.DiskMinFreeGB, cfg.DiskMaxUsedPercent)
	}
}

func TestLoadDiskWatermarkEnv(t *testing.T) {
	t.Setenv("DISK_MIN_FREE_GB", "0")
	t.Setenv("DISK_MAX_USED_PERCENT", "85.5")
	cfg := Load()
	if cfg.DiskMinFreeGB != 0 {
		t.Fatalf("DISK_MIN_FREE_GB=0 parsed as %v, want 0 (disabled)", cfg.DiskMinFreeGB)
	}
	if cfg.DiskMaxUsedPercent != 85.5 {
		t.Fatalf("DISK_MAX_USED_PERCENT=85.5 parsed as %v", cfg.DiskMaxUsedPercent)
	}

	t.Setenv("DISK_MIN_FREE_GB", "not-a-number")
	if cfg := Load(); cfg.DiskMinFreeGB != 5 {
		t.Fatalf("invalid DISK_MIN_FREE_GB parsed as %v, want default 5", cfg.DiskMinFreeGB)
	}
}

func productionCfg() *Config {
	return &Config{
		AppEnv:                  "production",
		JWTSecret:               "a-very-long-random-jwt-secret-value",
		CredentialEncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde0",
		InternalServiceToken:    "a-long-internal-token-value",
		AdminPassword:           "a-long-admin-password",
		DatabaseURL:             "postgres://aclex:Xk9mQ2wZ8vR4tY7p@postgres:5432/aclex?sslmode=disable",
		RedisURL:                "redis://:Xk9mQ2wZ8vR4tY7p@redis:6379/0",
	}
}

func TestValidateProductionStrongConfigPasses(t *testing.T) {
	if err := productionCfg().ValidateProduction(); err != nil {
		t.Fatalf("strong production config rejected: %v", err)
	}
}

func TestValidateProductionRejectsDefaultDBRedisPasswords(t *testing.T) {
	cases := map[string]func(*Config){
		"example postgres password": func(c *Config) {
			c.DatabaseURL = "postgres://aclex:change_me_postgres_password@postgres:5432/aclex"
		},
		"dev default postgres password": func(c *Config) {
			c.DatabaseURL = "postgres://aclex:aclex@localhost:5432/aclex"
		},
		"example redis password": func(c *Config) {
			c.RedisURL = "redis://:change_me_redis_password@redis:6379/0"
		},
		"redis without password": func(c *Config) {
			c.RedisURL = "redis://redis:6379/0"
		},
		"short db password": func(c *Config) {
			c.DatabaseURL = "postgres://aclex:short@postgres:5432/aclex"
		},
	}
	for name, mutate := range cases {
		cfg := productionCfg()
		mutate(cfg)
		if err := cfg.ValidateProduction(); err == nil {
			t.Errorf("%s: expected production validation to fail", name)
		}
	}
}

func TestValidateProductionSkipsDevelopment(t *testing.T) {
	cfg := productionCfg()
	cfg.AppEnv = "development"
	cfg.DatabaseURL = "postgres://aclex:aclex@localhost:5432/aclex"
	cfg.RedisURL = "redis://localhost:6379/0"
	cfg.AdminPassword = "short"
	if err := cfg.ValidateProduction(); err != nil {
		t.Fatalf("development config must not be rejected: %v", err)
	}
}

// recorder/scheduler must not inherit api-only secret requirements: they
// neither sign JWTs, decrypt credentials, nor bootstrap the admin account.
func TestValidateForServiceScopesSecretsPerRole(t *testing.T) {
	workerOnly := func() *Config {
		cfg := productionCfg()
		cfg.JWTSecret = ""
		cfg.CredentialEncryptionKey = ""
		cfg.AdminPassword = ""
		return cfg
	}

	if err := workerOnly().ValidateForService("recorder"); err != nil {
		t.Fatalf("recorder without api-only secrets rejected: %v", err)
	}
	if err := workerOnly().ValidateForService("scheduler"); err != nil {
		t.Fatalf("scheduler without api-only secrets rejected: %v", err)
	}

	// role "all" keeps the full check (== ValidateProduction).
	if err := workerOnly().ValidateForService("all"); err == nil {
		t.Fatal("role=all accepted empty JWT_SECRET/ADMIN_PASSWORD, want rejection")
	}
	// ValidateProduction keeps its historical full-surface behaviour.
	if err := workerOnly().ValidateProduction(); err == nil {
		t.Fatal("ValidateProduction accepted empty JWT_SECRET/ADMIN_PASSWORD, want rejection")
	}

	// Shared infrastructure secrets (DB/redis password, internal token)
	// are still enforced for every role.
	weakDB := workerOnly()
	weakDB.DatabaseURL = "postgres://aclex:aclex@localhost:5432/aclex"
	if err := weakDB.ValidateForService("recorder"); err == nil {
		t.Fatal("recorder accepted weak DATABASE_URL, want rejection")
	}
	weakTok := workerOnly()
	weakTok.InternalServiceToken = defaultInternalServiceToken
	if err := weakTok.ValidateForService("recorder"); err == nil {
		t.Fatal("recorder accepted default INTERNAL_SERVICE_TOKEN, want rejection")
	}

	// Unknown roles fall back to the shared check (DB/redis password and
	// internal token still enforced; api-only secrets skipped). Only the
	// three known roles plus the legacy "all"/empty behaviour differ.
	unknown := workerOnly()
	unknown.DatabaseURL = "postgres://aclex:aclex@localhost:5432/aclex"
	if err := unknown.ValidateForService("unknown-role"); err == nil {
		t.Fatal("unknown role accepted weak DATABASE_URL, want shared-check rejection")
	}

	// Development mode skips every role's check.
	dev := workerOnly()
	dev.AppEnv = "development"
	if err := dev.ValidateForService("recorder"); err != nil {
		t.Fatalf("development recorder config must not be rejected: %v", err)
	}
}
