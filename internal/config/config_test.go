package config

import "testing"

func clearOrbitEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"ORBIT_ENV", "ORBIT_LOG_LEVEL", "ORBIT_DATABASE_URL", "ORBIT_REDIS_URL", "ORBIT_NATS_URL", "ORBIT_JWT_KEYS", "ORBIT_SECRET_KEYS", "ORBIT_AGENT_TOKEN", "ORBIT_HTTP_ADDR", "ORBIT_METRICS_ADDR"} {
		t.Setenv(k, "")
	}
}

func TestLoadDevelopmentDefaults(t *testing.T) {
	clearOrbitEnv(t)
	cfg, err := Load("orbit-test")
	if err != nil {
		t.Fatalf("Load dev defaults: %v", err)
	}
	if cfg.Environment != "development" {
		t.Fatalf("environment = %q", cfg.Environment)
	}
	if len(cfg.SecretKeys) == 0 || cfg.SecretActiveKey == 0 {
		t.Fatalf("development secret key ring was not loaded: %+v", cfg.SecretKeys)
	}
	if len(cfg.JWTKeys) == 0 || cfg.JWTActiveKID == "" {
		t.Fatal("development JWT key ring was not loaded")
	}
	if cfg.DatabaseURL == "" || cfg.AgentToken == "" {
		t.Fatal("defaults missing database URL or agent token")
	}
	if len(cfg.Warnings) == 0 {
		t.Fatal("development defaults should emit warnings")
	}
	if cfg.CookieSecure {
		t.Fatal("development cookie secure default should be false")
	}
}

func TestLoadRejectsInvalidEnvironmentAndDurations(t *testing.T) {
	clearOrbitEnv(t)
	t.Setenv("ORBIT_ENV", "moon")
	if _, err := Load("orbit-test"); err == nil {
		t.Fatal("unknown ORBIT_ENV must fail")
	}
	clearOrbitEnv(t)
	t.Setenv("ORBIT_BUILD_TIMEOUT", "not-a-duration")
	if _, err := Load("orbit-test"); err == nil {
		t.Fatal("malformed duration must fail")
	}
	clearOrbitEnv(t)
	t.Setenv("ORBIT_DB_MAX_CONNS", "0")
	if _, err := Load("orbit-test"); err == nil {
		t.Fatal("out-of-range DB max conns must fail")
	}
}

func TestLoadProductionRequiresSecrets(t *testing.T) {
	clearOrbitEnv(t)
	t.Setenv("ORBIT_ENV", "production")
	if _, err := Load("orbit-test"); err == nil {
		t.Fatal("production without explicit keys must fail")
	}
}

func TestLoadWithExplicitKeys(t *testing.T) {
	clearOrbitEnv(t)
	cfg, err := Load("orbit-test")
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg
	// base64 of 32 bytes: "0123456789abcdef0123456789abcdef"
	t.Setenv("ORBIT_JWT_KEYS", "k1:MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ORBIT_JWT_ACTIVE_KID", "k1")
	t.Setenv("ORBIT_SECRET_KEYS", "2:MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ORBIT_SECRET_ACTIVE_KEY", "2")
	c2, err := Load("orbit-test")
	if err != nil {
		t.Fatalf("Load explicit keys: %v", err)
	}
	if c2.JWTActiveKID != "k1" || c2.SecretActiveKey != 2 {
		t.Fatalf("active ids = %q/%d", c2.JWTActiveKID, c2.SecretActiveKey)
	}
	if len(c2.SecretKeys[2]) != 32 {
		t.Fatalf("secret key length = %d", len(c2.SecretKeys[2]))
	}
}
