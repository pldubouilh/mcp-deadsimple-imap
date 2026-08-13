// Minimal MCP stdio transport: newline-delimited JSON-RPC 2.0 on
// stdin/stdout. Logs go to stderr (the log package default), which the
// MCP spec allows for stdio servers.
package main

import (
	"bufio"
	"encoding/json"
	"log"
	"os"
)

func serveStdio() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 4<<20)
	out := json.NewEncoder(os.Stdout)

	for in.Scan() {
		line := in.Bytes()
		if len(line) == 0 {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			out.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{-32700, "parse error"}})
			continue
		}

		// Notifications (no id) get no response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
		result, rerr := dispatch(req.Method, req.Params)
		if rerr != nil {
			resp.Error = rerr
		} else {
			resp.Result = result
		}
		if err := out.Encode(resp); err != nil {
			log.Printf("write response: %v", err)
		}
	}
	if err := in.Err(); err != nil {
		log.Fatalf("read stdin: %v", err)
	}
}
