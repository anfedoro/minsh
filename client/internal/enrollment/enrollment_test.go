package enrollment

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"minsh/client/internal/credentials"
	"minsh/client/internal/identity"
	"minsh/client/internal/model"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeIdentityStore struct {
	active, pending *identity.Record
	events          *[]string
}

func (s *fakeIdentityStore) Read() (*identity.Record, error)              { return s.active, nil }
func (s *fakeIdentityStore) ReadPending(string) (*identity.Record, error) { return s.pending, nil }
func (s *fakeIdentityStore) GetOrCreate(endpoint string) (*identity.Record, error) {
	if s.active == nil {
		s.active, _ = identity.Generate(endpoint)
	}
	return s.active, nil
}
func (s *fakeIdentityStore) GetOrCreatePending(endpoint string) (*identity.Record, error) {
	if s.pending == nil {
		s.pending, _ = identity.Generate(endpoint)
	}
	return s.pending, nil
}
func (s *fakeIdentityStore) Write(record *identity.Record) error {
	*s.events = append(*s.events, "identity.write")
	s.active = record
	return nil
}
func (s *fakeIdentityStore) PromotePending(record *identity.Record, connector string, realm *string) (*identity.Record, error) {
	*s.events = append(*s.events, "identity.promote")
	copy := *record
	copy.ConnectorID, copy.RealmID = &connector, realm
	s.active = &copy
	return &copy, nil
}
func (s *fakeIdentityStore) RemovePending(string, *string) error {
	*s.events = append(*s.events, "identity.remove-pending")
	s.pending = nil
	return nil
}

type fakeCredentialStore struct {
	record *credentials.CredentialRecord
	events *[]string
}

func (s *fakeCredentialStore) Read() (*credentials.CredentialRecord, error) { return s.record, nil }
func (s *fakeCredentialStore) Write(record credentials.CredentialRecord) error {
	*s.events = append(*s.events, "credentials.write")
	s.record = &record
	return nil
}

