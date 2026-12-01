//go:build ignore

// Decode the verified benchmark log windows with the ABI used by the Go simulation.
package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/ysh0566/ponder-go/abi"
)

func decodeFile(path string, events map[string]abi.Event) (map[string]int, error) {
	counts := make(map[string]int)
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stream, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	input := json.NewDecoder(stream)
	var headers json.RawMessage
	if err := input.Decode(&headers); err != nil {
		return nil, err
	}
	for {
		var block [4]json.RawMessage
		if err := input.Decode(&block); err != nil {
			if errors.Is(err, io.EOF) {
				return counts, nil
			}
			return nil, err
		}
		var rows [][5]json.RawMessage
		if err := json.Unmarshal(block[3], &rows); err != nil {
			return nil, err
		}
		for _, row := range rows {
			var topics []string
			var data string
			if err := json.Unmarshal(row[3], &topics); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(row[4], &data); err != nil {
				return nil, err
			}
			if len(topics) == 0 {
				return nil, fmt.Errorf("empty topic list at %s/%s", block[0], row[0])
			}
			event, ok := events[topics[0]]
			if !ok {
				return nil, fmt.Errorf("unknown event at %s/%s", block[0], row[0])
			}
			value, err := abi.DecodeEventLog(event, topics, data)
			if err != nil {
				return nil, fmt.Errorf("block %s log %s: %w", block[0], row[0], err)
			}
			args, ok := value.(map[string]any)
			if !ok || len(args) != len(event.Inputs) {
				return nil, fmt.Errorf("unexpected arguments at %s/%s", block[0], row[0])
			}
			for _, param := range event.Inputs {
				if args[param.Name] == nil {
					return nil, fmt.Errorf("missing %s at %s/%s", param.Name, block[0], row[0])
				}
			}
			counts[event.Name]++
		}
	}
}

func main() {
	chain := flag.String("chain", "ethereum", "benchmark chain (ethereum, unichain, optimism or base)")
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal("pass the verified archive directory and run from the repository root")
	}
	raw, err := os.ReadFile("parity/simulation/uniswap-v4/config.json")
	if err != nil {
		log.Fatal(err)
	}
	var config struct {
		Contracts map[string]struct{ ABI []abi.Event }
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		log.Fatal(err)
	}
	events := make(map[string]abi.Event)
	for _, event := range config.Contracts["PoolManager"].ABI {
		if event.Type == "event" && (event.Name == "Initialize" || event.Name == "Swap") {
			events[abi.EventSelector(event)] = event
		}
	}
	var manifest struct {
		Windows []struct{ From, To, Initialize, Swap int }
	}
	if *chain != "ethereum" && *chain != "unichain" && *chain != "optimism" && *chain != "base" {
		log.Fatalf("unknown benchmark chain %q", *chain)
	}
	raw, err = os.ReadFile(filepath.Join("parity/runs", "native-uniswap-"+*chain+"-input", "manifest.json"))
	if err != nil {
		log.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		log.Fatal(err)
	}
	var pools, swaps int
	for _, w := range manifest.Windows {
		file := filepath.Join(flag.Arg(0), fmt.Sprintf("%d-%d.jsonl.gz", w.From, w.To))
		counts, err := decodeFile(file, events)
		if err != nil {
			log.Fatalf("%s: %v", file, err)
		}
		if counts["Initialize"] != w.Initialize || counts["Swap"] != w.Swap {
			log.Fatalf("%s: unexpected decoded counts %v", file, counts)
		}
		pools += counts["Initialize"]
		swaps += counts["Swap"]
	}
	fmt.Printf("Decoded %d Initialize and %d Swap logs across %d windows.\n", pools, swaps, len(manifest.Windows))
}
