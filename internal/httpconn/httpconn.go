package httpconn

import (
	"errors"
	"io"
	"net/http"
)

const idlePerHost = 16

var Shared http.RoundTripper = New()

type transport struct{ *http.Transport }

func New() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	if t.TLSClientConfig != nil {
		t.TLSClientConfig.NextProtos = nil
	}
	t.MaxIdleConnsPerHost = idlePerHost
	return transport{t}
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.Transport.RoundTrip(req)
	if err != nil {
		t.CloseIdleConnections()
		return resp, err
	}
	resp.Body = body{resp.Body, t}
	return resp, nil
}

type body struct {
	io.ReadCloser
	transport transport
}

func (b body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.transport.CloseIdleConnections()
	}
	return n, err
}
