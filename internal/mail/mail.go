package mail

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"html/template"
	"mime/multipart"
	"net"
	netmail "net/mail"
	"net/smtp"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/barancezayirli/dsforms/internal/store"
)

const (
	// dialTimeout bounds a dead or blackholed relay. smtp.SendMail has no
	// timeout at all, so one bad relay could wedge a request goroutine or, on
	// the broadcaster's synchronous path, the whole worker.
	dialTimeout = 15 * time.Second

	defaultHeader  = "A new response arrived for this form."
	defaultMessage = "Review the submission in your dsforms admin panel."
)

// SettingsReader is the subset of the instance settings store the mailer reads
// before every send, so an admin save takes effect without a restart. Declared
// by this consumer; main.go pins *store.Store to it.
type SettingsReader interface {
	GetSettings() (map[string]string, error)
}

// Mailer sends email over SMTP. It implements every consumer interface main.go
// wires it into — see the var _ block there, which is the list that stays
// correct. The exported fields are the environment defaults; Settings, when
// set, supplies per-instance overrides from the admin UI.
type Mailer struct {
	Host    string
	Port    int
	User    string
	Pass    string
	From    string
	BaseURL string

	// TLSMode is auto|none|starttls|implicit. auto picks implicit on 465 and
	// STARTTLS otherwise, matching how the common ports actually behave.
	TLSMode string
	// InsecureTLS skips certificate verification, for internal relays with
	// self-signed certificates. Opt-in only.
	InsecureTLS bool

	Settings SettingsReader
}

// deliveryConfig is the effective SMTP config for one send: DB settings win
// when their row is present, environment values fill the rest.
type deliveryConfig struct {
	host        string
	port        int
	user        string
	pass        string
	from        string
	tlsMode     string
	insecureTLS bool
}

func (m *Mailer) effectiveConfig() deliveryConfig {
	c := deliveryConfig{
		host: m.Host, port: m.Port, user: m.User, pass: m.Pass,
		from: m.From, tlsMode: m.TLSMode, insecureTLS: m.InsecureTLS,
	}
	if c.tlsMode == "" {
		c.tlsMode = "auto"
	}

	if m.Settings == nil {
		return c
	}
	settings, err := m.Settings.GetSettings()
	if err != nil {
		// A failed settings read must not discard mail. Fall back to the
		// environment and say so — the operator can find it in the log.
		fmt.Fprintf(os.Stderr, "mail: read settings: %v\n", err)
		return c
	}
	for _, s := range []struct {
		key  string
		set  func(string)
		flag bool
	}{
		{"smtp_host", func(v string) { c.host = v }, false},
		{"smtp_user", func(v string) { c.user = v }, false},
		{"smtp_pass", func(v string) { c.pass = v }, false},
		{"smtp_from", func(v string) { c.from = v }, false},
		{"smtp_tls", func(v string) { c.tlsMode = v }, false},
	} {
		if v, ok := settings[s.key]; ok {
			s.set(v)
		}
	}
	if v, ok := settings["smtp_insecure_tls"]; ok {
		c.insecureTLS = strings.EqualFold(v, "true") || v == "1"
	}
	if v, ok := settings["smtp_port"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 && n <= 65535 {
			c.port = n
		} else {
			fmt.Fprintf(os.Stderr, "mail: invalid SMTP port setting %q, keeping %d\n", v, c.port)
		}
	}
	if c.tlsMode == "" {
		c.tlsMode = "auto"
	}
	return c
}

// hostPort accepts both "smtp.example.com" and the commonly configured
// "smtp.example.com:587", and never produces the broken "host:port:port" that
// net.JoinHostPort on the raw value used to.
func hostPort(host string, port int) string {
	if h, p, err := net.SplitHostPort(host); err == nil {
		if n, convErr := strconv.Atoi(p); convErr == nil {
			port = n
		}
		host = h
	}
	return net.JoinHostPort(strings.TrimSpace(host), strconv.Itoa(port))
}

// loginAuth implements the LOGIN mechanism for relays that do not advertise
// PLAIN. Go's smtp.Client still refuses to send credentials over an
// unencrypted connection, so this only ever runs after TLS is established.
type loginAuth struct{ user, pass string }

func (a *loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", []byte(a.user), nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch s := strings.ToLower(string(fromServer)); {
	case strings.Contains(s, "username"):
		return []byte(a.user), nil
	case strings.Contains(s, "password"):
		return []byte(a.pass), nil
	default:
		return nil, fmt.Errorf("unexpected SMTP LOGIN challenge %q", fromServer)
	}
}

