package netguard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
)

// errFailed stands for every other fault of a request, whose own text would name the address.
var errFailed = errors.New("netguard: the request failed")

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Client returns the HTTP client for an address a person typed. It connects through Dialer, follows no redirect
// (the answer that redirects is returned as it is), takes no proxy from the environment and gives up after ten
// seconds. It does not limit the body of an answer: a caller that reads one bounds it.
//
// An error of Do is a *url.Error. The error inside it holds no address; the url.Error itself holds the URL with
// its query, so a caller unwraps it before it writes or answers anything.
func Client(allowPrivate bool) *http.Client {
	return newClient(Dialer(allowPrivate).DialContext, dialer(allowPrivate, true).DialContext)
}

func newClient(secure, plain dialFunc) *http.Client {
	return &http.Client{
		Transport:     &guarded{secure: transport(secure), plain: transport(plain)},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       timeLimit,
	}
}

func transport(dial dialFunc) *http.Transport {
	return &http.Transport{
		Proxy:       nil,
		DialContext: dial,
		// Every request connects anew, so that every request is judged.
		DisableKeepAlives:      true,
		TLSHandshakeTimeout:    timeLimit,
		ResponseHeaderTimeout:  timeLimit,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// guarded holds one transport per scheme, since only a private address may be reached without TLS.
type guarded struct{ secure, plain *http.Transport }

// RoundTrip applies the rules of the written address and hides what a fault would tell.
func (g *guarded) RoundTrip(req *http.Request) (*http.Response, error) {
	_, plain, err := parse(req.URL.String())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	t := g.secure
	if plain {
		t = g.plain
	}
	res, err := t.RoundTrip(req)
	if err != nil {
		return nil, clean(err)
	}
	res.Body = &body{res.Body}
	return res, nil
}

type body struct{ io.ReadCloser }

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = clean(err)
	}
	return n, err
}

// clean replaces an error with one that holds no address.
func clean(err error) error {
	var (
		timed  net.Error
		lookup *net.DNSError
		op     *net.OpError
	)
	switch {
	case errors.Is(err, ErrNotAllowed):
		return ErrNotAllowed
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timed) && timed.Timeout():
		return context.DeadlineExceeded
	case errors.As(err, &lookup), errors.As(err, &op) && op.Op == "dial":
		return ErrNoAddress
	}
	return errFailed
}
