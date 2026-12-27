package resources_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/resources"
)

// open connects without netguard, so that a fake on this machine can be reached. Only a test does this.
func open(bool, bool) resources.DialFunc { return (&net.Dialer{}).DialContext }

// listen accepts connections and gives each to f, until the test ends.
func listen(t *testing.T, f func(net.Conn)) (address string, port int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var mu sync.Mutex
	var all []net.Conn
	var running sync.WaitGroup
	running.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			all = append(all, c)
			mu.Unlock()
			running.Go(func() { f(c) })
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		for _, c := range all {
			_ = c.Close()
		}
		mu.Unlock()
		running.Wait()
	})
	return l.Addr().String(), l.Addr().(*net.TCPAddr).Port
}

func silent(c net.Conn) { _, _ = io.Copy(io.Discard, c) }

// closed is an address where nothing listens.
func closed(t *testing.T) (string, int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	a := l.Addr().(*net.TCPAddr)
	require.NoError(t, l.Close())
	return a.String(), a.Port
}

// s3 is an object store that keeps its objects in memory.
type s3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	deletes int
	// faults answers a method with a status and a code in place of doing it.
	faults map[string]struct {
		status int
		code   string
	}
	conditions string // "kept", "ignored" or "unknown"
}

func (s *s3) fail(method string, status int, code string) {
	if s.faults == nil {
		s.faults = map[string]struct {
			status int
			code   string
		}{}
	}
	s.faults[method] = struct {
		status int
		code   string
	}{status, code}
}

func (s *s3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	answer := func(status int, code string) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "<Error><Code>"+code+"</Code><Message>words of the store</Message></Error>")
	}
	if r.Method == http.MethodDelete {
		s.deletes++
	}
	if f, ok := s.faults[r.Method]; ok {
		answer(f.status, f.code)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if r.Header.Get("If-None-Match") != "" {
			if s.conditions == "unknown" {
				answer(501, "NotImplemented")
				return
			}
			if _, ok := s.objects[r.URL.Path]; ok && s.conditions == "kept" {
				answer(412, "PreconditionFailed")
				return
			}
		}
		// The client sends the body in signed chunks over plain HTTP.
		if strings.Contains(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING") {
			body = unchunk(body)
		}
		s.objects[r.URL.Path] = body
		w.Header().Set("ETag", `"e"`)
	case http.MethodGet:
		w.Header().Set("ETag", `"e"`)
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		w.Header().Set("Content-Length", strconv.Itoa(len(s.objects[r.URL.Path])))
		_, _ = w.Write(s.objects[r.URL.Path])
	case http.MethodDelete:
		delete(s.objects, r.URL.Path)
		w.WriteHeader(204)
	}
}

func unchunk(b []byte) (out []byte) {
	for {
		line, rest, ok := strings.Cut(string(b), "\r\n")
		size, _, _ := strings.Cut(line, ";")
		n, err := strconv.ParseInt(size, 16, 64)
		if !ok || err != nil || n == 0 || int(n) > len(rest) {
			return out
		}
		out = append(out, rest[:n]...)
		b = []byte(strings.TrimPrefix(rest[n:], "\r\n"))
	}
}

func newS3(t *testing.T) (*s3, string) {
	t.Helper()
	s := &s3{objects: map[string][]byte{}, conditions: "kept"}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return s, server.URL
}

// smtpFake is a mail server that records what it is told.
type smtpFake struct {
	greeting, auth string // the answers
	offerTLS       bool
	implicit       bool
	cert           tls.Certificate
	roots          *x509.CertPool

	mu       sync.Mutex
	plain    []string // what came without TLS
	secure   []string // what came over TLS
	messages []string
}

func newSMTP(t *testing.T) *smtpFake {
	t.Helper()
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	return &smtpFake{greeting: "220 fake", auth: "235 ok", offerTLS: true, cert: server.TLS.Certificates[0], roots: roots}
}

func (f *smtpFake) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	secure := false
	if f.implicit {
		t := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
		if t.HandshakeContext(context.Background()) != nil {
			return
		}
		c, secure = t, true
	}
	in := bufio.NewReader(c)
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	say(f.greeting)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		f.mu.Lock()
		if secure {
			f.secure = append(f.secure, line)
		} else {
			f.plain = append(f.plain, line)
		}
		f.mu.Unlock()
		verb, name, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			// As Google's relay does with a sender that does not say who it is.
			if name == "localhost" {
				say("421 try again later")
				return
			}
			say("250-fake")
			if f.offerTLS && !secure {
				say("250-STARTTLS")
			}
			say("250 AUTH PLAIN")
		case "STARTTLS":
			say("220 go")
			t := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			if t.HandshakeContext(context.Background()) != nil {
				return
			}
			c, in, secure = t, bufio.NewReader(t), true
		case "AUTH":
			say(f.auth)
		case "DATA":
			say("354 go")
			var m strings.Builder
			for {
				l, err := in.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				m.WriteString(l)
			}
			f.mu.Lock()
			f.messages = append(f.messages, m.String())
			f.mu.Unlock()
			say("250 ok")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// signedIn tells whether the password reached the server, and over what.
func (f *smtpFake) signedIn(password string) (inClear, underTLS bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	has := func(lines []string) bool {
		for _, l := range lines {
			if rest, ok := strings.CutPrefix(l, "AUTH PLAIN "); ok {
				b, _ := base64.StdEncoding.DecodeString(rest)
				if strings.Contains(string(b), password) {
					return true
				}
			}
		}
		return false
	}
	return has(f.plain), has(f.secure)
}
