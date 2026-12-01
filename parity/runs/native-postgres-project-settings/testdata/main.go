// Exercise all native PostgreSQL connection types against the private TLS fixture.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	project, err := config.ReadProjectDatabase(os.Args[1], "")
	must(err)
	if project.Kind != "postgres" {
		panic("project did not select PostgreSQL")
	}
	cfg, err := project.PoolConfig.ConnectionConfig("")
	must(err)
	db, err := store.OpenPostgresConfig(ctx, cfg, store.PostgresPoolOptions{Max: 14})
	must(err)
	defer db.Close()
	model := schema.Schema{Tables: []schema.Table{{Name: "account", Columns: []schema.Column{{Name: "id", Type: "text", Primary: true}}}}}
	ns := fmt.Sprintf("ponder_go_tls_%x", time.Now().UnixNano())
	_, err = store.New(ctx, db, model, ns, schema.Multichain)
	must(err)
	listener, err := store.Listen(ctx, db, "project_setting")
	must(err)
	defer listener.Close()
	must(db.Exec(ctx, "SELECT pg_notify('project_setting','delivered')"))
	n, err := listener.Wait(ctx)
	must(err)
	if n.Payload != "delivered" {
		panic("missing notification")
	}
	rows, err := db.Query(ctx, `SELECT count(*)::text AS n, bool_and(s.ssl AND s.client_dn LIKE '%CN=project_user%') AS verified FROM pg_stat_activity a JOIN pg_stat_ssl s USING(pid) WHERE a.application_name='go_project_probe'`)
	must(err)
	if len(rows.Rows) != 1 || rows.Rows[0]["n"] != "3" || rows.Rows[0]["verified"] != true {
		panic(fmt.Sprintf("pooled, lock and listener sessions: %v", rows.Rows))
	}
	domains, err := store.OpenIndependentPostgres(ctx, store.IndependentStorageOptions{PostgresConfig: cfg, PostgresPoolMax: 5, BusinessNamespace: ns + "_b", SyncNamespace: ns + "_s", Schema: model, Ordering: schema.Multichain})
	must(err)
	must(domains.Close(ctx))
	ssl := project.PoolConfig["ssl"].(map[string]any)
	for _, tc := range []struct {
		name string
		ssl  any
	}{
		{"plaintext", false},
		{"untrusted CA", map[string]any{"cert": ssl["cert"], "key": ssl["key"]}},
		{"wrong host", map[string]any{"ca": ssl["ca"], "cert": ssl["cert"], "key": ssl["key"], "servername": "another.invalid"}},
		{"no client certificate", map[string]any{"ca": ssl["ca"]}},
	} {
		pool := maps.Clone(project.PoolConfig)
		pool["ssl"] = tc.ssl
		negative, err := pool.ConnectionConfig("")
		must(err)
		b, err := store.OpenPostgresConfig(ctx, negative, store.PostgresPoolOptions{})
		if err == nil {
			b.Close()
			panic("accepted " + tc.name)
		}
		fmt.Println("rejected", tc.name)
	}
	fmt.Println("verified mutual TLS for pooled SQL, deployment pin, LISTEN/NOTIFY and independent storage")
}
