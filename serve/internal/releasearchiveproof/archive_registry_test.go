package releasearchiveproof

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	job "github.com/openabstractions/abstraction-job/go"
	"github.com/openabstractions/abstraction-storage/go/digest"
)

const (
	qwenRegistryHost = "registry.ollama.ai"
	qwenBlobPath     = "/v2/library/qwen2.5/blobs/"
	qwenBlobDelegate = "dd20bb891979d25aebc8bec07b2b3bbc.r2.cloudflarestorage.com"
)

// The verified roster supplies the exact blob digest for this one origin job.
// The tag manifest has no delegation. A refusal keeps the first HTTP
// response without following or reporting the possibly signed Location.
func approvedBlobRedirect(member archiveMember) func(*http.Request, []*http.Request) error {
	selected := member.file
	return func(next *http.Request, via []*http.Request) error {
		if member.role == "manifest" || selected.Size <= 0 || !digest.Valid(selected.Digest) ||
			len(via) != 1 || next.Response == nil || next.Response.StatusCode != http.StatusTemporaryRedirect {
			return http.ErrUseLastResponse
		}
		first := via[0]
		if (first.Method != http.MethodGet && first.Method != http.MethodHead) || next.Method != first.Method {
			return http.ErrUseLastResponse
		}
		hex := strings.TrimPrefix(selected.Digest, "sha256:")
		object := "/ollama/docker/registry/v2/blobs/sha256/" + hex[:2] + "/" + hex + "/data"
		if !exactHTTPSPath(first.URL, qwenRegistryHost, qwenBlobPath+selected.Digest) ||
			first.URL.RawQuery != "" || first.URL.ForceQuery ||
			!exactHTTPSPath(next.URL, qwenBlobDelegate, object) || !signedBlobQuery(next.URL.RawQuery) {
			return http.ErrUseLastResponse
		}
		return nil
	}
}

func exactHTTPSPath(u *url.URL, host, path string) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" ||
		u.Fragment != "" || u.RawFragment != "" || u.Path != path || u.RawPath != "" {
		return false
	}
	return strings.EqualFold(u.Host, host) || strings.EqualFold(u.Host, host+":443")
}

// The registry issues this exact SigV4 query shape for the selected R2 GET.
// TLS authenticates the redirect. R2 authenticates the signature, while
// the normal Download runner still verifies the response against its digest.
func signedBlobQuery(raw string) bool {
	words, err := url.ParseQuery(raw)
	if err != nil || len(words) != 6 {
		return false
	}
	for _, field := range []string{"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Date", "X-Amz-Expires",
		"X-Amz-Signature", "X-Amz-SignedHeaders"} {
		if values := words[field]; len(values) != 1 || values[0] == "" {
			return false
		}
	}
	when := words.Get("X-Amz-Date")
	const signatureTime = "20060102T150405Z"
	if _, err := time.Parse(signatureTime, when); err != nil || len(when) != len(signatureTime) {
		return false
	}
	credential := strings.Split(words.Get("X-Amz-Credential"), "/")
	if len(credential) != 5 || credential[0] == "" || credential[1] != when[:8] ||
		credential[2] == "" || credential[3] != "s3" || credential[4] != "aws4_request" {
		return false
	}
	for _, text := range []string{credential[0], credential[2]} {
		if strings.IndexFunc(text, func(r rune) bool {
			return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-')
		}) >= 0 {
			return false
		}
	}
	expiry := words.Get("X-Amz-Expires")
	seconds, err := strconv.Atoi(expiry)
	return words.Get("X-Amz-Algorithm") == "AWS4-HMAC-SHA256" &&
		words.Get("X-Amz-SignedHeaders") == "host" &&
		digest.Valid("sha256:"+words.Get("X-Amz-Signature")) &&
		err == nil && seconds >= 1 && seconds <= 604800 && strconv.Itoa(seconds) == expiry
}

// Keep the HTTP implementation and its Range methods. Remote response
// text and transport errors can both contain the signed destination URL.
type acquisitionRegistryHTTP struct{ download.HTTP }

var _ download.RangeFetcher = acquisitionRegistryHTTP{}

func (h acquisitionRegistryHTTP) Fetch(ctx context.Context, req download.Request) (download.Result, error) {
	result, err := h.HTTP.Fetch(ctx, req)
	return result, safeRegistryError(err)
}