// envelopeSender takes the address part of a display-name From header. Using
// the whole "DSForms <noreply@…>" string — or SMTP_USER, which is often not an
// address at all — as MAIL FROM breaks SPF/DMARC alignment and gets rejected by
// strict relays.
func envelopeSender(c deliveryConfig) (string, error) {
	if c.from != "" {
		if addr, err := netmail.ParseAddress(stripHeaderChars(c.from)); err == nil {
			return addr.Address, nil
		}
	}
	if strings.Contains(c.user, "@") {
		return c.user, nil
	}
	return "", fmt.Errorf("SMTP_FROM is not a valid address and SMTP_USER is not an address either")
}

// Configured reports whether a host and a From address are available from
// either the environment or the instance settings. Callers use it to decide
// whether to wire optional mail features (waitlist confirmation, digest).
func (m *Mailer) Configured() bool {
	c := m.effectiveConfig()
	return strings.TrimSpace(c.host) != "" && strings.TrimSpace(c.from) != ""
}

// send delivers a fully built message. Both public send methods converge here
// so the transport is fixed in one place, never in one path only.
func (m *Mailer) send(to string, msg []byte) error {
	c := m.effectiveConfig()
	if strings.TrimSpace(c.host) == "" {
		return fmt.Errorf("SMTP host is not configured")
	}
	fromAddr, err := envelopeSender(c)
	if err != nil {
		return fmt.Errorf("smtp sender: %w", err)
	}

	addr := hostPort(c.host, c.port)
	mode := c.tlsMode
	if mode == "auto" {
		if strings.HasSuffix(addr, ":465") {
			mode = "implicit"
		} else {
			mode = "starttls"
		}
	}

	tlsConfig := &tls.Config{
		ServerName:         c.host,
		InsecureSkipVerify: c.insecureTLS, // #nosec G402 — explicit operator opt-in
		MinVersion:         tls.VersionTLS12,
	}

	var conn net.Conn
	dialer := &net.Dialer{Timeout: dialTimeout}
	switch mode {
	case "implicit":
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsConfig)
	case "starttls", "none":
		conn, err = dialer.Dial("tcp", addr)
	default:
		return fmt.Errorf("invalid SMTP_TLS mode %q (want auto, none, starttls or implicit)", mode)
	}
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", addr, err)
	}
	defer conn.Close()

	client, err := smtp.NewClient(conn, c.host)
	if err != nil {
		return fmt.Errorf("smtp client: %w", err)
	}
	defer client.Close()

	localName, err := os.Hostname()
	if err != nil || localName == "" {
		localName = "localhost"
	}
	if err := client.Hello(localName); err != nil {
		return fmt.Errorf("smtp hello: %w", err)
	}

	secure := mode == "implicit"
	if mode == "starttls" {
		ok, _ := client.Extension("STARTTLS")
		if ok {
			if err := client.StartTLS(tlsConfig); err != nil {
				return fmt.Errorf("smtp starttls: %w", err)
			}
			secure = true
		} else if c.user != "" && c.pass != "" {
			// Credentials over plaintext would be exposed, and Go's Auth
			// would refuse anyway — say why in the operator's log.
			return fmt.Errorf("SMTP server does not advertise STARTTLS but credentials are configured")
		} else {
			fmt.Fprintf(os.Stderr, "mail: SMTP server does not advertise STARTTLS; sending unencrypted to %s\n", addr)
		}
	}

	if c.user != "" && c.pass != "" {
		if !secure {
			return fmt.Errorf("refusing to send SMTP credentials over an unencrypted connection")
		}
		ok, mechanisms := client.Extension("AUTH")
		if !ok {
			return fmt.Errorf("SMTP server does not support AUTH")
		}
		var auth smtp.Auth = &loginAuth{user: c.user, pass: c.pass}
		if strings.Contains(mechanisms, "PLAIN") {
			auth = smtp.PlainAuth("", c.user, c.pass, c.host)
		}
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}

	if err := client.Mail(fromAddr); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := client.Rcpt(stripHeaderChars(to)); err != nil {
		return fmt.Errorf("smtp RCPT TO: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		w.Close()
		return fmt.Errorf("smtp body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp body close: %w", err)
	}
	return client.Quit()
}

