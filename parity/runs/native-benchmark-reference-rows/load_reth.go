//go:build ignore

// Load the full rETH archive into four new PostgreSQL business tables for a row comparison.
package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/schema"
)

const namespace = "ponder_go_reth_reference"
const archiveDigest = "4417df89b55f3f05213ad9a0b6c3b2b79b9aaf5d9d07121d5f4c030a8b9a58b8"

type rpcLog struct {
	Address, BlockHash, TransactionHash, Data string
	BlockNumber, BlockTimestamp               hexutil.Uint64
	LogIndex, TransactionIndex                *hexutil.Uint64
	Removed                                   *bool
	Topics                                    []string
}

func readWindow(file string) ([]rpcLog, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stream, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	// Reading to EOF verifies gzip's footer. Each file covers at most 10,000 heights.
	raw, err := io.ReadAll(stream)
	if err != nil {
		return nil, err
	}
	var logs []rpcLog
	if err := json.Unmarshal(raw, &logs); err != nil {
		return nil, err
	}
	if logs == nil {
		return nil, fmt.Errorf("expected an array of rETH logs")
	}
	for i, entry := range logs {
		if entry.LogIndex == nil || entry.TransactionIndex == nil {
			return nil, fmt.Errorf("missing log or transaction index in row %d", i)
		}
	}
	slices.SortFunc(logs, func(a, b rpcLog) int {
		if n := cmp.Compare(a.BlockNumber, b.BlockNumber); n != 0 {
			return n
		}
		return cmp.Compare(*a.LogIndex, *b.LogIndex)
	})
	return logs, nil
}

func copyWindow(ctx context.Context, tx pgx.Tx, logs []rpcLog, events map[string]abi.Event, start, end uint64, previousID *string) (string, error) {
	input := make([][]any, 0, len(logs))
	var transfers, approvals [][]any
	for i, entry := range logs {
		height, index, txn := uint64(entry.BlockNumber), uint64(*entry.LogIndex), uint64(*entry.TransactionIndex)
		if height < start || height > end || entry.Removed == nil || *entry.Removed || entry.BlockTimestamp == 0 ||
			!strings.EqualFold(entry.Address, "0xae78736cd615f374d3085123a210448e74fc6393") || len(entry.Topics) != 3 {
			return "", fmt.Errorf("unexpected rETH log at %d/%d", height, index)
		}
		if i > 0 && entry.BlockNumber == logs[i-1].BlockNumber && *entry.LogIndex == *logs[i-1].LogIndex {
			return "", fmt.Errorf("duplicate log at %d/%d", height, index)
		}
		event, ok := events[entry.Topics[0]]
		if !ok {
			return "", fmt.Errorf("unexpected topic %s", entry.Topics[0])
		}
		args, err := abi.DecodeEventLog(event, entry.Topics, entry.Data)
		if err != nil {
			return "", err
		}
		id, err := checkpoint.Encode(checkpoint.Checkpoint{ChainID: 1, BlockTimestamp: uint64(entry.BlockTimestamp),
			BlockNumber: height, TransactionIndex: txn, EventType: checkpoint.Logs, EventIndex: index})
		if err != nil {
			return "", err
		}
		if id <= *previousID {
			return "", fmt.Errorf("checkpoint out of order at %d/%d", height, index)
		}
		*previousID = id
		fields := args.(map[string]any)
		amount := pgtype.Numeric{Int: fields["amount"].(*big.Int), Valid: true}
		if event.Name == "Transfer" {
			transfers = append(transfers, []any{id, int64(entry.BlockTimestamp), fields["from"], fields["to"], amount})
		} else {
			approvals = append(approvals, []any{id, int64(entry.BlockTimestamp), fields["owner"], fields["spender"], amount})
		}
		input = append(input, []any{height, index, txn, entry.BlockHash, entry.TransactionHash, entry.Topics, entry.Data})
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{namespace, "transfer_event"}, []string{"id", "timestamp", "from", "to", "amount"}, pgx.CopyFromRows(transfers))
	if err != nil {
		return "", err
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{namespace, "approval_event"}, []string{"id", "timestamp", "owner", "spender", "amount"}, pgx.CopyFromRows(approvals))
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func load(ctx context.Context, directory string) error {
	const scaffold = "cmd/ponder/scaffold/api-functions"
	raw, err := os.ReadFile(scaffold + "/abi.json")
	if err != nil {
		return err
	}
	var declarations []abi.Event
	if err := json.Unmarshal(raw, &declarations); err != nil {
		return err
	}
	events := map[string]abi.Event{}
	for _, event := range declarations {
		if event.Type == "event" && (event.Name == "Transfer" || event.Name == "Approval") {
			events[abi.EventSelector(event)] = event
		}
	}
	raw, err = os.ReadFile(scaffold + "/schema.json")
	if err != nil {
		return err
	}
	var model schema.Schema
	if err := json.Unmarshal(raw, &model); err != nil {
		return err
	}
	if err := model.Validate(schema.Multichain); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, "")
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "CREATE SCHEMA "+namespace); err != nil {
			return err
		}
		for _, table := range model.Tables {
			// The pinned rETH benchmark declares business primary keys only.
			if _, err := tx.Exec(ctx, model.TableDDL(table, namespace)); err != nil {
				return err
			}
		}
		digest := sha256.New()
		previousID := ""
		for start := uint64(18_600_000); start <= 23_200_000; start += 10_000 {
			end := min(start+9_999, 23_200_000)
			file := filepath.Join(directory, fmt.Sprintf("%d-%d.json.gz", start, end))
			logs, err := readWindow(file)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			hash, err := copyWindow(ctx, tx, logs, events, start, end, &previousID)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			fmt.Fprintf(digest, "%d %d %s\n", start, end, hash)
		}
		if fmt.Sprintf("%x", digest.Sum(nil)) != archiveDigest {
			return fmt.Errorf("rETH input digest mismatch")
		}
		// The handler initializes a new address to zero and applies deltas on
		// conflict. A self-transfer first touches the sender, then the recipient.
		_, err := tx.Exec(ctx, `SET LOCAL search_path = pg_catalog, ponder_go_reth_reference;
			INSERT INTO account (address, balance, is_owner)
			SELECT address, sum(CASE WHEN position = 1 THEN 0 ELSE delta END), false FROM (
				SELECT address, delta, row_number() OVER (PARTITION BY address ORDER BY id COLLATE "C", side) AS position
				FROM transfer_event CROSS JOIN LATERAL (VALUES ("from", -amount, 0), ("to", amount, 1)) AS changes(address, delta, side)
			) AS ordered_changes GROUP BY address;
			INSERT INTO allowance (owner, spender, amount)
			SELECT DISTINCT ON (owner, spender) owner, spender, amount FROM approval_event
			ORDER BY owner, spender, id COLLATE "C" DESC;`)
		return err
	})
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: go run load_reth.go <archive-directory> (run from the repository root)")
	}
	if err := load(context.Background(), os.Args[1]); err != nil {
		log.Fatal(err)
	}
}