func TestNewDeviceEnrollmentUsesWireContractAndPersistenceOrder(t *testing.T) {
	var calls []string
	var candidate *identity.Record
	var signature string
	var waitSeconds []int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		switch r.URL.Path {
		case "/v1/device-enrollments":
			calls = append(calls, r.URL.Path)
			if body["mode"] != string(ModeNew) || body["key_id"] != candidate.KeyID || body["public_key"] != candidate.PublicKey {
				t.Fatalf("unexpected NEW request: %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": "enroll-1", "mode": "NEW", "key_id": candidate.KeyID, "challenge": "challenge", "device_code": "device", "verification_uri": "https://verify", "expires_in": 5, "interval": 60})
		case "/v1/device-enrollments/proof":
			calls = append(calls, r.URL.Path)
			if body["device_code"] != "device" || body["signature"] == "" {
				t.Fatalf("unexpected proof request: %#v", body)
			}
			signature = body["signature"].(string)
			userCode := "ABCD"
			_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": "enroll-1", "mode": "NEW", "key_id": candidate.KeyID, "challenge": "challenge", "device_code": "device", "user_code": userCode, "verification_uri": "https://verify", "expires_in": 5, "interval": 60})
		case "/v1/device-enrollments/token":
			waitSeconds = append(waitSeconds, int(body["wait_seconds"].(float64)))
			if len(waitSeconds) == 1 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			calls = append(calls, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "authorized", "connector_id": "connector-new", "tunnel_id": "tunnel-new", "token_type": "Bearer", "access_token": "secret", "realm_id": "realm"})
		default:
			http.NotFound(w, r)
		}
	})
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("sandbox does not permit loopback listeners: %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	defer server.Close()

	events := []string{}
	var output bytes.Buffer
	var verification Verification
	ids := &fakeIdentityStore{events: &events}
	candidate, _ = identity.Generate(server.URL)
	ids.pending = candidate
	creds := &fakeCredentialStore{events: &events}
	service := NewService(model.Config{Mux: model.MuxConfig{Endpoint: server.URL}, Device: model.DeviceConfig{Name: "test", Description: "device"}}, ids, creds, NewClient(server.URL, server.Client()))
	got, err := service.Enroll(context.Background(), Options{
		NewDevice: true,
		Output:    &output,
		OnVerification: func(got Verification) error {
			verification = got
			if !reflect.DeepEqual(calls, []string{"/v1/device-enrollments", "/v1/device-enrollments/proof"}) {
				t.Fatalf("verification callback ran after token polling: %v", calls)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ConnectorID != "connector-new" || got.AccessToken != "secret" {
		t.Fatalf("unexpected credentials: %#v", got)
	}
	if !reflect.DeepEqual(waitSeconds, []int{30, 30}) {
		t.Fatalf("wait_seconds was not clamped: %v", waitSeconds)
	}
	if !reflect.DeepEqual(events, []string{"credentials.write", "identity.promote", "identity.remove-pending"}) {
		t.Fatalf("persistence order: %v", events)
	}
	if !reflect.DeepEqual(calls, []string{"/v1/device-enrollments", "/v1/device-enrollments/proof", "/v1/device-enrollments/token"}) {
		t.Fatalf("paths: %v", calls)
	}
	if verification.Mode != ModeNew || verification.VerificationURI != "https://verify" || verification.UserCode != "ABCD" {
		t.Fatalf("verification = %#v", verification)
	}
	if got := output.String(); got != "Complete device enrollment at https://verify using code ABCD.\nDevice enrollment completed successfully.\n" {
		t.Fatalf("output = %q", got)
	}
	if strings.Contains(output.String(), "secret") {
		t.Fatal("output contains an access token")
	}
	privateKey, _ := identity.PrivateKeyFromIdentity(candidate)
	publicKey := privateKey.Public().(ed25519.PublicKey)
	decoded, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !ed25519.Verify(publicKey, identity.CanonicalEnrollmentTranscript("enroll-1", "challenge", "NEW", candidate.KeyID, server.URL, nil), decoded) {
		t.Fatal("proof signature did not verify")
	}
}

func TestWaitUsesContextWithoutSleep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := wait(ctx, time.Hour); err != context.Canceled {
		t.Fatalf("wait error = %v", err)
	}
}

func TestEnrollmentAcceptsPythonShapedProofWithDifferentEchoFields(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("sandbox does not permit loopback listeners: %v", err)
	}
	defer listener.Close()

	var candidate *identity.Record
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/device-enrollments":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enrollment_id": "enroll-1", "mode": "NEW", "key_id": "different-key",
				"challenge": "challenge", "device_code": "device", "verification_uri": "https://verify",
				"expires_in": 5, "interval": 1,
			})
		case "/v1/device-enrollments/proof":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enrollment_id": "enroll-other", "mode": "NEW", "key_id": "different-key",
				"challenge": "different-challenge", "device_code": "different-device", "user_code": "",
				"verification_uri": "https://different-verify", "expires_in": -5, "interval": 0,
			})
		case "/v1/device-enrollments/token":
			if got := r.Method; got != http.MethodPost {
				t.Fatalf("token method = %s", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "authorized", "connector_id": "connector-new", "tunnel_id": "tunnel-new",
				"token_type": "Bearer", "access_token": "secret",
			})
		default:
			http.NotFound(w, r)
		}
	})
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	defer server.Close()

	var events []string
	ids := &fakeIdentityStore{events: &events}
	candidate, err = identity.Generate(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ids.pending = candidate
	service := NewService(
		model.Config{Mux: model.MuxConfig{Endpoint: server.URL}},
		ids,
		&fakeCredentialStore{events: &events},
		NewClient(server.URL, server.Client()),
	)
	got, err := service.Enroll(context.Background(), Options{NewDevice: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "secret" || got.ConnectorID != "connector-new" {
		t.Fatalf("unexpected credentials: %#v", got)
	}
}

func TestInconsistentStateWithoutPendingIdentityFailsBeforeNetwork(t *testing.T) {
	endpoint := "http://mux"
	active, err := identity.Generate(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	activeConnector := "connector-active"
	active.ConnectorID = &activeConnector
	networkCalls := 0
	client := NewClient(endpoint, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		networkCalls++
		return nil, io.ErrUnexpectedEOF
	})})
	service := NewService(
		model.Config{Mux: model.MuxConfig{Endpoint: endpoint}},
		&fakeIdentityStore{active: active},
		&fakeCredentialStore{record: &credentials.CredentialRecord{MuxEndpoint: endpoint, ConnectorID: "connector-other", TunnelID: "tunnel", AccessToken: "secret"}},
		client,
	)

	_, err = service.Enroll(context.Background(), Options{NewDevice: true})
	if err == nil || !strings.Contains(err.Error(), "stored device identity and runtime credentials are inconsistent") {
		t.Fatalf("error = %v, want inconsistent-state error", err)
	}
	if networkCalls != 0 {
		t.Fatalf("network calls = %d, want 0", networkCalls)
	}
}