// SendNotification sends an email notification for a new submission.
func (m *Mailer) SendNotification(form store.Form, sub store.Submission) error {
	msg := m.buildMessage(form, sub)
	if err := m.send(form.EmailTo, msg); err != nil {
		return fmt.Errorf("send notification: %w", err)
	}
	return nil
}

// SendMail sends a plain-text email to a single recipient. Used for waitlist
// confirmation and broadcast emails (sends to the subscriber, not the admin).
func (m *Mailer) SendMail(to, subject, body string) error {
	to = stripHeaderChars(to)
	subject = stripHeaderChars(subject)
	msg := m.buildMail(to, subject, body, time.Now())
	if err := m.send(to, []byte(msg)); err != nil {
		return fmt.Errorf("send mail: %w", err)
	}
	return nil
}

// stripHeaderChars removes CR and LF to prevent SMTP header injection when a
// value is interpolated into an email header.
func stripHeaderChars(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "")
}

// buildMail assembles a plain-text message. Callers pass to/subject unsanitized;
// stripHeaderChars runs here so no call path can skip it.
func (m *Mailer) buildMail(to, subject, body string, sent time.Time) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("From: %s\r\n", stripHeaderChars(m.From)))
	b.WriteString(fmt.Sprintf("To: %s\r\n", stripHeaderChars(to)))
	b.WriteString(fmt.Sprintf("Subject: %s\r\n", stripHeaderChars(subject)))
	b.WriteString(fmt.Sprintf("Date: %s\r\n", sent.Format(time.RFC1123Z)))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(body)
	return b.String()
}

// notificationField is one submitted field in the notification table.
type notificationField struct {
	Name  string
	Value string
}

type notificationData struct {
	Header    string
	Message   string
	Fields    []notificationField
	FormName  string
	Submitted string
	IP        string
	ViewURL   string
}

// lines splits operator-entered text for the HTML part. Each line is escaped
// by html/template when rendered, so newlines become <br> without ever
// treating the operator's text as markup.
var templateFuncs = template.FuncMap{
	"lines": func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	},
}

var notificationHTML = template.Must(template.New("html").Funcs(templateFuncs).Parse(`<!doctype html>
<html><body>
<div>{{range lines .Header}}{{.}}<br>{{end}}</div>
<p>{{range lines .Message}}{{.}}<br>{{end}}</p>
<table border="1" cellpadding="4" cellspacing="0">
{{range .Fields}}<tr><th align="left">{{.Name}}</th><td>{{.Value}}</td></tr>
{{end}}</table>
<p>Form: {{.FormName}}<br>Submitted: {{.Submitted}}<br>IP: {{.IP}}</p>
<p><a href="{{.ViewURL}}">View all submissions</a></p>
</body></html>`))

