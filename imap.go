// Minimal IMAP4rev1 client over implicit TLS — just enough for LOGIN, LIST,
// SELECT, SEARCH and FETCH.
package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type imapClient struct {
	conn net.Conn
	r    *bufio.Reader
	seq  int
}

// imapResp is one untagged response line. Server literals ({n}\r\n...) are
// pulled out into literals and replaced in text with a <literal k> marker.
type imapResp struct {
	text     string
	literals []string
}

func imapDial() (*imapClient, error) {
	if imapAddr == "" {
		return nil, fmt.Errorf("IMAP is not configured (MCP_MAIL_IMAP_ADDR is empty)")
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", imapAddr, nil)
	if err != nil {
		return nil, fmt.Errorf("imap dial %s: %w", imapAddr, err)
	}
	conn.SetDeadline(time.Now().Add(3 * time.Minute))
	return newIMAPClient(conn)
}

func newIMAPClient(conn net.Conn) (*imapClient, error) {
	c := &imapClient{conn: conn, r: bufio.NewReader(conn)}
	if _, _, err := c.readLine(); err != nil { // server greeting
		conn.Close()
		return nil, fmt.Errorf("imap greeting: %w", err)
	}
	if _, err := c.cmd("LOGIN %s %s", imapQuote(username), imapQuote(password)); err != nil {
		conn.Close()
		return nil, fmt.Errorf("imap login: %w", err)
	}
	return c, nil
}

func (c *imapClient) close() {
	c.cmd("LOGOUT")
	c.conn.Close()
}

// cmd sends one tagged command and collects untagged responses until the
// tagged completion line arrives.
func (c *imapClient) cmd(format string, args ...any) ([]imapResp, error) {
	c.seq++
	tag := fmt.Sprintf("a%03d", c.seq)
	if _, err := fmt.Fprintf(c.conn, "%s %s\r\n", tag, fmt.Sprintf(format, args...)); err != nil {
		return nil, fmt.Errorf("imap write: %w", err)
	}
	var resps []imapResp
	for {
		text, lits, err := c.readLine()
		if err != nil {
			return nil, fmt.Errorf("imap read: %w", err)
		}
		if rest, ok := strings.CutPrefix(text, tag+" "); ok {
			if strings.HasPrefix(rest, "OK") {
				return resps, nil
			}
			return nil, fmt.Errorf("imap: %s", rest)
		}
		resps = append(resps, imapResp{text, lits})
	}
}

var literalSuffix = regexp.MustCompile(`\{(\d+)\}$`)

// readLine reads one logical response line, resolving any {n} literals.
func (c *imapClient) readLine() (string, []string, error) {
	var sb strings.Builder
	var lits []string
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return "", nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if m := literalSuffix.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			sb.WriteString(strings.TrimSuffix(line, m[0]))
			buf := make([]byte, n)
			if _, err := io.ReadFull(c.r, buf); err != nil {
				return "", nil, err
			}
			lits = append(lits, string(buf))
			fmt.Fprintf(&sb, "<literal %d>", len(lits)-1)
			continue
		}
		sb.WriteString(line)
		return sb.String(), lits, nil
	}
}

// imapQuote renders s as an IMAP quoted string. CR/LF are stripped since they
// cannot appear in quoted strings.
func imapQuote(s string) string {
	s = strings.NewReplacer("\\", `\\`, `"`, `\"`, "\r", " ", "\n", " ").Replace(s)
	return `"` + s + `"`
}

// ---------------------------------------------------------------------------
// Operations
// ---------------------------------------------------------------------------

var (
	listRe         = regexp.MustCompile(`^\* LIST \([^)]*\) (?:"(?:\\.|[^"\\])*"|NIL) (.*)$`)
	litMarkerRe    = regexp.MustCompile(`^<literal (\d+)>$`)
	existsRe       = regexp.MustCompile(`^\* (\d+) EXISTS$`)
	uidRe          = regexp.MustCompile(`UID (\d+)`)
	sizeRe         = regexp.MustCompile(`RFC822\.SIZE (\d+)`)
	internalDateRe = regexp.MustCompile(`INTERNALDATE "([^"]+)"`)
	fetchRe        = regexp.MustCompile(`^\* \d+ FETCH `)
)