func (h acquisitionRegistryHTTP) Ranged(ctx context.Context, src download.Source, headers map[string]string) (int64, bool, error) {
	size, supported, err := h.HTTP.Ranged(ctx, src, headers)
	return size, supported, safeRegistryError(err)
}

func (h acquisitionRegistryHTTP) FetchRange(ctx context.Context, req download.RangeRequest) error {
	return safeRegistryError(h.HTTP.FetchRange(ctx, req))
}

// Only the safe message crosses into returned prose and the Job journal.
// Is and As preserve classification. Download walks the unwrapped nodes for
// retry timing, so that path exposes only copies of the structured times.
type registryFailure struct {
	message string
	cause   error
	timing  []error
}

func (err registryFailure) Error() string        { return err.message }
func (err registryFailure) Is(target error) bool { return errors.Is(err.cause, target) }
func (err registryFailure) As(target any) bool   { return errors.As(err.cause, target) }
func (err registryFailure) Unwrap() []error      { return err.timing }

func safeRegistryError(err error) error {
	if err == nil {
		return nil
	}
	safe := registryFailure{
		message: "the pinned registry or its approved storage endpoint could not complete the request",
		cause:   err,
	}
	registryTiming(err, &safe.timing)
	var status *download.StatusError
	if errors.As(err, &status) {
		safe.message = fmt.Sprintf("the pinned registry or its approved storage endpoint answered HTTP %d", status.Code)
		return safe
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, download.ErrDiskFloor,
		download.ErrUnreachable, download.ErrNoTrustStore} {
		if errors.Is(err, cause) {
			safe.message = cause.Error()
			break
		}
	}
	return safe
}

func registryTiming(err error, nodes *[]error) {
	switch typed := err.(type) {
	case *download.StatusError:
		if !typed.RetryAt.IsZero() {
			*nodes = append(*nodes, &download.StatusError{Code: typed.Code, RetryAt: typed.RetryAt})
		}
	case *download.HostWaitError:
		if !typed.Until.IsZero() {
			host := ""
			if typed.Host == qwenRegistryHost || typed.Host == qwenBlobDelegate {
				host = typed.Host
			}
			*nodes = append(*nodes, &download.HostWaitError{Host: host, Until: typed.Until, Server: typed.Server})
		}
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			registryTiming(child, nodes)
		}
	case interface{ Unwrap() error }:
		registryTiming(wrapped.Unwrap(), nodes)
	}
}

func fixtureBlobSigningQuery() url.Values {
	return url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {"FixtureIdentity/20261204/auto/s3/aws4_request"},
		"X-Amz-Date":          {"20261204T120000Z"},
		"X-Amz-Expires":       {"90"},
		"X-Amz-Signature":     {strings.Repeat("a", 64)},
		"X-Amz-SignedHeaders": {"host"},
	}
}

