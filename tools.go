// MCP tool definitions and their implementations.
package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type toolDef struct {
	name        string
	description string
	schema      map[string]any
	run         func(args map[string]any) (string, error)
}

var tools = []toolDef{
	{
		name:        "list_mailboxes",
		description: "List all IMAP mailboxes (folders) on the account.",
		schema:      schemaObj(nil, nil),
		run:         runListMailboxes,
	},
	{
		name:        "list_emails",
		description: "List the most recent emails in an IMAP mailbox, newest first. Returns UID, date, from, to, subject and size for each message.",
		schema: schemaObj(map[string]any{
			"mailbox": prop("string", "Mailbox to list (default: INBOX)"),
			"limit":   prop("integer", "Maximum number of messages to return (default: 20)"),
		}, nil),
		run: runListEmails,
	},
	{
		name:        "search_emails",
		description: "Search an IMAP mailbox with server-side IMAP SEARCH. All given criteria are ANDed together. Returns matching message summaries, newest first.",
		schema: schemaObj(map[string]any{
			"mailbox": prop("string", "Mailbox to search (default: INBOX)"),
			"from":    prop("string", "Match sender address/name"),
			"to":      prop("string", "Match recipient address/name"),
			"subject": prop("string", "Match text in the Subject header"),
			"text":    prop("string", "Match text anywhere in the message (headers and body)"),
			"since":   prop("string", "Only messages on or after this date, YYYY-MM-DD"),
			"before":  prop("string", "Only messages strictly before this date, YYYY-MM-DD"),
			"unseen":  prop("boolean", "Only unread messages"),
			"limit":   prop("integer", "Maximum number of results (default: 20)"),
		}, nil),
		run: runSearchEmails,
	},
	{
		name:        "get_email",
		description: "Fetch one email by UID from an IMAP mailbox and return its headers, attachment list and decoded text body.",
		schema: schemaObj(map[string]any{
			"uid":     prop("integer", "Message UID, as returned by list_emails or search_emails"),
			"mailbox": prop("string", "Mailbox containing the message (default: INBOX)"),
			"raw":     prop("boolean", "Return the raw RFC822 source instead of the parsed message"),
		}, []string{"uid"}),
		run: runGetEmail,
	},
}

func toolList() []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]any{
			"name":        t.name,
			"description": t.description,
			"inputSchema": t.schema,
		})
	}
	return out
}

// ---------------------------------------------------------------------------
// Schema and argument helpers
// ---------------------------------------------------------------------------

func prop(typ, desc string) map[string]any {
	return map[string]any{"type": typ, "description": desc}
}

func schemaObj(props map[string]any, required []string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func argStr(args map[string]any, key, def string) string {
	if v, ok := args[key].(string); ok && v != "" {
		return v
	}
	return def
}

func argInt(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func argBool(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}

func jsonString(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func sortNewestFirst(sums []emailSummary) {
	sort.Slice(sums, func(i, j int) bool { return sums[i].UID > sums[j].UID })
}

// ---------------------------------------------------------------------------
// IMAP tools
// ---------------------------------------------------------------------------

func runListMailboxes(map[string]any) (string, error) {
	c, err := imapDial()
	if err != nil {
		return "", err
	}
	defer c.close()
	names, err := c.listMailboxes()
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "no mailboxes found", nil
	}
	return jsonString(names)
}

func runListEmails(args map[string]any) (string, error) {
	mailbox := argStr(args, "mailbox", "INBOX")
	limit := max(argInt(args, "limit", 20), 1)

	c, err := imapDial()
	if err != nil {
		return "", err
	}
	defer c.close()

	exists, err := c.selectMailbox(mailbox)
	if err != nil {
		return "", err
	}
	if exists == 0 {
		return fmt.Sprintf("mailbox %q is empty", mailbox), nil
	}
	lo := max(exists-limit+1, 1)
	sums, err := c.fetchSummaries(fmt.Sprintf("%d:%d", lo, exists), mailbox, false)
	if err != nil {
		return "", err
	}
	sortNewestFirst(sums)
	return jsonString(sums)
}

func runSearchEmails(args map[string]any) (string, error) {
	mailbox := argStr(args, "mailbox", "INBOX")
	limit := max(argInt(args, "limit", 20), 1)

	criteria, err := buildSearchCriteria(args)
	if err != nil {
		return "", err
	}

	c, err := imapDial()
	if err != nil {
		return "", err
	}
	defer c.close()

	if _, err := c.selectMailbox(mailbox); err != nil {
		return "", err
	}
	uids, err := c.uidSearch(criteria)
	if err != nil {
		return "", err
	}
	if len(uids) == 0 {
		return "no messages match", nil
	}
	total := len(uids)
	if total > limit {
		uids = uids[total-limit:] // UIDs come back ascending; keep the newest
	}
	set := make([]string, len(uids))
	for i, u := range uids {
		set[i] = strconv.Itoa(u)
	}
	sums, err := c.fetchSummaries(strings.Join(set, ","), mailbox, true)
	if err != nil {
		return "", err
	}
	sortNewestFirst(sums)
	out, err := jsonString(sums)
	if err != nil {
		return "", err
	}
	if total > limit {
		out = fmt.Sprintf("%d messages match, showing the %d newest:\n%s", total, limit, out)
	}
	return out, nil
}

func buildSearchCriteria(args map[string]any) (string, error) {
	var parts []string
	for _, f := range []struct{ arg, field string }{
		{"from", "FROM"}, {"to", "TO"}, {"subject", "SUBJECT"}, {"text", "TEXT"},
	} {
		if v := argStr(args, f.arg, ""); v != "" {
			parts = append(parts, f.field+" "+imapQuote(v))
		}
	}
	for _, f := range []struct{ arg, field string }{{"since", "SINCE"}, {"before", "BEFORE"}} {
		v := argStr(args, f.arg, "")
		if v == "" {
			continue
		}
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return "", fmt.Errorf("invalid %s date %q, expected YYYY-MM-DD", f.arg, v)
		}
		parts = append(parts, f.field+" "+t.Format("2-Jan-2006"))
	}
	if argBool(args, "unseen") {
		parts = append(parts, "UNSEEN")
	}
	if len(parts) == 0 {
		return "ALL", nil
	}
	return strings.Join(parts, " "), nil
}

func runGetEmail(args map[string]any) (string, error) {
	uid := argInt(args, "uid", 0)
	if uid <= 0 {
		return "", fmt.Errorf("a positive integer uid is required")
	}
	mailbox := argStr(args, "mailbox", "INBOX")

	c, err := imapDial()
	if err != nil {
		return "", err
	}
	defer c.close()

	if _, err := c.selectMailbox(mailbox); err != nil {
		return "", err
	}
	raw, err := c.fetchRaw(uid)
	if err != nil {
		return "", err
	}
	if argBool(args, "raw") {
		return truncate(raw, 2*maxBodyChars), nil
	}
	return formatMessage(raw), nil
}
