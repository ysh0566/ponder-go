// This test runs inside the project produced by ponder init --template uniswap-v3-flash.
package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/factory"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type flashCapture struct {
	ChainID, FactoryStart, Start, End uint64
	Pools                             map[string]runtime.Log
	Tokens                            map[string][]string
	Timestamps                        map[string]string
	Candidates                        []runtime.Log
}

func readJSON(t *testing.T, path string, target any) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var input io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		reader, err := gzip.NewReader(file)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		input = reader
	}
	if err := json.NewDecoder(input).Decode(target); err != nil {
		t.Fatal(err)
	}
}

func (c flashCapture) tokenCall(_ context.Context, method string, params any) (json.RawMessage, error) {
	args, ok := params.([]any)
	if method != "eth_call" || !ok || len(args) != 2 || args[1] != "latest" {
		return nil, fmt.Errorf("unexpected immutable read %s %v", method, params)
	}
	call, ok := args[0].(map[string]string)
	if !ok {
		return nil, fmt.Errorf("unexpected call object %v", args[0])
	}
	results := c.Tokens[strings.ToLower(call["to"])]
	if len(results) != 2 {
		return nil, fmt.Errorf("unknown pool %s", call["to"])
	}
	switch call["data"] {
	case "0x0dfe1681":
		return json.Marshal(results[0])
	case "0xd21220a7":
		return json.Marshal(results[1])
	default:
		return nil, fmt.Errorf("unknown token getter %s", call["data"])
	}
}

func blockNumber(t *testing.T, hex string) uint64 {
	t.Helper()
	n, err := runtime.Number(hex)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFlashHistory(t *testing.T) {
	ctx := t.Context()
	var capture flashCapture
	readJSON(t, "archive.json.gz", &capture)
	var expected struct {
		Events int
		Digest string
		Tables map[string][]map[string]any
	}
	readJSON(t, "reference.json", &expected)
	var model schema.Schema
	var network networkConfig
	readJSON(t, "schema.json", &model)
	readJSON(t, "network.json", &network)
	cfg, handlers := project(network, nil)
	contract := cfg.Contracts[0]
	discovery, err := factory.Build(*contract.Factory)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := abi.Parse(string(contract.ABI))
	if err != nil {
		t.Fatal(err)
	}
	name := contract.Name + ":Flash"
	handler := handlers[name]
	if handler == nil || capture.ChainID != network.ID || capture.FactoryStart != contract.StartBlock ||
		capture.Start != 20000000 || capture.End != 20372000 || len(capture.Candidates) != 322 {
		t.Fatal("incomplete fixture or unexpected template configuration")
	}
	births := make(map[string]runtime.Log)
	for key, log := range capture.Pools {
		height := blockNumber(t, log.BlockNumber)
		if height < capture.FactoryStart || height > capture.End || log.Removed || log.Address != discovery.Address ||
			len(log.Topics) == 0 || log.Topics[0] != discovery.EventSelector {
			t.Fatalf("invalid discovery %v", log)
		}
		child, err := discovery.ChildAddress(log.Topics, log.Data)
		if err != nil || strings.ToLower(child) != key {
			t.Fatalf("factory child %q for %s: %v", child, key, err)
		}
		births[key] = log
	}
	var backend store.Backend
	if url := os.Getenv("PONDER_LOCAL_DATABASE_URL"); url != "" {
		backend, err = store.OpenPostgres(ctx, url)
	} else {
		backend, err = store.OpenPGlite(ctx, os.Getenv("PONDER_PGLITE_DIR"))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	db, err := store.New(ctx, backend, model, os.Getenv("PONDER_DATABASE_SCHEMA"), projectOrdering)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnableProtocolCache(ctx); err != nil {
		t.Fatal(err)
	}
	client, err := rpc.NewSourceTransportClient(1, capture.tokenCall)
	if err != nil {
		t.Fatal(err)
	}
	client.ChainID, client.Retries = network.ID, 0
	digest := sha256.New()
	events := 0
	previous := ""
	for _, log := range capture.Candidates {
		cp := checkpoint.Checkpoint{
			BlockTimestamp: blockNumber(t, capture.Timestamps[log.BlockHash]), ChainID: network.ID,
			BlockNumber: blockNumber(t, log.BlockNumber), TransactionIndex: blockNumber(t, log.TransactionIndex),
			EventType: checkpoint.Logs, EventIndex: blockNumber(t, log.LogIndex),
		}
		id := checkpoint.MustEncode(cp)
		if id <= previous || cp.BlockNumber < capture.Start || cp.BlockNumber > capture.End || log.Removed ||
			len(log.Topics) == 0 || log.Topics[0] != pool.Events["Flash"].ID.Hex() {
			t.Fatalf("unexpected candidate at %s", id)
		}
		previous = id
		birth, ok := births[strings.ToLower(log.Address)]
		if !ok {
			continue
		}
		height := blockNumber(t, birth.BlockNumber)
		if height > cp.BlockNumber || (height == cp.BlockNumber && blockNumber(t, birth.LogIndex) >= cp.EventIndex) {
			continue
		}
		args, err := pool.DecodeEvent("Flash", log.Topics, log.Data)
		if err != nil {
			t.Fatal(err)
		}
		event := runtime.Event{ID: id, Name: name, Args: args, Log: &log, Block: runtime.Block{
			Number: log.BlockNumber, Hash: log.BlockHash, Timestamp: capture.Timestamps[log.BlockHash],
		}}
		err = db.Apply(ctx, store.Event{ID: id, Name: name, Checkpoint: cp}, func(writer *store.Writer) error {
			return handler(ctx, &runtime.Context{Event: event, DB: writer, Client: client.WithCache(writer.SourceRPCRequestCache()), Chain: network.chain()})
		})
		if err != nil {
			t.Fatalf("callback at %s: %v", id, err)
		}
		fmt.Fprintln(digest, id, log.BlockHash, log.TransactionHash)
		events++
	}
	if hash := fmt.Sprintf("%x", digest.Sum(nil)); hash != expected.Digest || events != expected.Events || events != 318 {
		t.Fatalf("delivered %d events with digest %s, want %d and %s", events, hash, expected.Events, expected.Digest)
	}
	for _, name := range []string{"token_borrowed", "token_paid"} {
		rows, err := db.QueryReadOnly(ctx, `SELECT address, amount::text AS amount FROM `+name+` ORDER BY address COLLATE "C"`)
		if err != nil {
			t.Fatal(err)
		}
		want := expected.Tables[name]
		if len(rows.Rows) != 37 || len(want) != len(rows.Rows) {
			t.Fatalf("%s rows %d want %d", name, len(rows.Rows), len(want))
		}
		for i, row := range rows.Rows {
			if !reflect.DeepEqual(row, want[i]) {
				t.Fatalf("%s row %d: got %v want %v", name, i, row, want[i])
			}
		}
	}
}
