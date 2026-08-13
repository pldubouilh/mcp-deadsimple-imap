package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// IMAP
// ---------------------------------------------------------------------------

const sampleHeaders = "From: Alice <alice@example.com>\r\n" +
	"To: bob@example.com\r\n" +
	"Subject: =?utf-8?q?H=C3=A9llo_there?=\r\n" +
	"Date: Tue, 12 Aug 2025 10:00:00 +0000\r\n" +
	"\r\n"

func fakeIMAPServer(t *testing.T, conn net.Conn) {
	t.Helper()
	defer conn.Close()
	r := bufio.NewReader(conn)
	fmt.Fprintf(conn, "* OK fake server ready\r\n")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 3)
		if len(fields) < 2 {
			return
		}
		tag := fields[0]
		cmd := strings.ToUpper(fields[1])
		rest := ""
		if len(fields) == 3 {
			rest = fields[2]
		}
		if cmd == "UID" {
			sub := strings.SplitN(rest, " ", 2)
			cmd, rest = "UID "+strings.ToUpper(sub[0]), sub[1]
		}
		switch cmd {
		case "LOGIN":
			fmt.Fprintf(conn, "%s OK logged in\r\n", tag)
		case "LIST":
			name := "Work/Sp\xc3\xa4ter" // exercise literal mailbox names
			fmt.Fprintf(conn, "* LIST (\\HasNoChildren) \"/\" \"INBOX\"\r\n")
			fmt.Fprintf(conn, "* LIST (\\HasNoChildren) \"/\" {%d}\r\n%s\r\n", len(name), name)
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "EXAMINE":
			fmt.Fprintf(conn, "* FLAGS (\\Seen \\Deleted)\r\n")
			fmt.Fprintf(conn, "* 3 EXISTS\r\n")
			fmt.Fprintf(conn, "%s OK [READ-ONLY] done\r\n", tag)
		case "FETCH", "UID FETCH":
			if strings.Contains(rest, "HEADER.FIELDS") {
				fmt.Fprintf(conn, "* 3 FETCH (UID 42 RFC822.SIZE 1234 INTERNALDATE \"12-Aug-2025 10:00:00 +0000\" BODY[HEADER.FIELDS (FROM TO SUBJECT DATE)] {%d}\r\n%s)\r\n", len(sampleHeaders), sampleHeaders)
			} else {
				raw := sampleHeaders + "the body\r\n"
				fmt.Fprintf(conn, "* 3 FETCH (UID 42 BODY[] {%d}\r\n%s)\r\n", len(raw), raw)
			}
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "UID SEARCH":
			fmt.Fprintf(conn, "* SEARCH 40 41 42\r\n")
			fmt.Fprintf(conn, "%s OK done\r\n", tag)
		case "LOGOUT":
			fmt.Fprintf(conn, "* BYE\r\n%s OK bye\r\n", tag)
			return
		default:
			fmt.Fprintf(conn, "%s BAD unknown command %s\r\n", tag, cmd)
		}
	}
}

func testIMAPClient(t *testing.T) *imapClient {
	t.Helper()
	server, client := net.Pipe()
	go fakeIMAPServer(t, server)
	c, err := newIMAPClient(client)
	if err != nil {
		t.Fatalf("newIMAPClient: %v", err)
	}
	t.Cleanup(c.close)
	return c
}

func TestIMAPListMailboxes(t *testing.T) {
	c := testIMAPClient(t)
	names, err := c.listMailboxes()
	if err != nil {
		t.Fatalf("listMailboxes: %v", err)
	}
	want := []string{"INBOX", "Work/Später"}
	if len(names) != 2 || names[0] != want[0] || names[1] != want[1] {
		t.Fatalf("listMailboxes = %q, want %q", names, want)
	}
}

func TestIMAPSelectAndFetchSummaries(t *testing.T) {
	c := testIMAPClient(t)
	exists, err := c.selectMailbox("INBOX")
	if err != nil {
		t.Fatalf("selectMailbox: %v", err)
	}
	if exists != 3 {
		t.Fatalf("exists = %d, want 3", exists)
	}
	sums, err := c.fetchSummaries("1:3", "INBOX", false)
	if err != nil {
		t.Fatalf("fetchSummaries: %v", err)
	}
	if len(sums) != 1 {
		t.Fatalf("got %d summaries, want 1", len(sums))
	}
	s := sums[0]
	if s.UID != 42 || s.Size != 1234 || s.Subject != "Héllo there" || !strings.Contains(s.From, "alice@example.com") {
		t.Fatalf("unexpected summary: %+v", s)
	}
}