func TestArchiveAcquisitionRestrictsRegistryRedirect(t *testing.T) {
	blob := archiveMember{role: "weights", file: download.Artifact{Digest: qwenWeights, Size: qwenWeightBytes}}
	const hash = "c5396e06af294bd101b30dce59131a76d2b773e76950acc870eda801d3ab0515"
	const path = "/ollama/docker/registry/v2/blobs/sha256/c5/" + hash + "/data"
	fromURL := qwenRegistry + "/blobs/" + qwenWeights
	delegate := "https://dd20bb891979d25aebc8bec07b2b3bbc.r2.cloudflarestorage.com"
	signed := fixtureBlobSigningQuery()
	target := delegate + path + "?" + signed.Encode()
	alterQuery := func(key, value string) string {
		q, err := url.ParseQuery(signed.Encode())
		if err != nil {
			t.Fatal("invalid fixture query")
		}
		if value == "" {
			q.Del(key)
		} else {
			q.Set(key, value)
		}
		return delegate + path + "?" + q.Encode()
	}
	allowed := approvedBlobRedirect(blob)
	for _, test := range []struct {
		name     string
		from     string
		to       string
		method   string
		response int
		hops     int
		manifest bool
		permit   bool
	}{
		{name: "GET", permit: true},
		{name: "HEAD", method: http.MethodHead, permit: true},
		{name: "explicit HTTPS ports", from: strings.Replace(fromURL, "registry.ollama.ai", "registry.ollama.ai:443", 1),
			to: strings.Replace(target, delegate, delegate+":443", 1), permit: true},
		{name: "wrong bucket", to: strings.Replace(target, "dd20bb891979d25aebc8bec07b2b3bbc.", "other.", 1)},
		{name: "wrong host", to: strings.Replace(target, delegate, "https://registry.example", 1)},
		{name: "wrong object path", to: strings.Replace(target, "/data?", "/other?", 1)},
		{name: "wrong digest", to: strings.Replace(target, hash, hash[:63]+"0", 1)},
		{name: "wrong digest directory", to: strings.Replace(target, "/c5/", "/d5/", 1)},
		{name: "escaped path alias", to: strings.Replace(target, "/data?", "/%64ata?", 1)},
		{name: "scheme downgrade", to: strings.Replace(target, "https://", "http://", 1)},
		{name: "wrong port", to: strings.Replace(target, delegate, delegate+":444", 1)},
		{name: "userinfo", to: strings.Replace(target, "https://", "https://fixture@", 1)},
		{name: "missing signature", to: alterQuery("X-Amz-Signature", "")},
		{name: "extra query", to: alterQuery("X-Amz-Security-Token", "fixture")},
		{name: "repeated signature", to: target + "&X-Amz-Signature=" + strings.Repeat("b", 64)},
		{name: "wrong signed headers", to: alterQuery("X-Amz-SignedHeaders", "host;range")},
		{name: "same origin path drift", to: qwenRegistry + "/another"},
		{name: "from another object", from: qwenRegistry + "/blobs/sha256:" + strings.Repeat("a", 64)},
		{name: "from another registry", from: strings.Replace(fromURL, "registry.ollama.ai", "registry.example", 1)},
		{name: "second hop", hops: 2},
		{name: "non-307", response: http.StatusFound},
		{name: "non-GET HEAD method", method: http.MethodPost},
		{name: "manifest from exact tag", manifest: true, from: qwenRegistry + "/manifests/0.5b"},
		{name: "manifest cannot use a valid blob route", manifest: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			method := test.method
			if method == "" {
				method = http.MethodGet
			}
			from, to := fromURL, target
			if test.from != "" {
				from = test.from
			}
			if test.to != "" {
				to = test.to
			}
			first := httptest.NewRequest(method, from, nil)
			next := httptest.NewRequest(method, to, nil)
			status := test.response
			if status == 0 {
				status = http.StatusTemporaryRedirect
			}
			next.Response = &http.Response{StatusCode: status, Request: first}
			via := []*http.Request{first}
			if test.hops == 2 {
				via = append(via, httptest.NewRequest(method, target, nil))
			}
			check := allowed
			if test.manifest {
				check = approvedBlobRedirect(archiveMember{role: "manifest", file: blob.file})
			}
			err := check(next, via)
			if test.permit && err != nil || !test.permit && err != http.ErrUseLastResponse {
				t.Fatal("redirect decision differed from the reviewed policy")
			}
		})
	}
}

func TestArchiveAcquisitionDoesNotPersistSigningQuery(t *testing.T) {
	sensitive := &url.Error{Op: http.MethodGet, URL: "https://fixture.invalid/?X-Amz-Signature=synthetic",
		Err: context.DeadlineExceeded}
	if err := safeRegistryError(sensitive); !errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), "X-Amz-") {
		t.Fatal("registry transport error retained the signed URL or lost its deadline")
	}
	sensitive.Err = errors.New("fixture transport interruption")
	if err := safeRegistryError(sensitive); err == nil || strings.Contains(err.Error(), "X-Amz-") {
		t.Fatal("registry transport error retained the signed URL")
	}
	retryAt := time.Unix(1, 0)
	serverWait := &download.StatusError{Code: http.StatusServiceUnavailable, RetryAt: retryAt}
	safeWait := safeRegistryError(serverWait)
	var status *download.StatusError
	if !errors.As(safeWait, &status) || !status.RetryAt.Equal(retryAt) ||
		download.CauseOf(safeWait) != download.CauseOf(serverWait) || download.Permanent(safeWait) {
		t.Fatal("safe diagnostics changed Retry-After or failure classification")
	}
	if err := safeRegistryError(download.Terminal(serverWait)); !download.Permanent(err) {
		t.Fatal("safe diagnostics changed a terminal failure into a retry")
	}
	hostWait := &download.HostWaitError{Host: "fixture.invalid?X-Amz-Signature=synthetic", Until: retryAt.Add(time.Second), Server: true}
	nodes := safeRegistryError(errors.Join(serverWait, hostWait)).(interface{ Unwrap() []error }).Unwrap()
	if len(nodes) != 2 {
		t.Fatal("the safe chain did not retain both kinds of wait")
	}
	statusCopy, ok := nodes[0].(*download.StatusError)
	if !ok || statusCopy == serverWait || statusCopy.Code != serverWait.Code ||
		!statusCopy.RetryAt.Equal(serverWait.RetryAt) || statusCopy.Error() != "" {
		t.Fatal("the unwrapped HTTP wait must carry only its code and time")
	}
	hostCopy, ok := nodes[1].(*download.HostWaitError)
	if !ok || hostCopy == hostWait || hostCopy.Host != "" || !hostCopy.Until.Equal(hostWait.Until) ||
		hostCopy.Server != hostWait.Server || !errors.Is(hostCopy, download.ErrServerAskedToWait) {
		t.Fatal("the unwrapped host wait retained a remote string or changed its timing")
	}
}

