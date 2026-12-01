package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

type testStream struct {
	pluginv1.TransportPlugin_ForwardServer
	ctx       context.Context
	requests  []*pluginv1.ForwardRequest
	responses []*pluginv1.ForwardResponse
}

func (s *testStream) Context() context.Context { return s.ctx }

func (s *testStream) Recv() (*pluginv1.ForwardRequest, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.requests) == 0 {
		return nil, io.EOF
	}
	frame := s.requests[0]
	s.requests = s.requests[1:]
	return frame, nil
}

func (s *testStream) Send(frame *pluginv1.ForwardResponse) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.responses = append(s.responses, frame)
	return nil
}

func newTestStream(ctx context.Context, start *pluginv1.ForwardRequestStart, chunks ...[]byte) *testStream {
	s := &testStream{ctx: ctx, requests: []*pluginv1.ForwardRequest{{Frame: &pluginv1.ForwardRequest_Start{Start: start}}}}
	for _, chunk := range chunks {
		s.requests = append(s.requests, &pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_BodyChunk{BodyChunk: chunk}})
	}
	s.requests = append(s.requests, &pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_BodyEnd{BodyEnd: true}})
	return s
}

func TestForwardCopiesFixedLengthBodyAndRepeatedHeaders(t *testing.T) {
	requestBody := bytes.Repeat([]byte(`{"answer":"42"}`), 4000)
	responseBody := bytes.Repeat([]byte("data: streamed response\n\n"), 6000)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, requestBody) {
			t.Errorf("upstream body length = %d, err = %v", len(body), err)
		}
		if r.Host != "trusted.example:8443" || r.Method != "POST" || r.URL.Path != "/responses" || r.URL.RawQuery != "trace=1" || r.ContentLength != int64(len(requestBody)) {
			t.Errorf("upstream request lost host, method, path, query or content length: %s %s %s %d", r.Host, r.Method, r.URL, r.ContentLength)
		}
		if got := r.Header.Values("X-Repeat"); !reflect.DeepEqual(got, []string{"one", "two"}) {
			t.Errorf("request header = %v", got)
		}
		if r.Header.Get("Accept-Encoding") != "" || r.Header.Get("User-Agent") != "" {
			t.Error("transport introduced Accept-Encoding or User-Agent")
		}
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(responseBody)))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write(responseBody)
	}))
	defer upstream.Close()
	transport := New()
	defer transport.Close()

	stream := newTestStream(context.Background(), &pluginv1.ForwardRequestStart{
		Method: "POST", Url: upstream.URL + "/responses?trace=1", Host: "trusted.example:8443",
		HasBody: true, ContentLength: int64(len(requestBody)),
		Headers: map[string]*pluginv1.HeaderValues{"x-repeat": {Values: []string{"one", "two"}}},
	}, requestBody[:20000], requestBody[20000:40000], requestBody[40000:])
	if err := transport.Forward(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.responses) < 4 {
		t.Fatalf("response frames = %d, want start, multiple body chunks and end", len(stream.responses))
	}
	start := stream.responses[0].GetStart()
	if start == nil || start.StatusCode != http.StatusTooManyRequests || start.ContentLength != int64(len(responseBody)) || start.Protocol != "HTTP/1.1" {
		t.Fatalf("unexpected response start: %v", start)
	}
	if got := start.Headers["Set-Cookie"].GetValues(); !reflect.DeepEqual(got, []string{"a=1", "b=2"}) {
		t.Errorf("response cookie headers = %v", got)
	}
	var body bytes.Buffer
	for _, frame := range stream.responses[1 : len(stream.responses)-1] {
		chunk := frame.GetBodyChunk()
		if len(chunk) == 0 || len(chunk) > responseChunkSize {
			t.Fatalf("invalid response body frame: %d bytes", len(chunk))
		}
		body.Write(chunk)
	}
	if !bytes.Equal(body.Bytes(), responseBody) {
		t.Errorf("response body length = %d, want %d", body.Len(), len(responseBody))
	}
	if end := stream.responses[len(stream.responses)-1].GetEnd(); end == nil || end.BytesReceived != int64(len(responseBody)) {
		t.Errorf("unexpected end frame: %v", end)
	}
}