func TestEnrollmentResponseAcceptsAnyPydanticIntValues(t *testing.T) {
	var response EnrollmentResponse
	if err := json.Unmarshal([]byte(`{"enrollment_id":"enroll","mode":"NEW","key_id":"key","challenge":"challenge","device_code":"device","verification_uri":"https://verify","expires_in":-5,"interval":0}`), &response); err != nil {
		t.Fatal(err)
	}
	if response.ExpiresIn != -5 || response.Interval != 0 {
		t.Fatalf("unexpected timing values: %#v", response)
	}
}

func TestWaitTokenClampsZeroInterval(t *testing.T) {
	var waitSeconds []int
	calls := 0
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/device-enrollments/token" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		var body struct {
			WaitSeconds int `json:"wait_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		waitSeconds = append(waitSeconds, body.WaitSeconds)
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"status":"authorized","connector_id":"connector","tunnel_id":"tunnel","token_type":"Bearer","access_token":"secret"}`)),
			Header:     make(http.Header),
		}, nil
	})})

	service := &Service{Client: client}
	_, err := service.waitToken(context.Background(), EnrollmentResponse{DeviceCode: "device", ExpiresIn: 1, Interval: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(waitSeconds, []int{1, 1}) {
		t.Fatalf("wait_seconds = %v, want [1 1]", waitSeconds)
	}
}

func TestPostAcceptedEnrollmentAndProofResponsesDecode(t *testing.T) {
	response := `{"enrollment_id":"enroll","mode":"NEW","key_id":"key","challenge":"challenge","device_code":"device","verification_uri":"https://verify","expires_in":5,"interval":1}`
	for _, path := range []string{"/v1/device-enrollments", "/v1/device-enrollments/proof"} {
		t.Run(path, func(t *testing.T) {
			client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
			})})
			var got EnrollmentResponse
			if err := client.post(context.Background(), path, map[string]string{}, &got, false); err != nil {
				t.Fatal(err)
			}
			if got.EnrollmentID != "enroll" || got.Mode != ModeNew {
				t.Fatalf("decoded response = %#v", got)
			}
		})
	}
}

type unreadableBody struct {
	read bool
}

func (b *unreadableBody) Read([]byte) (int, error) {
	b.read = true
	return 0, errors.New("response body must not be decoded")
}

func (b *unreadableBody) Close() error { return nil }

func TestPostAcceptedTokenResponseSkipsBody(t *testing.T) {
	body := &unreadableBody{}
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusAccepted, Body: body, Header: make(http.Header)}, nil
	})})
	var out TokenResponse
	err := client.post(context.Background(), "/v1/device-enrollments/token", nil, &out, true)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusAccepted {
		t.Fatalf("error = %#v, want authorization-pending response", err)
	}
	if body.read {
		t.Fatal("token 202 response body was decoded")
	}
}

func TestPostStructuredErrorPreservesRetryFields(t *testing.T) {
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"RATE_LIMITED","message":"try later"}}`)),
			Header:     make(http.Header),
		}, nil
	})})
	var out TokenResponse
	err := client.post(context.Background(), "/v1/device-enrollments/token", nil, &out, true)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeRateLimited || apiErr.Message != "try later" || apiErr.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("error = %#v, want structured retry error", err)
	}
}

func TestPostStructuredErrorRequiresNestedStringCodeAndMessage(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		code       ErrorCode
		message    string
		statusCode int
	}{
		{name: "missing message", body: `{"error":{"code":"RATE_LIMITED"}}`, code: CodeRateLimited, message: "MINSH enrollment failed", statusCode: http.StatusTooManyRequests},
		{name: "non-string message", body: `{"error":{"code":"RATE_LIMITED","message":{"detail":"try later"}}}`, code: CodeRateLimited, message: "MINSH enrollment failed", statusCode: http.StatusTooManyRequests},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: test.statusCode, Body: io.NopCloser(strings.NewReader(test.body)), Header: make(http.Header)}, nil
			})})
			var out EnrollmentResponse
			err := client.post(context.Background(), "/v1/device-enrollments", nil, &out, false)
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Code != test.code || apiErr.Message != test.message || apiErr.StatusCode != test.statusCode {
				t.Fatalf("error = %#v, want nested structured error with generic message", err)
			}
		})
	}
}

func TestPostMalformedOrTrailingErrorBodyIsUnstructured(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":"RATE_LIMITED"}} trailing`,
		`{"error":{"code":123,"message":"try later"}}`,
		`{"error":{"code":null,"message":"try later"}}`,
		`{"error":{"message":"try later"}}`,
	} {
		t.Run(body, func(t *testing.T) {
			client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})})
			err := client.post(context.Background(), "/v1/device-enrollments", nil, &EnrollmentResponse{}, false)
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Code != "" || apiErr.StatusCode != http.StatusBadGateway || apiErr.Message != "MINSH enrollment HTTP status 502" {
				t.Fatalf("error = %#v, want unstructured HTTP error", err)
			}
		})
	}
}

