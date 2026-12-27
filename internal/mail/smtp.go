// Package mail is the service mail of Odin: it reads mail requests from the queue, renders their templates and
// sends them over SMTP.
package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/ids"
)

// The ways a connection is protected.
const (
	StartTLS = "starttls"
	TLS      = "tls"
	None     = "none"
)

// Config is the resource mail.
type Config struct {
	Host                  string
	Port                  int
	User                  string
	Password              []byte
	Encryption            string
	FromAddress, FromName string
	// Roots are the certificates that are trusted; nil is the system's.
	Roots *x509.CertPool
}

// Dial makes the connection.
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

// The errors name no address and hold none of the server's words.
var (
	// ErrCredentials is a sign-in the server refused.
	ErrCredentials = errors.New("mail: the sign-in was refused")
	// ErrRefused is every other refusal, a certificate that does not pass among them.
	ErrRefused = errors.New("mail: the server refused")
	// ErrTemporary is a refusal that may be gone at the next try: an answer of class 4, a broken line, a server
	// that cannot protect the line. It is also an ErrRefused. A time-out is context.DeadlineExceeded.
	ErrTemporary = fmt.Errorf("mail: not now: %w", ErrRefused)
	// ErrInput is a value that must not go into a message or over this connection.
	ErrInput = errors.New("mail: a value cannot be used")
)

// Check refuses values that could add lines to a message or send a password in the clear.
func (c Config) Check() error {
	for _, v := range []string{c.Host, c.User, string(c.Password), c.FromAddress, c.FromName} {
		if strings.ContainsAny(v, "\r\n\x00") {
			return ErrInput
		}
	}
	if c.Encryption != StartTLS && c.Encryption != TLS && c.Encryption != None {
		return ErrInput
	}
	if c.Encryption == None && c.User != "" {
		return ErrInput
	}
	return nil
}

func plainAddress(a string) bool {
	p, err := mail.ParseAddress(a)
	return err == nil && p.Address == a && !strings.ContainsAny(a, "\r\n\x00<> ")
}

// fault keeps a fault of the connection, so that a time-out is still one, and replaces the server's words.
func fault(err error) error {
	var reply *textproto.Error
	var broken net.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &reply):
		if reply.Code >= 500 {
			return ErrRefused
		}
	case errors.As(err, &broken) && broken.Timeout():
		return context.DeadlineExceeded
	}
	return ErrTemporary
}

// Message is one mail. Text, HTML or both are given.
type Message struct {
	To, Subject, Text, HTML string
	// ID is the Message-ID without the brackets.
	ID   string
	Date time.Time
	// Auto marks a mail that no person wrote.
	Auto bool
	// Commit is called when the server has the whole message and has not yet been told that it ends. If it fails,
	// nothing is delivered.
	Commit func(context.Context) error
}

// Send sends one plain text message. The connection ends when ctx does.
func Send(ctx context.Context, dial Dial, c Config, to, subject, text string) error {
	_, domain, _ := strings.Cut(c.FromAddress, "@")
	return Deliver(ctx, dial, c, Message{To: to, Subject: subject, Text: text, ID: ids.New("mlr") + "@" + domain,
		Date: time.Now()})
}

// Deliver sends one message. The connection ends when ctx does.
func Deliver(ctx context.Context, dial Dial, c Config, m Message) error {
	if err := c.Check(); err != nil {
		return err
	}
	if !plainAddress(c.FromAddress) || !plainAddress(m.To) || strings.ContainsAny(m.Subject, "\r\n") ||
		strings.ContainsAny(m.ID, "\r\n<> ") {
		return ErrInput
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()
	secure := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12, RootCAs: c.Roots}
	if c.Encryption == TLS {
		t := tls.Client(conn, secure)
		if err := t.HandshakeContext(ctx); err != nil {
			return fault(err)
		}
		conn = t
	}
	s, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return fault(err)
	}
	// Without a name net/smtp says "localhost", and a relay on the internet, such as Google's, refuses that.
	_, domain, _ := strings.Cut(c.FromAddress, "@")
	if err := s.Hello(domain); err != nil {
		return fault(err)
	}
	if c.Encryption == StartTLS {
		// A server that does not offer it, or an attacker who hides the offer, gets nothing.
		if offered, _ := s.Extension("STARTTLS"); !offered {
			// A greeting that failed shows as an offer that is missing.
			if err := s.Noop(); err != nil {
				return fault(err)
			}
			return ErrTemporary
		}
		if err := s.StartTLS(secure); err != nil {
			return fault(err)
		}
	}
	if c.User != "" {
		if _, ok := s.TLSConnectionState(); !ok {
			return ErrInput
		}
		if offered, _ := s.Extension("AUTH"); !offered {
			return ErrTemporary
		}
		if err := s.Auth(smtp.PlainAuth("", c.User, string(c.Password), c.Host)); err != nil {
			var reply *textproto.Error
			if errors.As(err, &reply) && (reply.Code == 535 || reply.Code == 534) {
				return ErrCredentials
			}
			return fault(err)
		}
	}
	if err := s.Mail(c.FromAddress); err != nil {
		return fault(err)
	}
	if err := s.Rcpt(m.To); err != nil {
		return fault(err)
	}
	w, err := s.Data()
	if err != nil {
		return fault(err)
	}
	raw, err := encode(c, m)
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return fault(err)
	}
	if m.Commit != nil {
		if err := m.Commit(ctx); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return fault(err)
	}
	// The message is accepted; how the goodbye goes changes nothing.
	_ = s.Quit()
	return nil
}

// encode writes the message as it goes over the line. The parts are quoted-printable, so that no line is too long
// and no value can end the message early.
func encode(c Config, m Message) ([]byte, error) {
	var b bytes.Buffer
	from := (&mail.Address{Name: c.FromName, Address: c.FromAddress}).String()
	fmt.Fprintf(&b, "From: %s\r\nTo: <%s>\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s>\r\n",
		from, m.To, mime.QEncoding.Encode("utf-8", m.Subject), m.Date.UTC().Format(time.RFC1123Z), m.ID)
	if m.Auto {
		b.WriteString("Auto-Submitted: auto-generated\r\n")
	}
	b.WriteString("MIME-Version: 1.0\r\n")
	body := func(w io.Writer, s string) error {
		q := quotedprintable.NewWriter(w)
		if _, err := io.WriteString(q, s); err != nil {
			return err
		}
		return q.Close()
	}
	kind := func(t string) textproto.MIMEHeader {
		return textproto.MIMEHeader{"Content-Type": {t + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}}
	}
	if m.Text == "" || m.HTML == "" {
		t, s := "text/plain", m.Text
		if s == "" {
			t, s = "text/html", m.HTML
		}
		fmt.Fprintf(&b, "Content-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", t)
		err := body(&b, s)
		return b.Bytes(), err
	}
	parts := multipart.NewWriter(&b)
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=%s\r\n\r\n", parts.Boundary())
	for _, p := range [2][2]string{{"text/plain", m.Text}, {"text/html", m.HTML}} {
		w, err := parts.CreatePart(kind(p[0]))
		if err != nil {
			return nil, err
		}
		if err := body(w, p[1]); err != nil {
			return nil, err
		}
	}
	err := parts.Close()
	return b.Bytes(), err
}
