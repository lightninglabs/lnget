package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lightninglabs/lnget/payment"
)

const (
	// testBody is the request body every test request sends.
	testBody = `{"hello":"world"}`

	// paidAuth is the credential testScheme hands out after paying.
	paidAuth = "L402 mac:pre"

	// staleAuth is a cached credential the test server rejects.
	staleAuth = "L402 old:pre"
)

// testScheme is a payment scheme that "pays" any L402 challenge without a
// backend. When stale is set, it starts with a cached credential that the
// server rejects.
type testScheme struct {
	stale bool
}

// Name returns the scheme name.
func (s *testScheme) Name() string {
	return "L402"
}

// DetectChallenge recognizes any L402 challenge.
func (s *testScheme) DetectChallenge(resp *http.Response) bool {
	return strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "L402")
}

// HandleChallenge returns the paid credential without paying anything.
//
//nolint:whitespace,wsl_v5
func (s *testScheme) HandleChallenge(_ context.Context, _ *http.Response,
	_ string) (*payment.ChallengeResult, error) {

	return &payment.ChallengeResult{
		Credential: &payment.Credential{
			HeaderName:  "Authorization",
			HeaderValue: paidAuth,
		},
	}, nil
}

// GetCredential returns the stale credential until it is invalidated.
func (s *testScheme) GetCredential(string) (*payment.Credential, error) {
	if !s.stale {
		return nil, payment.ErrNoCredential
	}

	return &payment.Credential{
		HeaderName:  "Authorization",
		HeaderValue: staleAuth,
	}, nil
}

// InvalidateCredential drops the stale credential.
func (s *testScheme) InvalidateCredential(string) error {
	s.stale = false

	return nil
}

// TestPaymentTransportReplaysBody checks that a POST body reaches the server
// intact on every attempt the transport makes: the initial request, the
// fresh challenge after taking the domain lock, and the paid retry. Over
// HTTP/2 a drained body is sent as an empty body with the original
// Content-Length, so the server rejects the request instead of issuing a
// challenge.
func TestPaymentTransportReplaysBody(t *testing.T) {
	tests := []struct {
		name  string
		http2 bool
		stale bool
	}{
		{name: "http2", http2: true},
		{name: "http1", http2: false},
		{name: "http2 rejected cached credential", http2: true,
			stale: true},
		{name: "http1 rejected cached credential", http2: false,
			stale: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testReplaysBody(t, tc.http2, tc.stale)
		})
	}
}

// testReplaysBody runs one POST through the payment transport against a
// TLS test server that answers 400 to any request whose body is not
// testBody, 402 to any request without the paid credential, and echoes the
// body otherwise.
func testReplaysBody(t *testing.T, http2, stale bool) {
	t.Helper()

	srv := httptest.NewUnstartedServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != testBody {
				t.Logf("%s request with auth %q: body %q, "+
					"err %v", r.Proto,
					r.Header.Get("Authorization"), body,
					err)

				http.Error(w, "bad body",
					http.StatusBadRequest)

				return
			}

			if r.Header.Get("Authorization") != paidAuth {
				w.Header().Set("WWW-Authenticate",
					`L402 macaroon="m", invoice="i"`)
				w.WriteHeader(http.StatusPaymentRequired)

				return
			}

			_, _ = w.Write(body)
		},
	))
	srv.EnableHTTP2 = http2
	srv.StartTLS()
	t.Cleanup(srv.Close)

	transport := NewPaymentTransport(
		srv.Client().Transport,
		[]payment.Scheme{&testScheme{stale: stale}},
	)

	req, err := http.NewRequest(
		http.MethodPost, srv.URL, strings.NewReader(testBody),
	)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}

	if resp.StatusCode != http.StatusOK || string(got) != testBody {
		t.Fatalf("got status %d body %q, want 200 %q",
			resp.StatusCode, got, testBody)
	}
}
