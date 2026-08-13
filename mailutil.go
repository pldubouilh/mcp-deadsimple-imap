// RFC822/MIME parsing helpers: header decoding, body extraction, and a crude
// HTML-to-text fallback. Stdlib only, so charset support beyond UTF-8 is a
// best-effort Latin-1/Windows-1252 conversion.
package main

import (
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"strings"
)

const (
	maxBodyChars = 100_000
	maxPartBytes = 4 << 20
)

// parseHeaderBlock parses a bare header block (as returned by IMAP
// HEADER.FIELDS) into a mail.Header.
func parseHeaderBlock(block string) mail.Header {
	msg, err := mail.ReadMessage(strings.NewReader(block + "\r\n\r\n"))
	if err != nil {
		return mail.Header{}
	}
	return msg.Header
}

var wordDecoder = mime.WordDecoder{
	CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
		b, err := io.ReadAll(input)
		if err != nil {
			return nil, err
		}
		return strings.NewReader(convertCharset(b, charset)), nil
	},
}

// decodeHeader decodes RFC 2047 encoded words in a header value.
func decodeHeader(s string) string {
	dec, err := wordDecoder.DecodeHeader(s)
	if err != nil {
		return s
	}
	return dec
}

// formatMessage renders a raw RFC822 message as readable text: key headers,
// attachment list, and the decoded text body.
func formatMessage(raw string) string {
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		return "unparseable message; raw source follows\n\n" + truncate(raw, maxBodyChars)
	}
	hdr := msg.Header

	var out strings.Builder
	for _, h := range []string{"From", "To", "Cc", "Date", "Subject"} {
		if v := hdr.Get(h); v != "" {
			fmt.Fprintf(&out, "%s: %s\n", h, decodeHeader(v))
		}
	}

	var acc bodyAcc
	walkPart(hdr.Get("Content-Type"), hdr.Get("Content-Transfer-Encoding"), hdr.Get("Content-Disposition"), msg.Body, &acc, 0)

	if len(acc.attachments) > 0 {
		fmt.Fprintf(&out, "Attachments: %s\n", strings.Join(acc.attachments, "; "))
	}

	body := strings.TrimSpace(strings.Join(acc.plain, "\n\n"))
	if body == "" {
		body = strings.TrimSpace(htmlToText(strings.Join(acc.html, "\n\n")))
	}
	if body == "" {
		body = "(no text body)"
	}
	out.WriteString("\n")
	out.WriteString(truncate(body, maxBodyChars))
	out.WriteString("\n")
	return out.String()
}

type bodyAcc struct {
	plain       []string
	html        []string
	attachments []string
}

// walkPart recursively walks a MIME part, accumulating text bodies and
// attachment descriptions.
func walkPart(ctHeader, cteHeader, dispHeader string, r io.Reader, acc *bodyAcc, depth int) {
	if depth > 8 {
		return
	}
	ct, params, err := mime.ParseMediaType(ctHeader)
	if err != nil || ct == "" {
		ct, params = "text/plain", map[string]string{}
	}

	if strings.HasPrefix(ct, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return
		}
		mr := multipart.NewReader(r, boundary)
		for {
			part, err := mr.NextPart()
			if err != nil {
				return
			}
			walkPart(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"),
				part.Header.Get("Content-Disposition"), part, acc, depth+1)
		}
	}

	disp, dispParams, _ := mime.ParseMediaType(dispHeader)
	filename := dispParams["filename"]
	if filename == "" {
		filename = params["name"]
	}

	data, err := io.ReadAll(io.LimitReader(decodeCTE(r, cteHeader), maxPartBytes))
	if err != nil {
		return
	}

	isAttachment := disp == "attachment" || filename != ""
	switch {
	case !isAttachment && ct == "text/plain":
		acc.plain = append(acc.plain, convertCharset(data, params["charset"]))
	case !isAttachment && ct == "text/html":
		acc.html = append(acc.html, convertCharset(data, params["charset"]))
	default:
		if filename == "" {
			filename = "(unnamed)"
		}
		acc.attachments = append(acc.attachments, fmt.Sprintf("%s (%s, %d bytes)", decodeHeader(filename), ct, len(data)))
	}
}

// decodeCTE wraps r with a Content-Transfer-Encoding decoder.
func decodeCTE(r io.Reader, cte string) io.Reader {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, newSpaceStripper(r))
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	default:
		return r
	}
}

// spaceStripper removes ASCII whitespace so wrapped base64 decodes cleanly.
type spaceStripper struct{ r io.Reader }

func newSpaceStripper(r io.Reader) io.Reader { return &spaceStripper{r} }

func (s *spaceStripper) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	kept := 0
	for _, b := range p[:n] {
		if b == '\r' || b == '\n' || b == ' ' || b == '\t' {
			continue
		}
		p[kept] = b
		kept++
	}
	if kept == 0 && err == nil && n > 0 {
		return s.Read(p)
	}
	return kept, err
}

// windows1252High maps the 0x80-0x9F range where Windows-1252 differs from
// Latin-1.
var windows1252High = map[byte]rune{
	0x80: '€', 0x82: '‚', 0x83: 'ƒ', 0x84: '„', 0x85: '…', 0x86: '†',
	0x87: '‡', 0x88: 'ˆ', 0x89: '‰', 0x8A: 'Š', 0x8B: '‹', 0x8C: 'Œ',
	0x8E: 'Ž', 0x91: '‘', 0x92: '’', 0x93: '“', 0x94: '”',
	0x95: '•', 0x96: '–', 0x97: '—', 0x98: '˜', 0x99: '™', 0x9A: 'š',
	0x9B: '›', 0x9C: 'œ', 0x9E: 'ž', 0x9F: 'Ÿ',
}

// convertCharset converts bytes to a UTF-8 string. UTF-8 and ASCII pass
// through; ISO-8859-1/15 and Windows-125x get a Latin-1-style conversion;
// anything else passes through as-is.
func convertCharset(b []byte, charset string) string {
	cs := strings.ToLower(strings.TrimSpace(charset))
	switch {
	case cs == "" || cs == "utf-8" || cs == "us-ascii" || cs == "ascii":
		return string(b)
	case strings.HasPrefix(cs, "iso-8859-") || strings.HasPrefix(cs, "windows-125") || cs == "latin1":
		rs := make([]rune, len(b))
		for i, c := range b {
			if r, ok := windows1252High[c]; ok {
				rs[i] = r
			} else {
				rs[i] = rune(c)
			}
		}
		return string(rs)
	default:
		return string(b)
	}
}

var (
	htmlDropRe  = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>`)
	htmlBreakRe = regexp.MustCompile(`(?i)<(br|/p|/div|/tr|/li|/h[1-6]|/table)[^>]*>`)
	htmlTagRe   = regexp.MustCompile(`(?s)<[^>]*>`)
	blankRunRe  = regexp.MustCompile(`\n{3,}`)
)

// htmlToText is a crude HTML-to-plaintext conversion, used only when a
// message has no text/plain part.
func htmlToText(s string) string {
	s = htmlDropRe.ReplaceAllString(s, "")
	s = htmlBreakRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	var lines []string
	for l := range strings.SplitSeq(s, "\n") {
		lines = append(lines, strings.TrimSpace(l))
	}
	s = strings.Join(lines, "\n")
	return blankRunRe.ReplaceAllString(s, "\n\n")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n... [truncated]"
}