func TestPostEmptyStructuredErrorCodeUsesGenericStableText(t *testing.T) {
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusConflict,
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"","message":"unstable detail"}}`)),
			Header:     make(http.Header),
		}, nil
	})})
	var out EnrollmentResponse
	err := client.post(context.Background(), "/v1/device-enrollments", nil, &out, false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "" || !apiErr.structured || apiErr.Error() != "MINSH enrollment failed" {
		t.Fatalf("error = %#v, want empty structured error with generic stable text", err)
	}
	if got := modeAwareError(apiErr, ModeReauth); got != apiErr {
		t.Fatalf("empty structured error was mode-mapped: %#v", got)
	}
}

func TestModeAwareErrorMapsOnlyUnstructuredFailures(t *testing.T) {
	transportErr := &Error{StatusCode: http.StatusBadGateway, Message: "MINSH enrollment HTTP status 502", Err: io.ErrUnexpectedEOF}
	got := modeAwareError(transportErr, ModeReauth)
	var apiErr *Error
	if !errors.As(got, &apiErr) || apiErr.Code != "" || apiErr.StatusCode != http.StatusBadGateway || apiErr.Error() != stableErrorMessage(CodeDeviceReauthFailed) || !errors.Is(got, io.ErrUnexpectedEOF) {
		t.Fatalf("reauth error = %#v, want stable mapped transport error", got)
	}

	structured := &Error{Code: CodeRateLimited, StatusCode: http.StatusTooManyRequests, Message: "try later", structured: true}
	if got := modeAwareError(structured, ModeNew); got != structured {
		t.Fatalf("structured error was changed: %#v", got)
	}
	if got := modeAwareError(transportErr, ModeNew).Error(); got != "MINSH enrollment request failed" {
		t.Fatalf("new-device error = %q, want stable request error", got)
	}
}

func TestPostTopLevelErrorFieldsUseStableHTTPError(t *testing.T) {
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Body:       io.NopCloser(strings.NewReader(`{"code":"RATE_LIMITED","message":"try later"}`)),
			Header:     make(http.Header),
		}, nil
	})})
	var out EnrollmentResponse
	err := client.post(context.Background(), "/v1/device-enrollments", nil, &out, false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "" || apiErr.StatusCode != http.StatusBadGateway || apiErr.Error() != "MINSH enrollment HTTP status 502" {
		t.Fatalf("error = %#v, want stable HTTP error", err)
	}
}

func TestPostUnknownStructuredErrorUsesGenericStableText(t *testing.T) {
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusConflict,
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"NEW_SERVER_CODE","message":"unstable detail"}}`)),
			Header:     make(http.Header),
		}, nil
	})})
	var out EnrollmentResponse
	err := client.post(context.Background(), "/v1/device-enrollments", nil, &out, false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != ErrorCode("NEW_SERVER_CODE") || apiErr.StatusCode != http.StatusConflict || apiErr.Error() != "MINSH enrollment failed" {
		t.Fatalf("error = %#v, want generic structured error", err)
	}
}

func TestUnknownErrorCodeHasStableText(t *testing.T) {
	err := &Error{Code: ErrorCode("NEW_SERVER_CODE"), StatusCode: http.StatusConflict, Message: "unstable detail"}
	if got := err.Error(); got != "MINSH enrollment failed" {
		t.Fatalf("Error() = %q, want generic stable text", got)
	}
}

func TestPostNonEnvelopeHTTPErrorIsStable(t *testing.T) {
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("bad gateway")), Header: make(http.Header)}, nil
	})})
	err := client.post(context.Background(), "/v1/device-enrollments", nil, &EnrollmentResponse{}, false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "" || apiErr.Message != "MINSH enrollment HTTP status 502" || apiErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("error = %#v, want stable HTTP error", err)
	}
}

