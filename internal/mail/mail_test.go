package mail

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	netmail "net/mail"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/barancezayirli/dsforms/internal/store"
)

func TestMockMailerRecordsCalls(t *testing.T) {
	t.Parallel()
	m := NewMockMailer()
	form := store.Form{ID: "f1", Name: "Contact", EmailTo: "me@example.com"}
	sub := store.Submission{ID: "s1", FormID: "f1", Data: map[string]string{"name": "Alice"}}
	err := m.SendNotification(form, sub)
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	if m.CallCount() != 1 {
		t.Errorf("CallCount = %d, want 1", m.CallCount())
	}
}

func TestMockMailerWait(t *testing.T) {
	t.Parallel()
	m := NewMockMailer()
	form := store.Form{ID: "f1", Name: "Contact", EmailTo: "me@example.com"}
	sub := store.Submission{ID: "s1", FormID: "f1"}
	go func() {
		m.SendNotification(form, sub)
	}()
	if !m.Wait(time.Second) {
		t.Fatal("Wait timed out")
	}
}

func TestMockMailerSendMail(t *testing.T) {
	t.Parallel()
	m := NewMockMailer()
	if err := m.SendMail("to@x.com", "Subj", "Body"); err != nil {
		t.Fatalf("SendMail error = %v", err)
	}
	if !m.Wait(time.Second) {
		t.Fatal("expected SendMail call to be signaled")
	}
	if got := m.SendMailCount(); got != 1 {
		t.Errorf("SendMailCount = %d, want 1", got)
	}
	if m.SentMails[0].To != "to@x.com" || m.SentMails[0].Subject != "Subj" {
		t.Errorf("recorded mail = %+v, want To/Subject set", m.SentMails[0])
	}
}

func TestStripHeaderChars(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"normal subject":            "normal subject",
		"inject\r\nBcc: evil@x.com": "injectBcc: evil@x.com",
		"line\nbreak":               "linebreak",
		"carriage\rreturn":          "carriagereturn",
		"":                          "",
	}
	for in, want := range cases {
		if got := stripHeaderChars(in); got != want {
			t.Errorf("stripHeaderChars(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestBuildMailHasParseableDate pins a Date header on confirmation and broadcast
// mail. Without one the relay stamps its own, and receivers that see none at all
// treat the message as more spam-like.
func TestBuildMailHasParseableDate(t *testing.T) {
	t.Parallel()
	m := &Mailer{From: "DSForms <noreply@example.com>"}
	sent := time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC)
	msg := m.buildMail("to@example.com", "Confirm your signup", "Click here", sent)

	hdr, err := netmail.ReadMessage(strings.NewReader(strings.ReplaceAll(msg, "\r\n", "\n")))
	if err != nil {
		t.Fatalf("message does not parse: %v\nmessage:\n%s", err, msg)
	}
	got, err := hdr.Header.Date()
	if err != nil {
		t.Fatalf("Date header does not parse: %v (raw %q)", err, hdr.Header.Get("Date"))
	}
	if !got.Equal(sent) {
		t.Errorf("Date = %v, want %v", got, sent)
	}
}

// TestBuildMailDateNotInjectable keeps the Date header out of reach of caller
// input, alongside the To/Subject stripping.
func TestBuildMailDateNotInjectable(t *testing.T) {
	t.Parallel()
	m := &Mailer{From: "DSForms <noreply@example.com>"}
	msg := m.buildMail("to@example.com", "Hi\r\nDate: bogus", "body", time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC))
	// Count header lines, not substrings: the injected text survives flattened
	// into the Subject line, which is exactly the point — it is no longer a header.
	var dateHeaders int
	for _, line := range strings.Split(msg, "\r\n") {
		if strings.HasPrefix(line, "Date:") {
			dateHeaders++
		}
	}
	if dateHeaders != 1 {
		t.Errorf("want exactly one Date header line, got %d\nmessage:\n%s", dateHeaders, msg)
	}
	if !strings.Contains(msg, "Subject: HiDate: bogus\r\n") {
		t.Errorf("injected CRLF should be stripped into the Subject line\nmessage:\n%s", msg)
	}
}

func parseNotification(t *testing.T, msg []byte) (netmail.Header, string, string) {
	t.Helper()
	m, err := netmail.ReadMessage(bytes.NewReader(msg))
	if err != nil {
		t.Fatalf("notification does not parse: %v\nmessage:\n%s", err, msg)
	}
	if !strings.HasPrefix(m.Header.Get("Content-Type"), "multipart/alternative") {
		t.Fatalf("want multipart/alternative, got %q", m.Header.Get("Content-Type"))
	}
	// Extract the boundary properly — the header may quote it.
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(m.Body, params["boundary"])
	var text, html string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		switch strings.HasPrefix(part.Header.Get("Content-Type"), "text/html") {
		case true:
			html = string(b)
		default:
			text = string(b)
		}
	}
	return m.Header, text, html
}

