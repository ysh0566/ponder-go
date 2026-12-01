package config

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ysh0566/ponder-go/internal/pgpool"
)

// PostgresConnectionSettings holds the pgx transport and SQL pool timeouts.
type PostgresConnectionSettings = pgpool.Connection

// PostgresConnection returns the compiled project's connection settings, or nil for PGlite.
// An explicit storage URL replaces the configured connection target.
func (build *SourceIndexingBuild) PostgresConnection(storageURL string) (*PostgresConnectionSettings, error) {
	return build.postgresPool().ConnectionConfig(storageURL)
}

// ConnectionConfig prepares the same settings for pooled queries, lease checks
// and dedicated sessions. The returned config contains credentials.
func (pool PostgresPoolConfig) ConnectionConfig(storageURL string) (*PostgresConnectionSettings, error) {
	if pool == nil && storageURL == "" {
		return nil, nil
	}
	configured, _ := pool["connectionString"].(string)
	dsn := cmp.Or(storageURL, configured)
	ssl := pool["ssl"]
	if dsn == "" || strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(cmp.Or(dsn, "postgres://"))
		if err != nil {
			return nil, errors.New("invalid PostgreSQL connection URL")
		}
		// URL.String() would serialize a hostless URL as postgres:?query.
		u.OmitHost = false
		if u.Host == "" && u.Path == "" {
			u.Path = "/"
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return nil, errors.New("invalid PostgreSQL connection URL options")
		}
		if storageURL == "" {
			if err := addPoolAddress(q, u, pool); err != nil {
				return nil, err
			}
		}
		if q.Has("sslmode") || q.Has("sslrootcert") || q.Has("sslcert") || q.Has("sslkey") {
			// Certificate paths in the URL replace the pool SSL object.
			if !q.Has("sslmode") {
				q.Set("sslmode", "verify-full")
			}
			ssl = nil
		} else if ssl != nil {
			// Generate one transport per host. pgx's default "prefer" also
			// adds a plaintext fallback, inappropriate for required TLS.
			q.Set("sslmode", "disable")
		}
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else if ssl != nil {
		if enabled, ok := ssl.(bool); ok && !enabled {
			// A later keyword in a native pgx DSN can still select TLS.
			dsn = "sslmode=disable " + dsn
			ssl = nil
		} else {
			return nil, errors.New("poolConfig.ssl requires a PostgreSQL URL or separate pool connection fields")
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// The driver error can contain the original DSN or a sensitive parameter.
		return nil, errors.New("invalid PostgreSQL connection settings")
	}
	if ssl != nil {
		tlsConfig, err := postgresTLS(ssl)
		if err != nil {
			return nil, err
		}
		cfg.TLSConfig = tlsForHost(tlsConfig, cfg.Host, cfg.Port)
		for _, host := range cfg.Fallbacks {
			host.TLSConfig = tlsForHost(tlsConfig, host.Host, host.Port)
		}
	}
	settings := &PostgresConnectionSettings{ConnConfig: cfg}
	if pool != nil {
		value, present := pool["statement_timeout"]
		settings.StatementTimeoutPolicy = pgpool.RoleStatementTimeout
		if present {
			settings.StatementTimeoutPolicy = pgpool.SessionStatementTimeout
		}
		// As in node-postgres, false, null and numeric zero leave the
		// timeout to the server. An explicit connection-string value wins.
		if value != nil && value != false {
			timeout, err := poolMilliseconds("statement_timeout", value)
			if err != nil || timeout.Milliseconds() > math.MaxInt32 {
				return nil, fmt.Errorf("poolConfig.statement_timeout requires false or an integer from 0 to %d milliseconds", math.MaxInt32)
			}
			if _, set := cfg.RuntimeParams["statement_timeout"]; !set && timeout > 0 {
				cfg.RuntimeParams["statement_timeout"] = strconv.FormatInt(timeout.Milliseconds(), 10)
			}
		}
	}
	if raw := pool["connectionTimeoutMillis"]; raw != nil {
		settings.AcquireTimeout, err = poolMilliseconds("connectionTimeoutMillis", raw)
		if err != nil {
			return nil, err
		}
		cfg.ConnectTimeout = settings.AcquireTimeout
		// ParseConfig can install a second timeout in DialFunc from the URL.
		dialer := &net.Dialer{}
		cfg.DialFunc = dialer.DialContext
	}
	if pool != nil {
		idle := 10 * time.Second // pg-pool's default for a project connection.
		if raw, ok := pool["idleTimeoutMillis"]; ok {
			idle, err = poolMilliseconds("idleTimeoutMillis", raw)
			if err != nil {
				return nil, err
			}
		}
		settings.IdleTimeout = &idle
	}
	settings.Min, err = poolCount("min", pool["min"])
	if err != nil {
		return nil, err
	}
	settings.MaxUses, err = poolCount("maxUses", pool["maxUses"])
	if err != nil {
		return nil, err
	}
	if raw := pool["maxLifetimeSeconds"]; raw != nil {
		seconds, ok := sourceNumber(raw)
		if n, integer := raw.(int); integer {
			seconds, ok = float64(n), true
		}
		ns := seconds * float64(time.Second)
		if !ok || math.IsNaN(ns) || ns < 0 || ns >= float64(math.MaxInt64) || (ns > 0 && ns < 1) {
			return nil, errors.New("poolConfig.maxLifetimeSeconds requires zero or a positive duration in range")
		}
		settings.MaxLifetime = time.Duration(ns)
	}
	return settings, nil
}

func poolCount(field string, value any) (int, error) {
	n, err := sourceUint(value)
	if count, ok := value.(int); ok && count >= 0 {
		return count, nil
	}
	if err != nil || n > math.MaxInt {
		return 0, fmt.Errorf("poolConfig.%s requires a nonnegative integer in range", field)
	}
	return int(n), nil
}

func poolMilliseconds(field string, value any) (time.Duration, error) {
	ms, err := sourceUint(value)
	if n, ok := value.(int); ok && n >= 0 {
		ms, err = uint64(n), nil
	}
	if err != nil || ms > math.MaxInt64/uint64(time.Millisecond) {
		return 0, fmt.Errorf("poolConfig.%s requires a nonnegative integer in range", field)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func addPoolAddress(q url.Values, u *url.URL, pool PostgresPoolConfig) error {
	_, hasPassword := u.User.Password()
	for _, item := range []struct {
		key   string
		inURL bool
	}{
		{"host", u.Hostname() != ""}, {"port", u.Port() != ""}, {"database", strings.Trim(u.Path, "/") != "" || q.Has("dbname")},
		{"user", u.User.Username() != ""}, {"password", hasPassword},
	} {
		v := pool[item.key]
		if v == nil || item.inURL || q.Has(item.key) {
			continue
		}
		text, ok := v.(string)
		if item.key == "port" {
			text, ok = fmt.Sprint(v), true
		}
		if !ok {
			return fmt.Errorf("invalid PostgreSQL poolConfig.%s", item.key)
		}
		q.Set(item.key, text)
	}
	return nil
}

func tlsForHost(base *tls.Config, host string, port uint16) *tls.Config {
	network, _ := pgconn.NetworkAddress(host, port)
	if base == nil || network == "unix" {
		return nil
	}
	cfg := base.Clone()
	cfg.ServerName = cmp.Or(cfg.ServerName, host)
	return cfg
}

func postgresTLS(value any) (*tls.Config, error) {
	cfg := &tls.Config{}
	switch ssl := value.(type) {
	case bool:
		if !ssl {
			return nil, nil
		}
	case map[string]any:
		for key := range ssl {
			switch key {
			case "ca", "cert", "key", "rejectUnauthorized", "servername":
			default:
				return nil, fmt.Errorf("unsupported PostgreSQL poolConfig.ssl field %q", key)
			}
		}
		if v := ssl["rejectUnauthorized"]; v != nil {
			verify, ok := v.(bool)
			if !ok {
				return nil, errors.New("poolConfig.ssl.rejectUnauthorized requires a boolean")
			}
			cfg.InsecureSkipVerify = !verify
		}
		for _, key := range []string{"cert", "key", "servername"} {
			if v := ssl[key]; v != nil {
				if _, ok := v.(string); !ok {
					return nil, fmt.Errorf("poolConfig.ssl.%s requires a string", key)
				}
			}
		}
		cfg.ServerName, _ = ssl["servername"].(string)
		if ca := ssl["ca"]; ca != nil {
			certs, many := ca.([]any)
			if !many {
				certs = []any{ca}
			}
			cfg.RootCAs = x509.NewCertPool()
			for _, v := range certs {
				pem, ok := v.(string)
				if !ok || !cfg.RootCAs.AppendCertsFromPEM([]byte(pem)) {
					return nil, errors.New("poolConfig.ssl.ca requires PEM certificates")
				}
			}
		}
		if ssl["cert"] != nil || ssl["key"] != nil {
			cert, _ := ssl["cert"].(string)
			key, _ := ssl["key"].(string)
			pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
			if err != nil {
				return nil, errors.New("invalid PostgreSQL client certificate or private key")
			}
			cfg.Certificates = []tls.Certificate{pair}
		}
	default:
		return nil, errors.New("poolConfig.ssl requires a boolean or TLS options object")
	}
	return cfg, nil
}