func TestErrorMessagesAreStableByCode(t *testing.T) {
	tests := []struct {
		code    ErrorCode
		message string
	}{
		{CodeInvalidRequest, "MINSH rejected the enrollment request. Check client configuration and protocol compatibility."},
		{CodeRateLimited, "MINSH enrollment is rate limited. Try again later; the installation identity was preserved."},
		{CodeAlreadyPending, "An enrollment is already pending. Retry with the same installation identity."},
		{CodeEnrollmentInvalid, "MINSH enrollment is invalid or expired. Retry with the same installation identity."},
		{CodeProofInvalid, "MINSH rejected enrollment proof. Retry is bounded and uses the same installation identity."},
		{CodeDeviceReauthFailed, "Existing device could not be re-authenticated. Use --new-device for explicit recovery."},
		{CodeServerRealmChanged, "MINSH server realm changed. Local state was preserved. Use --new-device for explicit recovery."},
	}
	for _, test := range tests {
		t.Run(string(test.code), func(t *testing.T) {
			err := &Error{Code: test.code, StatusCode: http.StatusConflict, Message: "server-specific message"}
			if got := err.Error(); got != test.message {
				t.Fatalf("Error() = %q, want %q", got, test.message)
			}
			if err.Code != test.code || err.StatusCode != http.StatusConflict {
				t.Fatalf("error fields changed: %#v", err)
			}
		})
	}
}

func TestAttemptRejectsWrongMode(t *testing.T) {
	candidate, err := identity.Generate("http://mux")
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(`{"enrollment_id":"enroll","mode":"REAUTH","key_id":"key","challenge":"challenge","device_code":"device","verification_uri":"https://verify","expires_in":5,"interval":1}`)), Header: make(http.Header)}, nil
	})})
	service := &Service{Config: model.Config{Mux: model.MuxConfig{Endpoint: "http://mux"}}, Client: client}
	_, err = service.attempt(context.Background(), ModeNew, candidate, nil, nil, false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeInvalidResponse {
		t.Fatalf("error = %#v, want invalid-response error", err)
	}
}

func TestWaitTokenRejectsInvalidTokenStatus(t *testing.T) {
	candidate, err := identity.Generate("http://mux")
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"enrollment_id":"enroll","mode":"NEW","key_id":"key","challenge":"challenge","device_code":"device","verification_uri":"https://verify","expires_in":5,"interval":1}`
		if strings.HasSuffix(r.URL.Path, "/token") {
			body = `{"status":"denied"}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})})
	service := &Service{Config: model.Config{Mux: model.MuxConfig{Endpoint: "http://mux"}}, Client: client}
	_, err = service.attempt(context.Background(), ModeNew, candidate, nil, nil, false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeInvalidResponse {
		t.Fatalf("error = %#v, want invalid-token response error", err)
	}
}

func TestWaitTokenRejectsAuthorizationPendingFromOKResponse(t *testing.T) {
	client := NewClient("http://mux", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"status":"authorization_pending"}`)),
			Header:     make(http.Header),
		}, nil
	})})
	service := &Service{Client: client}
	_, err := service.waitToken(context.Background(), EnrollmentResponse{DeviceCode: "device", ExpiresIn: 1, Interval: 1})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeInvalidResponse {
		t.Fatalf("error = %#v, want invalid-token response error", err)
	}
}

func TestExpiredVerificationDoesNotStartAnotherEnrollment(t *testing.T) {
	var starts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/device-enrollments":
			starts++
			io.WriteString(w, `{"enrollment_id":"id","mode":"NEW","key_id":"key","challenge":"challenge","device_code":"device","verification_uri":"https://verify","expires_in":5,"interval":1}`)
		case "/v1/device-enrollments/proof":
			io.WriteString(w, `{"enrollment_id":"id","mode":"NEW","key_id":"key","challenge":"challenge","device_code":"device","verification_uri":"https://verify","expires_in":5,"interval":1,"user_code":"1234-5678"}`)
		case "/v1/device-enrollments/token":
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"code":"ENROLLMENT_INVALID","message":"expired"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var out bytes.Buffer
	var events []string
	ids := &fakeIdentityStore{events: &events}
	creds := &fakeCredentialStore{events: &events}
	s := NewService(model.Config{Mux: model.MuxConfig{Endpoint: server.URL}}, ids, creds, NewClient(server.URL, server.Client()))
	_, err := s.Enroll(t.Context(), Options{Output: &out})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeEnrollmentInvalid {
		t.Fatalf("expected expiration, got %v", err)
	}
	if starts != 1 || strings.Count(out.String(), "using code") != 1 || len(events) != 0 || ids.active == nil || creds.record != nil {
		t.Errorf("expected a single enrollment and no authorization, got %d attempts", starts)
	}
}