func TestBuildMessage(t *testing.T) {
	t.Parallel()
	m := &Mailer{
		From:    "DSForms <noreply@example.com>",
		BaseURL: "https://forms.example.com",
	}
	form := store.Form{ID: "f1", Name: "Contact", EmailTo: "me@example.com"}
	sub := store.Submission{
		ID:        "s1",
		FormID:    "f1",
		Data:      map[string]string{"name": "Alice", "email": "alice@example.com"},
		IP:        "1.2.3.4",
		CreatedAt: time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC),
	}
	hdr, text, html := parseNotification(t, m.buildMessage(form, sub))

	if got := hdr.Get("Subject"); got != "[DSForms] New submission: Contact" {
		t.Errorf("Subject = %q", got)
	}
	if got := hdr.Get("To"); got != "me@example.com" {
		t.Errorf("To = %q", got)
	}
	if got := hdr.Get("From"); got != "DSForms <noreply@example.com>" {
		t.Errorf("From = %q", got)
	}
	for _, want := range []string{defaultHeader, defaultMessage, "Form:      Contact", "IP:        1.2.3.4",
		"https://forms.example.com/admin/forms/f1", "email: alice@example.com"} {
		if !strings.Contains(text, want) {
			t.Errorf("text part missing %q:\n%s", want, text)
		}
	}
	for _, want := range []string{"<table", "<td>Alice</td>", "View all submissions", "https://forms.example.com/admin/forms/f1"} {
		if !strings.Contains(html, want) {
			t.Errorf("html part missing %q:\n%s", want, html)
		}
	}
	if strings.Index(text, "email:") < 0 || strings.Index(text, "name:") < 0 {
		t.Error("fields missing from text part")
	}
	if strings.Index(text, "email:") > strings.Index(text, "name:") {
		t.Error("fields are not sorted")
	}
}

func TestBuildMessageCustomAndEscaping(t *testing.T) {
	t.Parallel()
	m := &Mailer{From: "DSForms <noreply@example.com>", BaseURL: "https://forms.example.com"}
	form := store.Form{
		ID: "f1", Name: "Contact", EmailTo: "me@example.com",
		NotificationHeader:        "Hello\r\nsecond line",
		NotificationMessage:       "Please review",
		NotificationIgnoredFields: []string{"email", "message"},
	}
	sub := store.Submission{
		ID: "s1", Data: map[string]string{
			"name":    "<script>alert(1)</script>",
			"email":   "secret@example.com",
			"message": "not included",
		},
		CreatedAt: time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC),
	}
	_, text, html := parseNotification(t, m.buildMessage(form, sub))
	if !strings.Contains(html, "&lt;script&gt;") || strings.Contains(html, "<script>") {
		t.Errorf("submitted value not escaped in html:\n%s", html)
	}
	if !strings.Contains(html, "second line<br>") {
		t.Errorf("operator header newlines not rendered:\n%s", html)
	}
	if !strings.Contains(html, "Hello") || !strings.Contains(html, "Please review") {
		t.Errorf("custom text missing from html:\n%s", html)
	}
	if strings.Contains(text, "secret@example.com") || strings.Contains(text, "not included") {
		t.Errorf("unselected field leaked into text:\n%s", text)
	}
	if !strings.Contains(text, "name: <script>alert(1)</script>") {
		t.Errorf("selected field missing from text:\n%s", text)
	}
}