// selectedFields applies the form's ignore list: every submitted field is
// included except the ones the operator switched off. Byte-exact names, like
// spam_ignored_fields — case folding here would let a submitter choose which
// fields the admin gets to see. Sorting gives a deterministic table (Go
// randomises map order).
func selectedFields(form store.Form, data map[string]string) []notificationField {
	ignored := make(map[string]bool, len(form.NotificationIgnoredFields))
	for _, name := range form.NotificationIgnoredFields {
		ignored[name] = true
	}
	keys := make([]string, 0, len(data))
	for key := range data {
		if !ignored[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	fields := make([]notificationField, 0, len(keys))
	for _, key := range keys {
		fields = append(fields, notificationField{Name: key, Value: data[key]})
	}
	return fields
}

// buildMessage assembles a multipart/alternative notification: an HTML part
// with a table and a button, and a plain-text fallback. Operator text and
// submitted values are escaped by html/template — no template.HTML, so a
// submitter cannot inject markup into the admin's inbox.
func (m *Mailer) buildMessage(form store.Form, sub store.Submission) []byte {
	header := form.NotificationHeader
	if strings.TrimSpace(header) == "" {
		header = defaultHeader
	}
	message := form.NotificationMessage
	if strings.TrimSpace(message) == "" {
		message = defaultMessage
	}
	stamp := sub.CreatedAt.Format(time.RFC1123Z)
	data := notificationData{
		Header:    header,
		Message:   message,
		Fields:    selectedFields(form, sub.Data),
		FormName:  form.Name,
		Submitted: stamp,
		IP:        sub.IP,
		ViewURL:   strings.TrimRight(m.BaseURL, "/") + "/admin/forms/" + form.ID,
	}

	var htmlBody bytes.Buffer
	if err := notificationHTML.Execute(&htmlBody, data); err != nil {
		// The template is a fixed constant; failure here is a programmer error.
		fmt.Fprintf(os.Stderr, "mail: render notification html: %v\n", err)
	}

	var textBody strings.Builder
	textBody.WriteString(header)
	textBody.WriteString("\r\n")
	textBody.WriteString(message)
	textBody.WriteString("\r\n\r\n")
	textBody.WriteString(fmt.Sprintf("Form:      %s\r\n", form.Name))
	textBody.WriteString(fmt.Sprintf("Submitted: %s\r\n", stamp))
	textBody.WriteString(fmt.Sprintf("IP:        %s\r\n", sub.IP))
	textBody.WriteString("\r\n--- Fields ---\r\n")
	for _, f := range data.Fields {
		textBody.WriteString(fmt.Sprintf("%s: %s\r\n", f.Name, f.Value))
	}
	textBody.WriteString("\r\n---\r\n")
	textBody.WriteString(fmt.Sprintf("View all submissions: %s\r\n", data.ViewURL))

	boundary := "dsforms-" + sub.ID
	if boundary == "dsforms-" {
		boundary = "dsforms-notification"
	}
	var buf bytes.Buffer
	mp := multipart.NewWriter(&buf)
	mp.SetBoundary(boundary)
	buf.WriteString(fmt.Sprintf("From: %s\r\n", stripHeaderChars(m.From)))
	buf.WriteString(fmt.Sprintf("To: %s\r\n", stripHeaderChars(form.EmailTo)))
	buf.WriteString(fmt.Sprintf("Subject: [DSForms] New submission: %s\r\n", stripHeaderChars(form.Name)))
	buf.WriteString(fmt.Sprintf("Date: %s\r\n", stamp))
	buf.WriteString("MIME-Version: 1.0\r\n")
	buf.WriteString(fmt.Sprintf("Content-Type: multipart/alternative; boundary=%q\r\n", boundary))
	buf.WriteString("\r\n")
	w, _ := mp.CreatePart(map[string][]string{"Content-Type": {"text/plain; charset=utf-8"}})
	w.Write([]byte(textBody.String()))
	w, _ = mp.CreatePart(map[string][]string{"Content-Type": {"text/html; charset=utf-8"}})
	w.Write(htmlBody.Bytes())
	mp.Close()
	return buf.Bytes()
}

// MockCall records a single call to SendNotification.
type MockCall struct {
	Form store.Form
	Sub  store.Submission
}

// SentMail records a single SendMail call.
type SentMail struct {
	To      string
	Subject string
	Body    string
}

// MockMailer records calls for testing. Use NewMockMailer() or
// NewFailingMockMailer() to create.
type MockMailer struct {
	mu        sync.Mutex
	Calls     []MockCall
	SentMails []SentMail
	sendErr   error
	ch        chan struct{}
}

// NewMockMailer creates a MockMailer with a signaling channel.
func NewMockMailer() *MockMailer {
	return &MockMailer{ch: make(chan struct{}, 10)}
}

// NewFailingMockMailer creates a MockMailer whose sends all return err.
func NewFailingMockMailer(err error) *MockMailer {
	return &MockMailer{ch: make(chan struct{}, 10), sendErr: err}
}

// SendNotification records the call and signals waiters.
func (m *MockMailer) SendNotification(form store.Form, sub store.Submission) error {
	m.mu.Lock()
	m.Calls = append(m.Calls, MockCall{Form: form, Sub: sub})
	err := m.sendErr
	m.mu.Unlock()
	m.ch <- struct{}{}
	return err
}

// CallCount returns the number of times SendNotification was called.
func (m *MockMailer) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.Calls)
}

// SendMail records the call and signals waiters, honouring sendErr.
func (m *MockMailer) SendMail(to, subject, body string) error {
	m.mu.Lock()
	m.SentMails = append(m.SentMails, SentMail{To: to, Subject: subject, Body: body})
	err := m.sendErr
	m.mu.Unlock()
	m.ch <- struct{}{}
	return err
}

// SendMailCount returns the number of SendMail calls recorded.
func (m *MockMailer) SendMailCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.SentMails)
}

// Wait blocks until at least one call is recorded, or timeout elapses.
func (m *MockMailer) Wait(timeout time.Duration) bool {
	select {
	case <-m.ch:
		return true
	case <-time.After(timeout):
		return false
	}
}
