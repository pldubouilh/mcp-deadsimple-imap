// mcp-deadsimple-imap: a dependency-free MCP server exposing IMAP email
// access as tools, over MCP streamable HTTP on loopback only, or over
// stdio with -stdio.
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

// ---------------------------------------------------------------------------
// Configuration. Hardcoded credentials live here; each value can also be
// overridden with the corresponding environment variable.
// ---------------------------------------------------------------------------

var (
	imapAddr = envOr("MCP_MAIL_IMAP_ADDR", "") // IMAP over implicit TLS
	username = envOr("MCP_MAIL_USER", "")
	password = envOr("MCP_MAIL_PASS", "")

	listenAddr = envOr("MCP_MAIL_LISTEN", "127.0.0.1:8765")
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// checkCredentials verifies at startup that the IMAP server accepts a login,
// so bad credentials fail fast instead of at first tool use.
func checkCredentials() {
	if imapAddr == "" {
		log.Fatal("no mail server configured: set MCP_MAIL_IMAP_ADDR")
	}
	c, err := imapDial()
	if err != nil {
		log.Fatalf("IMAP credential check failed: %v", err)
	}
	c.close()
	log.Printf("IMAP login OK (%s as %s)", imapAddr, username)
}

func main() {
	stdio := flag.Bool("stdio", false, "serve MCP over stdin/stdout instead of HTTP")
	flag.Parse()

	if *stdio {
		checkCredentials()
		serveStdio()
		return
	}

	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		log.Fatalf("invalid listen address %q: %v", listenAddr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		log.Fatalf("refusing to listen on %q: only loopback addresses are allowed", listenAddr)
	}

	checkCredentials()

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", handleMCP)

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("mcp-deadsimple-imap server listening on http://%s/mcp", listenAddr)
	log.Printf("register with: claude mcp add --transport http imap http://%s/mcp", listenAddr)
	log.Fatal(srv.ListenAndServe())
}
