package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
)

func usage() {
	fmt.Fprintln(os.Stderr, "Usage:")
	fmt.Fprintln(os.Stderr, "  tsm serve                 run the supervisor in the foreground")
	fmt.Fprintln(os.Stderr, "  tsm start                 start the supervisor in the background if needed")
	fmt.Fprintln(os.Stderr, "  tsm call <action> [b64json]  call a supervisor RPC action")
	fmt.Fprintln(os.Stderr, "  tsm cleanup               stop processes recorded by a previous supervisor")
	fmt.Fprintln(os.Stderr, "  tsm status                print full supervisor status")
	fmt.Fprintln(os.Stderr, "  tsm version               print version")
}

func printJSONLine(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func printJSONIndented(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func main() {
	log.SetFlags(log.LstdFlags)
	dataDir := resolveDataDir()
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	switch args[0] {
	case "serve":
		if err := runServer(dataDir); err != nil {
			log.Printf("fatal: %v", err)
			os.Exit(1)
		}
	case "start":
		printJSONLine(ensureDaemon(dataDir))
	case "call":
		if len(args) < 2 {
			usage()
			os.Exit(2)
		}
		action := args[1]
		var payload json.RawMessage
		if len(args) >= 3 && args[2] != "" {
			raw, err := base64.StdEncoding.DecodeString(args[2])
			if err != nil {
				printJSONLine(newErr(fmt.Errorf("invalid payload encoding: %v", err)))
				return
			}
			if len(raw) > 0 && !json.Valid(raw) {
				printJSONLine(newErr(fmt.Errorf("payload is not valid JSON")))
				return
			}
			payload = raw
		}
		printJSONLine(doRPC(dataDir, action, payload))
	case "cleanup":
		if err := cleanupRunRecordsWithLock(dataDir); err != nil {
			printJSONLine(newErr(err))
			os.Exit(1)
		}
		printJSONLine(newOK(map[string]any{"cleaned": true}))
	case "status":
		printJSONIndented(doRPC(dataDir, "status", nil))
	case "version":
		fmt.Println(appVersion)
	default:
		usage()
		os.Exit(2)
	}
}
