package transport

import (
	"container/list"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

const (
	maxTransports     = 32
	responseChunkSize = 32 * 1024
)

var errInvalidBodyFrames = errors.New("invalid request body frame sequence")

type pooledTransport struct {
	key     string
	client  *http.Transport
	retired bool
}

// Transport translates the host's bidirectional stream to an HTTP round trip.
// It pools connections by the proxy chosen by the host.
type Transport struct {
	mu      sync.Mutex
	clients map[string]*list.Element
	recent  list.List
	closed  bool
}

func New() *Transport {
	return &Transport{clients: make(map[string]*list.Element)}
}

func (t *Transport) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for t.recent.Len() > 0 {
		t.retire(t.recent.Back())
	}
}

func (t *Transport) retire(element *list.Element) {
	entry := element.Value.(*pooledTransport)
	entry.retired = true
	delete(t.clients, entry.key)
	t.recent.Remove(element)
	entry.client.CloseIdleConnections()
}

func (t *Transport) acquire(proxy *url.URL) (*pooledTransport, error) {
	var key string
	if proxy != nil {
		key = proxy.String()
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, errors.New("outbound transport is closed")
	}
	if element := t.clients[key]; element != nil {
		t.recent.MoveToFront(element)
		return element.Value.(*pooledTransport), nil
	}

	client := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	if proxy != nil {
		client.Proxy = http.ProxyURL(proxy)
	}
	entry := &pooledTransport{key: key, client: client}
	t.clients[key] = t.recent.PushFront(entry)
	if t.recent.Len() > maxTransports {
		t.retire(t.recent.Back())
	}
	return entry, nil
}

func (t *Transport) release(entry *pooledTransport) {
	t.mu.Lock()
	retired := entry.retired
	t.mu.Unlock()
	if retired {
		// A request can acquire a pool immediately before it is evicted and
		// start its HTTP round trip after the initial idle-connection cleanup.
		entry.client.CloseIdleConnections()
	}
}

func parseProxy(value string) (*url.URL, error) {
	if value == "" {
		return nil, nil
	}
	proxy, err := url.Parse(value)
	if err == nil && proxy.Hostname() != "" && proxy.Fragment == "" {
		switch proxy.Scheme {
		case "http", "https", "socks5", "socks5h":
			return proxy, nil
		}
	}
	return nil, errors.New("invalid or unsupported outbound proxy")
}

func (t *Transport) Forward(stream pluginv1.TransportPlugin_ForwardServer) error {
	first, err := stream.Recv()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return sendFailure(stream, "INVALID_REQUEST", "missing request start frame", false)
		}
		return err
	}
	start := first.GetStart()
	if start == nil {
		return sendFailure(stream, "INVALID_REQUEST", "missing request start frame", false)
	}
	request, err := http.NewRequestWithContext(stream.Context(), start.Method, start.Url, nil)
	if err != nil || start.Method == "" || request.URL.Hostname() == "" || request.URL.User != nil ||
		(request.URL.Scheme != "http" && request.URL.Scheme != "https") || start.ContentLength < -1 ||
		(!start.HasBody && start.ContentLength > 0) {
		return sendFailure(stream, "INVALID_REQUEST", "invalid outbound HTTP request", false)
	}
	proxy, err := parseProxy(start.ProxyUrl)
	if err != nil {
		return sendFailure(stream, "INVALID_PROXY", err.Error(), false)
	}

	request.Host = start.Host
	request.ContentLength = start.ContentLength
	for key, values := range start.Headers {
		for _, value := range values.GetValues() {
			request.Header.Add(key, value)
		}
	}
	if _, ok := request.Header["User-Agent"]; !ok {
		// An explicit empty value prevents net/http from inserting its own.
		request.Header.Set("User-Agent", "")
	}
	if start.HasBody {
		reader, writer := io.Pipe()
		defer reader.Close()
		request.Body = reader
		go func() {
			_ = writer.CloseWithError(copyBodyFrames(stream, writer))
		}()
	} else if err := copyBodyFrames(stream, nil); err != nil {
		if stream.Context().Err() != nil {
			return stream.Context().Err()
		}
		return sendFailure(stream, "INVALID_REQUEST", "invalid request body frame sequence", false)
	}

	entry, err := t.acquire(proxy)
	if err != nil {
		return sendFailure(stream, "TRANSPORT_UNAVAILABLE", err.Error(), false)
	}
	defer t.release(entry)

	started := time.Now()
	// RoundTrip returns the upstream response directly, including redirects.
	// After invoking it the host must treat a transport error as possibly sent.
	response, err := entry.client.RoundTrip(request)
	if err != nil {
		if stream.Context().Err() != nil {
			return stream.Context().Err()
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return sendFailure(stream, "UPSTREAM_TIMEOUT", "upstream HTTP request timed out", true)
		}
		return sendFailure(stream, "UPSTREAM_REQUEST_FAILED", "upstream HTTP round trip failed", true)
	}
	defer response.Body.Close()
	return forwardResponse(stream, response, started)
}

func copyBodyFrames(stream pluginv1.TransportPlugin_ForwardServer, writer io.Writer) error {
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return errInvalidBodyFrames
		}
		if err != nil {
			return err
		}
		switch frame := frame.GetFrame().(type) {
		case *pluginv1.ForwardRequest_BodyChunk:
			if len(frame.BodyChunk) == 0 {
				continue
			}
			if writer == nil {
				return errInvalidBodyFrames
			}
			if _, err := writer.Write(frame.BodyChunk); err != nil {
				return err
			}
		case *pluginv1.ForwardRequest_BodyEnd:
			if frame.BodyEnd {
				return nil
			}
			return errInvalidBodyFrames
		default:
			return errInvalidBodyFrames
		}
	}
}

func forwardResponse(stream pluginv1.TransportPlugin_ForwardServer, response *http.Response, started time.Time) error {
	headers := make(map[string]*pluginv1.HeaderValues, len(response.Header))
	for key, values := range response.Header {
		headers[key] = &pluginv1.HeaderValues{Values: append([]string(nil), values...)}
	}
	if err := stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Start{Start: &pluginv1.ForwardResponseStart{
		StatusCode:    int32(response.StatusCode),
		Status:        response.Status,
		Protocol:      response.Proto,
		ProtocolMajor: int32(response.ProtoMajor),
		ProtocolMinor: int32(response.ProtoMinor),
		Headers:       headers,
		ContentLength: response.ContentLength,
	}}}); err != nil {
		return err
	}

	buffer := make([]byte, responseChunkSize)
	var total int64
	for {
		count, err := response.Body.Read(buffer)
		if count > 0 {
			total += int64(count)
			chunk := append([]byte(nil), buffer[:count]...)
			if sendErr := stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_BodyChunk{BodyChunk: chunk}}); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) {
			return stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_End{End: &pluginv1.ForwardResponseEnd{
				BytesReceived: total,
				DurationMs:    time.Since(started).Milliseconds(),
			}}})
		}
		if err != nil {
			if stream.Context().Err() != nil {
				return stream.Context().Err()
			}
			return sendFailure(stream, "UPSTREAM_READ_FAILED", "upstream HTTP response body ended with an error", true)
		}
	}
}

func sendFailure(stream pluginv1.TransportPlugin_ForwardServer, code, message string, requestSent bool) error {
	return stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Error{Error: &pluginv1.ForwardResponseError{
		Code: code, Message: message, RequestSent: requestSent,
	}}})
}