func (c *imapClient) listMailboxes() ([]string, error) {
	resps, err := c.cmd(`LIST "" "*"`)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range resps {
		m := listRe.FindStringSubmatch(r.text)
		if m == nil {
			continue
		}
		names = append(names, imapDecodeName(m[1], r.literals))
	}
	return names, nil
}

// imapDecodeName resolves a mailbox name that may be quoted, a literal
// marker, or a bare atom.
func imapDecodeName(s string, lits []string) string {
	if m := litMarkerRe.FindStringSubmatch(s); m != nil {
		k, _ := strconv.Atoi(m[1])
		if k < len(lits) {
			return lits[k]
		}
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		body := s[1 : len(s)-1]
		body = strings.ReplaceAll(body, `\"`, `"`)
		body = strings.ReplaceAll(body, `\\`, `\`)
		return body
	}
	return s
}

// selectMailbox opens a mailbox read-only and returns its message count.
func (c *imapClient) selectMailbox(name string) (int, error) {
	resps, err := c.cmd("EXAMINE %s", imapQuote(name))
	if err != nil {
		return 0, fmt.Errorf("select %q: %w", name, err)
	}
	for _, r := range resps {
		if m := existsRe.FindStringSubmatch(r.text); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n, nil
		}
	}
	return 0, nil
}

type emailSummary struct {
	UID     int    `json:"uid"`
	Mailbox string `json:"mailbox"`
	Date    string `json:"date,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Subject string `json:"subject,omitempty"`
	Size    int    `json:"size,omitempty"`
}

// fetchSummaries fetches header summaries for a message set. The set is a
// sequence-number range like "1:20", or a UID set when byUID is true.
func (c *imapClient) fetchSummaries(set, mailbox string, byUID bool) ([]emailSummary, error) {
	verb := "FETCH"
	if byUID {
		verb = "UID FETCH"
	}
	resps, err := c.cmd("%s %s (UID RFC822.SIZE INTERNALDATE BODY.PEEK[HEADER.FIELDS (FROM TO SUBJECT DATE)])", verb, set)
	if err != nil {
		return nil, err
	}
	var sums []emailSummary
	for _, r := range resps {
		if !fetchRe.MatchString(r.text) {
			continue
		}
		s := emailSummary{Mailbox: mailbox}
		if m := uidRe.FindStringSubmatch(r.text); m != nil {
			s.UID, _ = strconv.Atoi(m[1])
		}
		if m := sizeRe.FindStringSubmatch(r.text); m != nil {
			s.Size, _ = strconv.Atoi(m[1])
		}
		if m := internalDateRe.FindStringSubmatch(r.text); m != nil {
			s.Date = m[1]
		}
		if len(r.literals) > 0 {
			hdr := parseHeaderBlock(r.literals[0])
			s.From = decodeHeader(hdr.Get("From"))
			s.To = decodeHeader(hdr.Get("To"))
			s.Subject = decodeHeader(hdr.Get("Subject"))
			if d := hdr.Get("Date"); d != "" {
				s.Date = d
			}
		}
		sums = append(sums, s)
	}
	return sums, nil
}

// uidSearch runs UID SEARCH and returns matching UIDs in ascending order.
func (c *imapClient) uidSearch(criteria string) ([]int, error) {
	resps, err := c.cmd("UID SEARCH %s", criteria)
	if err != nil {
		return nil, err
	}
	var uids []int
	for _, r := range resps {
		rest, ok := strings.CutPrefix(r.text, "* SEARCH")
		if !ok {
			continue
		}
		for f := range strings.FieldsSeq(rest) {
			if n, err := strconv.Atoi(f); err == nil {
				uids = append(uids, n)
			}
		}
	}
	return uids, nil
}

// fetchRaw returns the full RFC822 source of one message by UID.
func (c *imapClient) fetchRaw(uid int) (string, error) {
	resps, err := c.cmd("UID FETCH %d (BODY.PEEK[])", uid)
	if err != nil {
		return "", err
	}
	best := ""
	for _, r := range resps {
		if !fetchRe.MatchString(r.text) {
			continue
		}
		for _, lit := range r.literals {
			if len(lit) > len(best) {
				best = lit
			}
		}
	}
	if best == "" {
		return "", fmt.Errorf("message with uid %d not found", uid)
	}
	return best, nil
}