func TestBuildMessageNoFields(t *testing.T) {
	t.Parallel()
	m := &Mailer{From: "DSForms <noreply@example.com>"}
	form := store.Form{ID: "f1", Name: "Contact", EmailTo: "me@example.com",
		NotificationIgnoredFields: []string{"name"}}
	sub := store.Submission{ID: "s1", Data: map[string]string{"name": "Alice"}}
	_, text, html := parseNotification(t, m.buildMessage(form, sub))
	if strings.Contains(text, "Alice") || strings.Contains(html, "Alice") {
		t.Errorf("a field was included when none were selected:\ntext=%s\nhtml=%s", text, html)
	}
}

func TestBuildMessageStripsInjectedHeaders(t *testing.T) {
	t.Parallel()
	m := &Mailer{From: "DSForms <noreply@example.com>"}
	form := store.Form{ID: "f1", Name: "Contact\r\nBcc: evil@example.com", EmailTo: "me@example.com"}
	sub := store.Submission{ID: "s1"}
	hdr, _, _ := parseNotification(t, m.buildMessage(form, sub))
	if got := hdr.Get("Bcc"); got != "" {
		t.Errorf("Bcc header was injected: %q", got)
	}
	if !strings.Contains(hdr.Get("Subject"), "ContactBcc: evil@example.com") {
		t.Errorf("injection not flattened into subject: %q", hdr.Get("Subject"))
	}
}

func TestEnvelopeSender(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, from, user, want string
		wantErr                bool
	}{
		{"display name", "DSForms <noreply@example.com>", "smtp-user", "noreply@example.com", false},
		{"bare address", "noreply@example.com", "", "noreply@example.com", false},
		{"user fallback", "", "someone@example.com", "someone@example.com", false},
		{"invalid", "not an address", "user", "", true},
	}
	for _, tt := range cases {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := envelopeSender(deliveryConfig{from: tt.from, user: tt.user})
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %t", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHostPort(t *testing.T) {
	t.Parallel()
	cases := []struct {
		host string
		port int
		want string
	}{
		{"smtp.example.com", 587, "smtp.example.com:587"},
		{"smtp.example.com:587", 25, "smtp.example.com:587"},
		{"::1", 465, "[::1]:465"},
	}
	for _, tt := range cases {
		if got := hostPort(tt.host, tt.port); got != tt.want {
			t.Errorf("hostPort(%q, %d) = %q, want %q", tt.host, tt.port, got, tt.want)
		}
	}
}

// TestSendWorksAgainstPlainRelay characterises the transport against a local
// unauthenticated server — the Mailpit development case — including a custom
// EHLO name and the envelope sender.
func TestSendWorksAgainstPlainRelay(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	var ehlo, envelopeFrom, envelopeTo string
	var body []byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		fmt.Fprint(conn, "220 test ESMTP\r\n")
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "EHLO "):
				ehlo = strings.TrimPrefix(line, "EHLO ")
				fmt.Fprint(conn, "250-test\r\n250 OK\r\n")
			case strings.HasPrefix(line, "MAIL FROM:"):
				envelopeFrom = line
				fmt.Fprint(conn, "250 OK\r\n")
			case strings.HasPrefix(line, "RCPT TO:"):
				envelopeTo = line
				fmt.Fprint(conn, "250 OK\r\n")
			case line == "DATA":
				fmt.Fprint(conn, "354 End data with <CR><LF>.<CR><LF>\r\n")
				for {
					l, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" || l == ".\n" {
						break
					}
					body = append(body, l...)
				}
				fmt.Fprint(conn, "250 OK\r\n")
			case line == "QUIT":
				fmt.Fprint(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprint(conn, "250 OK\r\n")
			}
		}
	}()

	m := &Mailer{Host: host, Port: port, From: "DSForms <noreply@example.com>", TLSMode: "none"}
	if err := m.send("to@example.com", []byte("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
	<-done
	if ehlo == "localhost" {
		t.Errorf("EHLO still hardcoded to localhost")
	}
	if !strings.Contains(envelopeFrom, "noreply@example.com") {
		t.Errorf("wrong envelope sender %q", envelopeFrom)
	}
	if !strings.Contains(envelopeTo, "to@example.com") {
		t.Errorf("wrong envelope recipient %q", envelopeTo)
	}
	if !strings.Contains(string(body), "body") {
		t.Errorf("body not delivered: %q", body)
	}
}