func TestArchiveAcquisitionRedactsReflectedSigningQuery(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
	defer cancel()
	member := archiveMember{role: "weights", file: download.Artifact{Digest: qwenWeights, Size: qwenWeightBytes}}
	const registry = "registry.ollama.ai"
	origin := qwenRegistry + "/blobs/" + qwenWeights
	hex := strings.TrimPrefix(qwenWeights, "sha256:")
	object := "/ollama/docker/registry/v2/blobs/sha256/" + hex[:2] + "/" + hex + "/data"
	query := fixtureBlobSigningQuery().Encode()
	target := "https://" + qwenBlobDelegate + object + "?" + query
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == registry && r.URL.Path == qwenBlobPath+qwenWeights:
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusTemporaryRedirect)
		case r.Host == qwenBlobDelegate && r.URL.Path == object && r.URL.RawQuery == query:
			w.Header().Set("Content-Encoding", r.URL.RawQuery)
			w.WriteHeader(http.StatusOK)
		default:
			t.Error("the fixture received an unexpected registry operation")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	local, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal("could not identify the TLS fixture")
	}
	transport := server.Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.Proxy = nil
	transport.TLSClientConfig.ServerName = local.Hostname()
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != registry+":443" && address != qwenBlobDelegate+":443" {
			return nil, errors.New("the fixture refused an unexpected dial")
		}
		return (&net.Dialer{}).DialContext(ctx, network, local.Host)
	}
	client := &http.Client{Transport: transport, CheckRedirect: approvedBlobRedirect(member)}
	httpFetcher := download.HTTP{Client: client}
	source := download.Source{Scheme: "https", Locator: origin}
	// Prove the real HTTP parser produces a reflected diagnostic before the
	// acquisition wrapper handles it. The query contains synthetic fields.
	if _, err := httpFetcher.Fetch(ctx, download.Request{Source: source, Out: &bytes.Buffer{}}); err == nil ||
		!strings.Contains(err.Error(), query) {
		t.Fatal("the control did not reach the reflected response field")
	}
	store := newArchiveProofStore(t, ctx, t.TempDir())
	id := job.NewID()
	raw := request.Encode(&request.Request{
		Artifact: request.Artifact{Digest: member.file.Digest, Size: member.file.Size},
		Sources:  []request.Source{{Scheme: source.Scheme, Locator: source.Locator}},
	})
	prepared, err := (downloadserve.HTTPExecution{}).Prepare(id, download.Kind, raw)
	if err != nil {
		t.Fatal("could not prepare the fixture's managed download")
	}
	work := job.Record{ID: id, Kind: download.Kind, Spec: prepared}
	work.Progress.Total = member.file.Size
	if got, err := store.Submit(work); err != nil || got != id {
		t.Fatal("could not submit the fixture's managed download")
	}
	runner := download.NewRunner(store, "release-redaction-fixture")
	runner.Fetchers = download.NewFetchers(acquisitionRegistryHTTP{httpFetcher})
	runner.Connections = 1
	runner.RecordCause = true
	failure := runner.Run(ctx, id)
	if failure == nil || download.Permanent(failure) || strings.Contains(failure.Error(), "X-Amz-") ||
		strings.Contains(failure.Error(), "FixtureIdentity") {
		t.Fatal("the returned error retained signing data or changed its retryable class")
	}
	record, err := store.Load(id)
	if err != nil || record.Error == "" || download.LastFailureCause(record) != download.CauseOf(failure) {
		t.Fatal("the private job did not record the classified failure")
	}
	encoded, err := record.Encode()
	if err != nil || bytes.Contains(encoded, []byte("X-Amz-")) || bytes.Contains(encoded, []byte("FixtureIdentity")) {
		t.Fatal("the private job record retained signing data")
	}
}

