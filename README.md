# mcp-deadsimple-imap

A tiny MCP server that lets any MCP client fetch and search your email over IMAP. 

Written in Go with zero external dependencies. The server only listens on 127.0.0.1, and will refuse to start on any non-loopback address. Connections to your mail server always use implicit TLS (port 993).

Prebuilt static binaries (Linux amd64/arm64, macOS arm64) are published on every push to main as the [latest release](../../releases/latest).

Note for Gmail and similar providers: you'll need an app password, and IMAP access must be enabled in the account settings.

## Build & run

```sh
$ go build 
$ MCP_MAIL_IMAP_ADDR="bob.com" MCP_MAIL_USER="bob@bob.com" MCP_MAIL_PASS="notbob" ./mcp-deadsimple-imap 
```

## Hook it up to Claude Code

```sh
$ claude mcp add imap --env MCP_MAIL_IMAP_ADDR=bob.com --env MCP_MAIL_USER=bob@bob.com --env MCP_MAIL_PASS=notbob -- /path/to/mcp-deadsimple-imap -stdio
```

## Tools

| Tool | What it does |
|---|---|
| `list_mailboxes` | List all mailboxes (folders) on the account |
| `list_emails` | List the most recent messages in a mailbox, newest first |
| `search_emails` | Server-side search by `from`, `to`, `subject`, `text`, `since`, `before`, `unseen` — criteria are ANDed |
| `get_email` | Fetch one message by UID: headers, attachment list and decoded text body (or raw RFC822 source) |

Message bodies are decoded from MIME (multipart, base64, quoted-printable), with an HTML-to-text fallback when there is no plain-text part. All IMAP access is read-only (`EXAMINE`); nothing is ever marked read, moved or deleted.

## Notes & limitations

- Stateless MCP [streamable HTTP](https://modelcontextprotocol.io/specification/2025-06-18/basic/transports#streamable-http) transport: plain JSON responses, no SSE streaming, no sessions — which is all Claude Code needs. A [stdio](https://modelcontextprotocol.io/specification/2025-06-18/basic/transports#stdio) transport is also available via `-stdio`.
- Charset handling is best-effort without external dependencies: UTF-8, ASCII, ISO-8859-x and Windows-125x are decoded; exotic charsets pass through as-is.
- IMAP search strings are sent as quoted strings; non-ASCII search terms depend on the server accepting 8-bit quoted strings (most do).

## Development

```sh
go test ./...
```

The tests exercise the IMAP protocol parsing against an in-memory fake server, the MIME decoding, and the MCP HTTP handler.