func TestForwardUsesExplicitProxyAndDoesNotFollowRedirect(t *testing.T) {
	const target = "http://example.invalid/path?query=yes"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != target || r.Method != "GET" || r.ContentLength != 0 {
			t.Errorf("proxy received %s %s content length %d", r.Method, r.URL, r.ContentLength)
		}
		w.Header().Set("Location", "http://example.invalid/redirected")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer proxy.Close()
	transport := New()
	defer transport.Close()
	stream := newTestStream(context.Background(), &pluginv1.ForwardRequestStart{Method: "GET", Url: target, ProxyUrl: proxy.URL})
	if err := transport.Forward(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.responses) != 2 {
		t.Fatalf("response frames = %d, want start and end", len(stream.responses))
	}
	if start := stream.responses[0].GetStart(); start.GetStatusCode() != http.StatusTemporaryRedirect || len(start.GetHeaders()["Location"].GetValues()) != 1 {
		t.Errorf("redirect was not passed to the host: %v", start)
	}
}

func TestForwardErrorsBeforeAndAfterRoundTrip(t *testing.T) {
	failedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer failedUpstream.Close()
	transport := New()
	defer transport.Close()

	for _, tc := range []struct {
		name, target, proxy, code string
		sent                      bool
	}{
		{name: "unsupported scheme", target: "file:///local", code: "INVALID_REQUEST"},
		{name: "invalid proxy", target: failedUpstream.URL, proxy: "unix:///local", code: "INVALID_PROXY"},
		{name: "failed upstream", target: failedUpstream.URL, code: "UPSTREAM_REQUEST_FAILED", sent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := newTestStream(context.Background(), &pluginv1.ForwardRequestStart{Method: "GET", Url: tc.target, ProxyUrl: tc.proxy})
			if err := transport.Forward(stream); err != nil {
				t.Fatal(err)
			}
			if len(stream.responses) != 1 {
				t.Fatalf("response frames = %d, want one error", len(stream.responses))
			}
			if failure := stream.responses[0].GetError(); failure == nil || failure.Code != tc.code || failure.RequestSent != tc.sent {
				t.Errorf("unexpected error frame: %v", failure)
			}
		})
	}
}

func TestForwardReportsTruncatedResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "short")
	}))
	defer upstream.Close()
	transport := New()
	defer transport.Close()
	stream := newTestStream(context.Background(), &pluginv1.ForwardRequestStart{Method: "GET", Url: upstream.URL})
	if err := transport.Forward(stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.responses) != 3 || stream.responses[0].GetStart() == nil || string(stream.responses[1].GetBodyChunk()) != "short" {
		t.Fatalf("unexpected frames before error: %v", stream.responses)
	}
	if failure := stream.responses[2].GetError(); failure == nil || !failure.RequestSent || failure.Code != "UPSTREAM_READ_FAILED" {
		t.Errorf("missing response read error frame: %v", failure)
	}
}

func TestForwardPropagatesCancellation(t *testing.T) {
	began := make(chan struct{})
	finished := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(began)
		<-r.Context().Done()
		close(finished)
	}))
	defer upstream.Close()
	transport := New()
	defer transport.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream := newTestStream(ctx, &pluginv1.ForwardRequestStart{Method: "GET", Url: upstream.URL})
	done := make(chan error, 1)
	go func() { done <- transport.Forward(stream) }()
	select {
	case <-began:
	case <-ctx.Done():
		t.Fatal("upstream did not receive request")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("forward returned %v, want canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("forward did not return after cancellation")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("upstream did not see cancellation")
	}
}

func TestTransportBoundsProxyPools(t *testing.T) {
	transport := New()
	direct, err := transport.acquire(nil)
	if err != nil {
		t.Fatal(err)
	}
	same, err := transport.acquire(nil)
	if err != nil || same != direct {
		t.Fatalf("default transport was not reused: %v", err)
	}
	for index := 0; index < maxTransports; index++ {
		proxy := &url.URL{Scheme: "http", Host: "p" + strconv.Itoa(index) + ".example.invalid"}
		if _, err := transport.acquire(proxy); err != nil {
			t.Fatal(err)
		}
	}
	if len(transport.clients) != maxTransports || !direct.retired {
		t.Errorf("unexpected proxy pool size %d, old direct transport retired? %t", len(transport.clients), direct.retired)
	}
	transport.Close()
	if _, err := transport.acquire(nil); err == nil || len(transport.clients) != 0 {
		t.Error("closed transport retained pools or accepted a new request")
	}
}