func TestIMAPSearchAndFetchRaw(t *testing.T) {
	c := testIMAPClient(t)
	uids, err := c.uidSearch("ALL")
	if err != nil {
		t.Fatalf("uidSearch: %v", err)
	}
	if len(uids) != 3 || uids[2] != 42 {
		t.Fatalf("uidSearch = %v, want [40 41 42]", uids)
	}
	raw, err := c.fetchRaw(42)
	if err != nil {
		t.Fatalf("fetchRaw: %v", err)
	}
	if !strings.Contains(raw, "the body") || !strings.Contains(raw, "From: Alice") {
		t.Fatalf("unexpected raw message: %q", raw)
	}
}

// ---------------------------------------------------------------------------
// MIME parsing
// ---------------------------------------------------------------------------

func TestFormatMessageMultipart(t *testing.T) {
	raw := "From: Bob <bob@example.com>\r\n" +
		"To: alice@example.com\r\n" +
		"Subject: =?iso-8859-1?q?caf=E9_agenda?=\r\n" +
		"Date: Tue, 12 Aug 2025 10:00:00 +0000\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=BOUND\r\n" +
		"\r\n" +
		"--BOUND\r\n" +
		"Content-Type: multipart/alternative; boundary=INNER\r\n" +
		"\r\n" +
		"--INNER\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" +
		"Caf=C3=A9 r=C3=A9union at 10.\r\n" +
		"--INNER\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<p>Caf&eacute; r&eacute;union at 10.</p>\r\n" +
		"--INNER--\r\n" +
		"--BOUND\r\n" +
		"Content-Type: application/pdf; name=\"agenda.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"Content-Disposition: attachment; filename=\"agenda.pdf\"\r\n" +
		"\r\n" +
		"JVBERi0xLjQK\r\n" +
		"--BOUND--\r\n"

	out := formatMessage(raw)
	for _, want := range []string{
		"Subject: café agenda",
		"Café réunion at 10.",
		"agenda.pdf (application/pdf, 9 bytes)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("formatMessage output missing %q:\n%s", want, out)
		}
	}
}

func TestFormatMessageHTMLOnly(t *testing.T) {
	raw := "From: x@example.com\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<html><head><style>p{color:red}</style></head><body><p>Hello &amp; goodbye</p></body></html>"
	out := formatMessage(raw)
	if !strings.Contains(out, "Hello & goodbye") || strings.Contains(out, "color:red") {
		t.Errorf("html fallback wrong:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// MCP HTTP handler
// ---------------------------------------------------------------------------

func mcpPost(t *testing.T, srv *httptest.Server, body string) (int, rpcResponse) {
	t.Helper()
	resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	var r rpcResponse
	json.NewDecoder(resp.Body).Decode(&r)
	return resp.StatusCode, r
}

func TestMCPHandler(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", handleMCP)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// initialize echoes the client's protocol version
	code, r := mcpPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if code != 200 || r.Error != nil {
		t.Fatalf("initialize: code=%d err=%v", code, r.Error)
	}
	res := r.Result.(map[string]any)
	if res["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion = %v", res["protocolVersion"])
	}

	// notifications get 202 and no body
	code, _ = mcpPost(t, srv, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if code != 202 {
		t.Fatalf("notification: code=%d, want 202", code)
	}

	// tools/list returns all tools
	code, r = mcpPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != 200 || r.Error != nil {
		t.Fatalf("tools/list: code=%d err=%v", code, r.Error)
	}
	listed := r.Result.(map[string]any)["tools"].([]any)
	if len(listed) != len(tools) {
		t.Fatalf("tools/list returned %d tools, want %d", len(listed), len(tools))
	}

	// unknown tool is a JSON-RPC error
	_, r = mcpPost(t, srv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope"}}`)
	if r.Error == nil {
		t.Fatal("expected error for unknown tool")
	}

	// unknown method
	_, r = mcpPost(t, srv, `{"jsonrpc":"2.0","id":4,"method":"resources/list"}`)
	if r.Error == nil || r.Error.Code != -32601 {
		t.Fatalf("expected -32601, got %v", r.Error)
	}

	// GET is not supported
	resp, err := http.Get(srv.URL + "/mcp")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: code=%d, want 405", resp.StatusCode)
	}
}

func TestBuildSearchCriteria(t *testing.T) {
	crit, err := buildSearchCriteria(map[string]any{
		"from": "alice", "subject": "hi \"there\"", "since": "2025-08-01", "unseen": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `FROM "alice" SUBJECT "hi \"there\"" SINCE 1-Aug-2025 UNSEEN`
	if crit != want {
		t.Fatalf("criteria = %q, want %q", crit, want)
	}
	if crit, _ := buildSearchCriteria(map[string]any{}); crit != "ALL" {
		t.Fatalf("empty criteria = %q, want ALL", crit)
	}
	if _, err := buildSearchCriteria(map[string]any{"since": "01/02/2025"}); err == nil {
		t.Fatal("expected error for bad date")
	}
}
