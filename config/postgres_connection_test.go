package config

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestProjectPostgresConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ponder.json")
	t.Setenv("DATABASE_URL", "postgres://public.example/public")
	t.Setenv("DATABASE_PRIVATE_URL", "postgres://private.example/private")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolve := func(override string) *PostgresConnectionSettings {
		t.Helper()
		db, err := ReadProjectDatabase(path, override)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := db.PoolConfig.ConnectionConfig("")
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := resolve(""); cfg.Host != "private.example" {
		t.Fatal("missing file did not select private URL")
	}
	write(`{"database":{"kind":"pglite"}}`)
	if cfg := resolve(""); cfg != nil {
		t.Fatal("explicit PGlite selected PostgreSQL")
	}
	if cfg := resolve("postgres://local.example/a"); cfg.Host != "local.example" {
		t.Fatal("explicit local override did not select PostgreSQL")
	}
	write(`{"database":{"kind":"postgres","connectionString":"postgres://configured:pw@source.example/app","poolConfig":{"host":"unused","user":"unused","database":"unused","password":"unused","ssl":true,"connectionTimeoutMillis":125}}}`)
	cfg := resolve("")
	if cfg.Host != "source.example" || cfg.Database != "app" || cfg.User != "configured" || cfg.Password != "pw" || cfg.TLSConfig == nil || cfg.TLSConfig.ServerName != "source.example" || cfg.TLSConfig.InsecureSkipVerify || len(cfg.Fallbacks) != 0 || cfg.ConnectTimeout != 125*time.Millisecond {
		t.Fatal("source URL, TLS or fractional-second timeout was lost")
	}
	override := resolve("postgres://local.example/other?sslmode=disable")
	if override.Host != "local.example" || override.Database != "other" || override.TLSConfig != nil {
		t.Fatal("local URL or URL SSL settings did not take precedence")
	}
	t.Setenv("PGSSLMODE", "verify-full")
	write(`{"database":{"kind":"postgres","poolConfig":{"max":14}}}`)
	if cfg := resolve(""); cfg.TLSConfig == nil || cfg.TLSConfig.InsecureSkipVerify || len(cfg.Fallbacks) != 0 {
		t.Fatal("implicit SSL default downgraded existing pgx verification policy")
	}
	write(`{"database":{"kind":"postgres","poolConfig":{"ssl":false}}}`)
	if cfg := resolve(""); cfg.TLSConfig != nil || len(cfg.Fallbacks) != 0 {
		t.Fatal("explicit ssl=false ignored")
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_PRIVATE_URL", "")
	write(`{"database":{"kind":"postgres","poolConfig":{"host":"host-a,host-b","port":5444,"user":"pool","password":"p&?","database":"pool_db","ssl":{"servername":"pg.example"}}}}`)
	cfg = resolve("")
	if cfg.Host != "host-a" || cfg.Port != 5444 || cfg.User != "pool" || cfg.Password != "p&?" || cfg.Database != "pool_db" || cfg.TLSConfig.ServerName != "pg.example" || len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].Host != "host-b" || cfg.Fallbacks[0].TLSConfig.ServerName != "pg.example" {
		t.Fatal("invalid pool-only multi-host configuration")
	}
}

func TestPostgresDriverInput(t *testing.T) {
	for _, p := range []PostgresPoolConfig{
		{"connectionString": "postgres://redaction-marker@x:bad/db"},
		{"ssl": map[string]any{"ca": "redaction-marker"}},
		{"ssl": map[string]any{"cert": "redaction-marker"}},
		{"ssl": map[string]any{"rejectUnauthorized": "false"}},
		{"ssl": map[string]any{"ciphers": "redaction-marker"}},
		{"connectionTimeoutMillis": json.Number("-1")}, {"connectionTimeoutMillis": 0.5},
		{"connectionTimeoutMillis": json.Number("100000000000000")},
	} {
		_, err := p.ConnectionConfig("")
		if err == nil || strings.Contains(err.Error(), "redaction-marker") {
			t.Fatal("invalid configuration accepted or credential leaked")
		}
	}
}

func TestPostgresHandshakeTimeout(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cfg, err := (PostgresPoolConfig{"connectionString": "postgres://test@" + l.Addr().String() + "/db?sslmode=disable", "connectionTimeoutMillis": 125}).ConnectionConfig("")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err == nil {
		conn.Close(ctx)
		t.Fatal("unexpected handshake success")
	}
	if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected driver deadline before caller deadline: %v", err)
	}
}

func TestPostgresIdleTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ponder.json")
	for _, tc := range []struct {
		name   string
		fields string
		want   time.Duration
	}{
		{"default", "{}", 10 * time.Second},
		{"disabled", `{"idleTimeoutMillis":0}`, 0},
		{"custom", `{"idleTimeoutMillis":175}`, 175 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(`{"database":{"kind":"postgres","poolConfig":`+tc.fields+`}}`), 0600); err != nil {
				t.Fatal(err)
			}
			db, err := ReadProjectDatabase(path, "")
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := db.PoolConfig.ConnectionConfig("postgres://project.example/app")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.IdleTimeout == nil || *cfg.IdleTimeout != tc.want {
				t.Fatalf("expected project idle timeout %v", tc.want)
			}
		})
	}
	for _, invalid := range []any{json.Number("-1"), 0.25, "10", true, json.Number("9223372036855")} {
		_, err := (PostgresPoolConfig{"idleTimeoutMillis": invalid}).ConnectionConfig("postgres://project.example/app")
		if err == nil || !strings.Contains(err.Error(), "idleTimeoutMillis") {
			t.Fatalf("expected invalid idle timeout error for %v", invalid)
		}
	}
	raw, err := (PostgresPoolConfig)(nil).ConnectionConfig("postgres://project.example/app")
	if err != nil || raw.IdleTimeout != nil {
		t.Fatal("explicit Go-only URL should keep database/sql defaults")
	}
}

func TestPostgresStatementTimeoutBounds(t *testing.T) {
	for _, value := range []any{true, -1, 0.5, json.Number("2147483648"), "redaction-marker", []any{75}} {
		_, err := (PostgresPoolConfig{"statement_timeout": value}).ConnectionConfig("postgres://localhost/test")
		if err == nil || !strings.Contains(err.Error(), "statement_timeout") || strings.Contains(err.Error(), "redaction-marker") {
			t.Fatal("invalid statement_timeout accepted or value disclosed")
		}
	}
	cfg, err := (PostgresPoolConfig{"statement_timeout": json.Number("2147483647")}).ConnectionConfig("postgres://localhost/test")
	if err != nil || cfg.RuntimeParams["statement_timeout"] != "2147483647" {
		t.Fatalf("valid maximum statement_timeout: %v", err)
	}
	cfg, err = (PostgresPoolConfig{"statement_timeout": 75}).ConnectionConfig("host=localhost dbname=test statement_timeout=125")
	if err != nil || cfg.RuntimeParams["statement_timeout"] != "125" {
		t.Fatalf("explicit keyword DSN did not take precedence: %v", err)
	}
}

func TestPostgresPoolRetentionSettings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pool    PostgresPoolConfig
		min     int
		age     time.Duration
		maxUses int
	}{
		{"defaults", PostgresPoolConfig{}, 0, 0, 0},
		{"disabled", PostgresPoolConfig{"min": 0, "maxLifetimeSeconds": 0, "maxUses": 0}, 0, 0, 0},
		{"fractional seconds", PostgresPoolConfig{"min": json.Number("3"), "maxLifetimeSeconds": json.Number("0.125"), "maxUses": json.Number("2")}, 3, 125 * time.Millisecond, 2},
		{"Go integers", PostgresPoolConfig{"min": 40, "maxLifetimeSeconds": 90, "maxUses": 3}, 40, 90 * time.Second, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := tc.pool.ConnectionConfig("postgres://localhost/test")
			if err != nil || cfg.Min != tc.min || cfg.MaxLifetime != tc.age || cfg.MaxUses != tc.maxUses {
				t.Fatalf("expected min=%d age=%v maxUses=%d, error=%v", tc.min, tc.age, tc.maxUses, err)
			}
		})
	}
	for field, values := range map[string][]any{
		"maxUses":            {-1, 1.5, json.Number("9007199254740992"), "private-marker", true},
		"min":                {-1, 0.25, json.Number("9007199254740992"), "private-marker", true},
		"maxLifetimeSeconds": {-1, json.Number("0.0000000001"), json.Number("9223372037"), "private-marker", true},
	} {
		for _, v := range values {
			_, err := (PostgresPoolConfig{field: v}).ConnectionConfig("postgres://localhost/test")
			if err == nil || !strings.Contains(err.Error(), field) || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("invalid %s accepted or input disclosed", field)
			}
		}
	}
}
