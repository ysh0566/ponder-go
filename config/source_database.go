package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"

	"github.com/ysh0566/ponder-go/internal/pgpool"
	"github.com/ysh0566/ponder-go/schema"
)

// SourcePreBuild is the resolved database configuration and indexing order available
// before chain or indexing-function compilation. Resolving it performs no database I/O.
type SourcePreBuild struct {
	DatabaseConfig SourceDatabaseConfig `json:"databaseConfig"`
	Ordering       schema.Ordering      `json:"ordering"`
}

type SourceDatabaseConfig struct {
	Kind       string             `json:"kind"`
	Options    *PGliteOptions     `json:"options,omitempty"`
	PoolConfig PostgresPoolConfig `json:"poolConfig,omitempty"`
}

type PGliteOptions struct {
	DataDir string `json:"dataDir"`
}

// PostgresPoolConfig retains the source driver's pool and TLS options.
type PostgresPoolConfig map[string]any

// MaxConnections returns the configured deployment budget before it is divided into pools.
func (pool PostgresPoolConfig) MaxConnections() (int, error) {
	value := pool["max"]
	if sourceNullish(value) {
		return pgpool.DefaultMax, nil
	}
	if n, ok := value.(int); ok && n > 0 {
		return n, nil
	}
	if n, err := sourceUint(value); err == nil && n > 0 && n <= math.MaxInt {
		return int(n), nil
	}
	return 0, fmt.Errorf("PostgreSQL poolConfig.max must be a positive integer")
}

// ReadPostgresPoolMax reads the optional PostgreSQL budget from a Go project's
// source configuration. It does not compile chains or require an RPC endpoint.
func ReadPostgresPoolMax(path string) (int, error) {
	project, err := readProjectSource(path)
	if err != nil {
		return 0, err
	}
	database, _ := project.value.get("database").(*sourceObject)
	if database == nil || database.get("kind") != "postgres" {
		return pgpool.DefaultMax, nil
	}
	pool, _ := database.get("poolConfig").(*sourceObject)
	if pool == nil {
		return pgpool.DefaultMax, nil
	}
	return PostgresPoolConfig{"max": pool.get("max")}.MaxConnections()
}

// ReadProjectDatabase resolves a Go project's optional ponder.json without
// compiling chains. A nonempty localURL explicitly selects PostgreSQL.
func ReadProjectDatabase(path, localURL string) (SourceDatabaseConfig, error) {
	project, err := readProjectSource(path)
	if err != nil {
		return SourceDatabaseConfig{}, err
	}
	pre, defaultSSL, err := buildSourcePre(project, "", localURL)
	if err != nil {
		return SourceDatabaseConfig{}, err
	}
	return pre.nativeDatabase(defaultSSL), nil
}

// Ponder's prebuild exposes ssl=false as a default. A native project that
// omitted ssl keeps pgx's existing URL and PGSSLMODE transport policy.
func (pre *SourcePreBuild) nativeDatabase(defaultSSL bool) SourceDatabaseConfig {
	db := pre.DatabaseConfig
	if ssl, ok := db.PoolConfig["ssl"].(bool); defaultSSL && ok && !ssl {
		db.PoolConfig = maps.Clone(db.PoolConfig)
		delete(db.PoolConfig, "ssl")
	}
	return db
}

func readProjectSource(path string) (*SourceConfiguration, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		raw = []byte("{}")
	} else if err != nil {
		return nil, err
	}
	project, err := ParseSourceConfiguration(raw)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return project, nil
}

func BuildSourcePre(config *SourceConfiguration, ponderDir string) (*SourcePreBuild, error) {
	pre, _, err := buildSourcePre(config, ponderDir, "")
	return pre, err
}

func buildSourcePre(config *SourceConfiguration, ponderDir, localURL string) (*SourcePreBuild, bool, error) {
	if config == nil || config.value == nil {
		return nil, false, fmt.Errorf("source configuration is required")
	}
	ordering, _ := config.value.get("ordering").(string)
	result := &SourcePreBuild{Ordering: schema.Ordering(cmp.Or(ordering, string(schema.Multichain)))}
	input, _ := config.value.get("database").(*sourceObject)
	kind, directory, connection := "", "", ""
	var pool *sourceObject
	var defaultSSL bool
	if input != nil {
		kind, _ = input.get("kind").(string)
		switch kind {
		case "pglite":
			directory, _ = input.get("directory").(string)
		case "postgres":
			connection, _ = input.get("connectionString").(string)
			pool, _ = input.get("poolConfig").(*sourceObject)
		}
	}
	connection = cmp.Or(localURL, connection, os.Getenv("DATABASE_PRIVATE_URL"), os.Getenv("DATABASE_URL"))
	switch {
	case localURL != "", kind == "postgres", kind == "" && connection != "":
		if connection == "" && pool == nil {
			return nil, false, fmt.Errorf("Invalid database configuration: Either 'connectionString' or 'poolConfig' must be defined.")
		}
		resolved := PostgresPoolConfig{}
		if connection != "" {
			resolved["connectionString"] = connection
		}
		if pool != nil {
			for _, key := range pool.keys {
				resolved[key] = sourcePlain(pool.get(key))
			}
		}
		if localURL != "" {
			resolved["connectionString"] = localURL
		}
		if sourceNullish(resolved["max"]) {
			resolved["max"] = pgpool.DefaultMax
		}
		if kind == "postgres" && sourceNullish(resolved["ssl"]) {
			defaultSSL = true
			resolved["ssl"] = false
		}
		result.DatabaseConfig = SourceDatabaseConfig{Kind: "postgres", PoolConfig: resolved}
	case kind == "pglite", kind == "":
		switch {
		case directory == "":
			directory = filepath.Join(cmp.Or(ponderDir, ".ponder"), "pglite")
		case directory != "memory://":
			absolute, err := filepath.Abs(directory)
			if err != nil {
				return nil, false, err
			}
			directory = absolute
		}
		result.DatabaseConfig = SourceDatabaseConfig{Kind: "pglite", Options: &PGliteOptions{DataDir: directory}}
	default:
		return nil, false, fmt.Errorf("unknown database kind %q", kind)
	}
	return result, defaultSSL, nil
}