func TestArchiveAcquisitionRetainsServerWait(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
	defer cancel()
	// Use a private synthetic host pair so Download's global host gate
	// records this delegated wait without holding any other fixture.
	suffix := job.NewID() + ".invalid"
	front, delegate := "registry."+suffix, "storage."+suffix
	origin := "https://" + front + "/blob"
	query := fixtureBlobSigningQuery().Encode()
	target := "https://" + delegate + "/blob?" + query
	retryAt := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == front && r.URL.Path == "/blob" && r.URL.RawQuery == "":
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusTemporaryRedirect)
		case r.Host == delegate && r.URL.Path == "/blob" && r.URL.RawQuery == query:
			// A reason phrase can reflect the synthetic signing query.
			hijack, ok := w.(http.Hijacker)
			if !ok {
				t.Error("the TLS fixture did not provide an HTTP/1.1 response")
				return
			}
			connection, stream, err := hijack.Hijack()
			if err != nil {
				t.Error("could not write the fixture's HTTP status")
				return
			}
			defer connection.Close()
			_, err = fmt.Fprintf(stream, "HTTP/1.1 503 %s\r\nRetry-After: %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
				r.URL.RawQuery, retryAt.Format(http.TimeFormat))
			if err != nil || stream.Flush() != nil {
				t.Error("could not send the fixture's HTTP status")
			}
		default:
			t.Error("the fixture received an unexpected registry operation")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	local, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal("could not identify the TLS fixture")
	}
	transport := server.Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.Proxy = nil
	transport.TLSClientConfig.ServerName = local.Hostname()
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != front+":443" && address != delegate+":443" {
			return nil, errors.New("the fixture refused an unexpected dial")
		}
		return (&net.Dialer{}).DialContext(ctx, network, local.Host)
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(to *http.Request, via []*http.Request) error {
		if len(via) != 1 || via[0].URL.String() != origin || to.URL.String() != target {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	store := newArchiveProofStore(t, ctx, t.TempDir())
	id := job.NewID()
	raw := request.Encode(&request.Request{
		Artifact: request.Artifact{Digest: qwenWeights, Size: qwenWeightBytes},
		Sources:  []request.Source{{Scheme: "https", Locator: origin}},
	})
	prepared, err := (downloadserve.HTTPExecution{}).Prepare(id, download.Kind, raw)
	if err != nil {
		t.Fatal("could not prepare the fixture's managed download")
	}
	work := job.Record{ID: id, Kind: download.Kind, Spec: prepared}
	work.Progress.Total = qwenWeightBytes
	if got, err := store.Submit(work); err != nil || got != id {
		t.Fatal("could not submit the fixture's managed download")
	}
	runner := download.NewRunner(store, "release-retry-fixture")
	runner.Fetchers = download.NewFetchers(acquisitionRegistryHTTP{download.HTTP{Client: client}})
	runner.Connections = 1
	runner.RecordCause = true
	failure := runner.Run(ctx, id)
	if failure == nil || download.Permanent(failure) || strings.Contains(failure.Error(), "X-Amz-") ||
		strings.Contains(failure.Error(), "FixtureIdentity") {
		t.Fatal("the returned wait changed class or retained signing data")
	}
	record, err := store.Load(id)
	if err != nil || download.LastFailureCause(record) != "server_error" {
		t.Fatal("the private job did not retain the retryable server failure cause")
	}
	if due, ready := runner.SweepSchedule(record, time.Now()); ready || !due.Equal(retryAt) {
		t.Fatalf("the scheduler returned due=%v ready=%t, want delegated Retry-After %v", due, ready, retryAt)
	}
	encoded, err := record.Encode()
	if err != nil || bytes.Contains(encoded, []byte("X-Amz-")) || bytes.Contains(encoded, []byte("FixtureIdentity")) {
		t.Fatal("the scheduled job retained signing data")
	}
}
