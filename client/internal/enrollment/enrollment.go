// Package enrollment implements the device enrollment lifecycle used by MINSH.
package enrollment

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"minsh/client/internal/credentials"
	"minsh/client/internal/identity"
	"minsh/client/internal/model"
)

type Mode string

const (
	ModeNew    Mode = "NEW"
	ModeReauth Mode = "REAUTH"
)

type State string

const (
	StateFresh        State = "FRESH"
	StateUnbound      State = "UNBOUND_IDENTITY"
	StateNewPending   State = "NEW_PENDING"
	StateBoundNoCreds State = "BOUND_NO_CREDS"
	StateActive       State = "ACTIVE"
	StateCredsOnly    State = "CREDS_ONLY"
	StateInconsistent State = "INCONSISTENT"
)

type Records struct {
	Identity    *identity.Record
	Credentials *credentials.CredentialRecord
	Pending     *identity.Record
}

func ResolveState(records Records) State {
	if records.Pending != nil {
		if records.Identity != nil && records.Credentials != nil && records.Identity.ConnectorID != nil &&
			*records.Identity.ConnectorID == records.Credentials.ConnectorID && realmsAgree(records.Identity.RealmID, records.Credentials.RealmID) {
			return StateActive
		}
		return StateNewPending
	}
	if records.Identity == nil && records.Credentials == nil {
		return StateFresh
	}
	if records.Identity == nil {
		return StateCredsOnly
	}
	if records.Identity.ConnectorID == nil {
		return StateUnbound
	}
	if records.Credentials == nil {
		return StateBoundNoCreds
	}
	if *records.Identity.ConnectorID != records.Credentials.ConnectorID || !realmsAgree(records.Identity.RealmID, records.Credentials.RealmID) {
		return StateInconsistent
	}
	return StateActive
}

type ErrorCode string

const (
	CodeInvalidRequest     ErrorCode = "INVALID_REQUEST"
	CodeRateLimited        ErrorCode = "RATE_LIMITED"
	CodeAlreadyPending     ErrorCode = "ENROLLMENT_ALREADY_PENDING"
	CodeEnrollmentInvalid  ErrorCode = "ENROLLMENT_INVALID"
	CodeProofInvalid       ErrorCode = "ENROLLMENT_PROOF_INVALID"
	CodeDeviceReauthFailed ErrorCode = "DEVICE_REAUTH_FAILED"
	CodeServerRealmChanged ErrorCode = "SERVER_REALM_CHANGED"
	CodeInvalidResponse    ErrorCode = "INVALID_RESPONSE"
)

type Error struct {
	Code       ErrorCode
	StatusCode int
	Message    string
	Err        error
	structured bool
}

func (e *Error) Error() string {
	if message := stableErrorMessage(e.Code); message != "" {
		return message
	}
	if e.structured {
		return "MINSH enrollment failed"
	}
	if e.Code != "" {
		return "MINSH enrollment failed"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Code)
}
func (e *Error) Unwrap() error { return e.Err }

func stableErrorMessage(code ErrorCode) string {
	switch code {
	case CodeInvalidRequest:
		return "MINSH rejected the enrollment request. Check client configuration and protocol compatibility."
	case CodeRateLimited:
		return "MINSH enrollment is rate limited. Try again later; the installation identity was preserved."
	case CodeAlreadyPending:
		return "An enrollment is already pending. Retry with the same installation identity."
	case CodeEnrollmentInvalid:
		return "MINSH enrollment is invalid or expired. Retry with the same installation identity."
	case CodeProofInvalid:
		return "MINSH rejected enrollment proof. Retry is bounded and uses the same installation identity."
	case CodeDeviceReauthFailed:
		return "Existing device could not be re-authenticated. Use --new-device for explicit recovery."
	case CodeServerRealmChanged:
		return "MINSH server realm changed. Local state was preserved. Use --new-device for explicit recovery."
	default:
		return ""
	}
}

type EnrollmentResponse struct {
	EnrollmentID    string  `json:"enrollment_id"`
	Mode            Mode    `json:"mode"`
	ConnectorID     *string `json:"connector_id"`
	TunnelID        *string `json:"tunnel_id"`
	RealmID         *string `json:"realm_id,omitempty"`
	KeyID           string  `json:"key_id"`
	Challenge       string  `json:"challenge"`
	DeviceCode      string  `json:"device_code"`
	UserCode        *string `json:"user_code,omitempty"`
	VerificationURI string  `json:"verification_uri"`
	ExpiresIn       int     `json:"expires_in"`
	Interval        int     `json:"interval"`
}

func (r *EnrollmentResponse) UnmarshalJSON(data []byte) error {
	type response EnrollmentResponse
	var required struct {
		EnrollmentID    *string `json:"enrollment_id"`
		Mode            *Mode   `json:"mode"`
		KeyID           *string `json:"key_id"`
		Challenge       *string `json:"challenge"`
		DeviceCode      *string `json:"device_code"`
		VerificationURI *string `json:"verification_uri"`
		ExpiresIn       *int    `json:"expires_in"`
		Interval        *int    `json:"interval"`
	}
	if err := json.Unmarshal(data, &required); err != nil {
		return err
	}
	if required.EnrollmentID == nil || required.Mode == nil || required.KeyID == nil ||
		required.Challenge == nil || required.DeviceCode == nil || required.VerificationURI == nil ||
		required.ExpiresIn == nil || required.Interval == nil {
		return errors.New("MINSH returned an incomplete enrollment response")
	}
	if *required.Mode != ModeNew && *required.Mode != ModeReauth {
		return fmt.Errorf("MINSH returned an invalid enrollment mode %q", *required.Mode)
	}
	var decoded response
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = EnrollmentResponse(decoded)
	return nil
}

type TokenResponse struct {
	Status      string  `json:"status"`
	ConnectorID string  `json:"connector_id"`
	TunnelID    string  `json:"tunnel_id"`
	TokenType   string  `json:"token_type"`
	AccessToken string  `json:"access_token"`
	RealmID     *string `json:"realm_id,omitempty"`
}

type Client struct {
	Endpoint   string
	HTTPClient *http.Client
}

func NewClient(endpoint string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 45 * time.Second}
	}
	// Never forward a private device code to a redirect target.
	restricted := *httpClient
	restricted.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{Endpoint: strings.TrimRight(endpoint, "/"), HTTPClient: &restricted}
}

func (c *Client) post(ctx context.Context, path string, payload any, out any, allowEmptyAccepted bool) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return &Error{Message: "marshal enrollment request", Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+path, strings.NewReader(string(body)))
	if err != nil {
		return &Error{Message: "create enrollment request", Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return &Error{Message: "enrollment request failed", Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 65536))
		var envelope struct {
			Error json.RawMessage `json:"error"`
		}
		if readErr == nil && json.Unmarshal(body, &envelope) == nil && envelope.Error != nil {
			var nested struct {
				Code    json.RawMessage `json:"code"`
				Message json.RawMessage `json:"message"`
			}
			if json.Unmarshal(envelope.Error, &nested) == nil {
				var code *string
				var message *string
				if json.Unmarshal(nested.Code, &code) == nil && code != nil && json.Unmarshal(nested.Message, &message) == nil {
					if message == nil {
						message = stringPtr("MINSH enrollment failed")
					}
					return &Error{Code: ErrorCode(*code), StatusCode: resp.StatusCode, Message: *message, structured: true}
				}
				if json.Unmarshal(nested.Code, &code) == nil && code != nil {
					message := "MINSH enrollment failed"
					return &Error{Code: ErrorCode(*code), StatusCode: resp.StatusCode, Message: message, structured: true}
				}
			}
		}
		return &Error{Message: fmt.Sprintf("MINSH enrollment HTTP status %d", resp.StatusCode), StatusCode: resp.StatusCode}
	}
	if resp.StatusCode == http.StatusAccepted && allowEmptyAccepted {
		return &Error{StatusCode: resp.StatusCode}
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return &Error{Code: CodeInvalidResponse, Message: "MINSH returned invalid enrollment JSON", Err: err}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &Error{Code: CodeInvalidResponse, Message: "MINSH returned invalid enrollment JSON", Err: err}
	}
	return nil
}

type IdentityStore interface {
	Read() (*identity.Record, error)
	ReadPending(string) (*identity.Record, error)
	GetOrCreate(string) (*identity.Record, error)
	GetOrCreatePending(string) (*identity.Record, error)
	Write(*identity.Record) error
	PromotePending(*identity.Record, string, *string) (*identity.Record, error)
	RemovePending(string, *string) error
}

type CredentialStore interface {
	Read() (*credentials.CredentialRecord, error)
	Write(credentials.CredentialRecord) error
}

type Service struct {
	Config      model.Config
	Identity    IdentityStore
	Credentials CredentialStore
	Client      *Client
	MaxAttempts int
	RetryDelay  time.Duration
}

type Options struct {
	NewDevice      bool
	Output         io.Writer
	OnVerification func(Verification) error
}

type Verification struct {
	Mode            Mode
	VerificationURI string
	UserCode        string
}

func NewService(config model.Config, ids IdentityStore, creds CredentialStore, client *Client) *Service {
	return &Service{Config: config, Identity: ids, Credentials: creds, Client: client, MaxAttempts: 3, RetryDelay: 100 * time.Millisecond}
}

func (s *Service) Enroll(ctx context.Context, options Options) (credentials.CredentialRecord, error) {
	if s.Identity == nil || s.Credentials == nil || s.Client == nil {
		return credentials.CredentialRecord{}, errors.New("enrollment service is incomplete")
	}
	endpoint := s.Config.Mux.Endpoint
	active, err := s.Identity.Read()
	if err != nil {
		return credentials.CredentialRecord{}, err
	}
	stored, err := s.Credentials.Read()
	if err != nil {
		return credentials.CredentialRecord{}, err
	}
	pending, err := s.Identity.ReadPending(endpoint)
	if err != nil {
		return credentials.CredentialRecord{}, err
	}
	if err := validateRecords(endpoint, active, stored, pending, options.NewDevice); err != nil {
		return credentials.CredentialRecord{}, err
	}

	mode := ModeNew
	var candidate *identity.Record
	if options.NewDevice {
		candidate = pending
		if candidate == nil {
			candidate, err = s.Identity.GetOrCreatePending(endpoint)
		}
	} else if active != nil && active.ConnectorID != nil {
		if ResolveState(Records{Identity: active, Credentials: stored, Pending: pending}) == StateNewPending {
			return credentials.CredentialRecord{}, errors.New("a pending new-device enrollment exists; use explicit new-device recovery")
		}
		mode, candidate = ModeReauth, active
	} else if pending != nil {
		return credentials.CredentialRecord{}, errors.New("a pending new-device enrollment exists; use explicit new-device recovery")
	} else if active != nil {
		candidate = active
	} else {
		candidate, err = s.Identity.GetOrCreate(endpoint)
	}
	if err != nil {
		return credentials.CredentialRecord{}, err
	}
	if candidate == nil {
		return credentials.CredentialRecord{}, errors.New("enrollment identity is missing")
	}

	attempts := s.MaxAttempts
	if attempts <= 0 {
		attempts = 3
	}
	delay := s.RetryDelay
	if delay <= 0 {
		delay = 100 * time.Millisecond
	}
	// Once a verification code is issued, only poll that enrollment.
	// A replacement code requires an explicit login with the same identity.
	issued := false
	notify := options.OnVerification
	options.OnVerification = func(v Verification) error {
		issued = true
		if notify != nil {
			return notify(v)
		}
		return nil
	}
	for attempt := 0; attempt < attempts; attempt++ {
		result, runErr := s.attemptWithOptions(ctx, mode, candidate, active, stored, options)
		if runErr == nil {
			if options.Output != nil {
				if _, err := fmt.Fprintln(options.Output, "Device enrollment completed successfully."); err != nil {
					return credentials.CredentialRecord{}, err
				}
			}
			return result, nil
		}
		runErr = modeAwareError(runErr, mode)
		var enrollmentErr *Error
		if issued || !errors.As(runErr, &enrollmentErr) || !recoverable(enrollmentErr.Code) || attempt+1 == attempts {
			return credentials.CredentialRecord{}, runErr
		}
		if err := wait(ctx, delay*time.Duration(1<<attempt)); err != nil {
			return credentials.CredentialRecord{}, err
		}
	}
	return credentials.CredentialRecord{}, errors.New("enrollment retry limit reached")
}

func modeAwareError(err error, mode Mode) error {
	var enrollmentErr *Error
	if !errors.As(err, &enrollmentErr) || enrollmentErr.structured || enrollmentErr.Code != "" {
		return err
	}
	message := "MINSH enrollment request failed"
	if mode == ModeReauth {
		message = stableErrorMessage(CodeDeviceReauthFailed)
	}
	return &Error{StatusCode: enrollmentErr.StatusCode, Message: message, Err: enrollmentErr.Err}
}

func (s *Service) attempt(ctx context.Context, mode Mode, candidate, active *identity.Record, stored *credentials.CredentialRecord, newDevice bool) (credentials.CredentialRecord, error) {
	return s.attemptWithOptions(ctx, mode, candidate, active, stored, Options{NewDevice: newDevice})
}

func (s *Service) attemptWithOptions(ctx context.Context, mode Mode, candidate, active *identity.Record, stored *credentials.CredentialRecord, options Options) (credentials.CredentialRecord, error) {
	newDevice := options.NewDevice
	privateKey, err := identity.PrivateKeyFromIdentity(candidate)
	if err != nil {
		return credentials.CredentialRecord{}, err
	}
	request := map[string]any{"mode": mode, "key_id": candidate.KeyID}
	expectedConnector := ""
	if mode == ModeNew {
		request["public_key"] = candidate.PublicKey
		request["device"] = map[string]string{"name": s.Config.Device.Name, "description": s.Config.Device.Description}
	} else {
		expectedConnector = *candidate.ConnectorID
		request["connector_id"] = expectedConnector
		if candidate.RealmID != nil {
			request["expected_realm_id"] = *candidate.RealmID
		}
	}
	var enrollment EnrollmentResponse
	if err := s.Client.post(ctx, "/v1/device-enrollments", request, &enrollment, false); err != nil {
		return credentials.CredentialRecord{}, err
	}
	if enrollment.Mode != mode || enrollment.EnrollmentID == "" || enrollment.Challenge == "" || enrollment.DeviceCode == "" || enrollment.VerificationURI == "" {
		return credentials.CredentialRecord{}, &Error{Code: CodeInvalidResponse, Message: "MINSH returned an invalid enrollment response"}
	}
	if !serverRealmAgrees(candidate.RealmID, enrollment.RealmID) {
		return credentials.CredentialRecord{}, &Error{Code: CodeServerRealmChanged, Message: "MINSH returned a different control-plane realm"}
	}
	transcript := identity.CanonicalEnrollmentTranscript(enrollment.EnrollmentID, enrollment.Challenge, string(mode), enrollment.KeyID, s.Config.Mux.Endpoint, stringPtr(expectedConnector))
	if mode == ModeNew {
		transcript = identity.CanonicalEnrollmentTranscript(enrollment.EnrollmentID, enrollment.Challenge, string(mode), enrollment.KeyID, s.Config.Mux.Endpoint, nil)
	}
	var proof EnrollmentResponse
	proofPayload := map[string]string{"device_code": enrollment.DeviceCode, "signature": identity.EncodeBytes(ed25519.Sign(privateKey, transcript))}
	if err := s.Client.post(ctx, "/v1/device-enrollments/proof", proofPayload, &proof, false); err != nil {
		return credentials.CredentialRecord{}, err
	}
	if proof.Mode != mode || proof.UserCode == nil || !serverRealmAgrees(enrollment.RealmID, proof.RealmID) {
		return credentials.CredentialRecord{}, &Error{Code: CodeInvalidResponse, Message: "MINSH returned an invalid enrollment proof response"}
	}
	verification := Verification{Mode: mode, VerificationURI: proof.VerificationURI, UserCode: *proof.UserCode}
	if options.OnVerification != nil {
		if err := options.OnVerification(verification); err != nil {
			return credentials.CredentialRecord{}, err
		}
	}
	if options.Output != nil {
		if _, err := fmt.Fprintf(options.Output, "Complete device enrollment at %s using code %s.\n", verification.VerificationURI, verification.UserCode); err != nil {
			return credentials.CredentialRecord{}, err
		}
	}
	if mode == ModeReauth && (proof.ConnectorID == nil || *proof.ConnectorID != expectedConnector) {
		return credentials.CredentialRecord{}, errors.New("MINSH returned an unexpected existing device identity")
	}
	// The proof response may echo fields with different or stale values. The
	// authorization lifetime and polling interval come from the original
	// enrollment response, which is the source of truth for this device code.
	token, err := s.waitToken(ctx, enrollment)
	if err != nil {
		return credentials.CredentialRecord{}, err
	}
	if token.Status != "authorized" || token.TokenType != "Bearer" || token.ConnectorID == "" || token.TunnelID == "" || token.AccessToken == "" {
		return credentials.CredentialRecord{}, &Error{Code: CodeInvalidResponse, Message: "MINSH returned incomplete tunnel credentials"}
	}
	if mode == ModeReauth && (token.ConnectorID != expectedConnector || stored != nil && stored.TunnelID != "" && token.TunnelID != stored.TunnelID) {
		return credentials.CredentialRecord{}, errors.New("MINSH returned an unexpected existing device identity")
	}
	if newDevice && active != nil && active.ConnectorID != nil && candidate.KeyID != active.KeyID && token.ConnectorID == *active.ConnectorID {
		return credentials.CredentialRecord{}, errors.New("MINSH reused the old device identity for a new enrollment")
	}
	if !serverRealmAgrees(proof.RealmID, token.RealmID) {
		return credentials.CredentialRecord{}, &Error{Code: CodeServerRealmChanged, Message: "MINSH returned a different control-plane realm"}
	}
	realm := firstRealm(token.RealmID, proof.RealmID, enrollment.RealmID, candidate.RealmID)
	newCredentials := credentials.CredentialRecord{MuxEndpoint: s.Config.Mux.Endpoint, ConnectorID: token.ConnectorID, TunnelID: token.TunnelID, AccessToken: token.AccessToken, RealmID: realm}
	if newDevice {
		if err := s.Credentials.Write(newCredentials); err != nil {
			return credentials.CredentialRecord{}, err
		}
		if _, err := s.Identity.PromotePending(candidate, token.ConnectorID, realm); err != nil {
			return credentials.CredentialRecord{}, err
		}
		if err := s.Identity.RemovePending(s.Config.Mux.Endpoint, &candidate.KeyID); err != nil {
			return credentials.CredentialRecord{}, err
		}
	} else {
		promoted := *candidate
		promoted.ConnectorID, promoted.RealmID = stringPtr(token.ConnectorID), realm
		if err := s.Identity.Write(&promoted); err != nil {
			return credentials.CredentialRecord{}, err
		}
		if err := s.Credentials.Write(newCredentials); err != nil {
			return credentials.CredentialRecord{}, err
		}
	}
	return newCredentials, nil
}

func (s *Service) waitToken(ctx context.Context, enrollment EnrollmentResponse) (TokenResponse, error) {
	deadline := time.Now().Add(time.Duration(enrollment.ExpiresIn) * time.Second)
	for time.Now().Before(deadline) {
		waitSeconds := enrollment.Interval
		if waitSeconds < 1 {
			waitSeconds = 1
		}
		if waitSeconds > 30 {
			waitSeconds = 30
		}
		var token TokenResponse
		err := s.Client.post(ctx, "/v1/device-enrollments/token", map[string]any{"device_code": enrollment.DeviceCode, "wait_seconds": waitSeconds}, &token, true)
		if err != nil {
			var apiErr *Error
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusAccepted {
				continue
			}
			return TokenResponse{}, err
		}
		if token.Status != "authorized" {
			return TokenResponse{}, &Error{Code: CodeInvalidResponse, Message: "MINSH returned an invalid token response"}
		}
		return token, nil
	}
	return TokenResponse{}, errors.New("device authorization timed out")
}

func validateRecords(endpoint string, active *identity.Record, stored *credentials.CredentialRecord, pending *identity.Record, newDevice bool) error {
	if active != nil && active.MuxEndpoint != endpoint {
		return errors.New("stored device identity belongs to another MINSH endpoint")
	}
	if stored != nil && stored.MuxEndpoint != endpoint {
		return errors.New("stored credentials belong to another MINSH endpoint")
	}
	if stored != nil && active == nil && !newDevice {
		return errors.New("runtime credentials exist but device identity is missing; use explicit new-device recovery")
	}
	if active != nil && stored != nil && (active.ConnectorID == nil || *active.ConnectorID != stored.ConnectorID || !realmsAgree(active.RealmID, stored.RealmID)) && (!newDevice || pending == nil) {
		return errors.New("stored device identity and runtime credentials are inconsistent")
	}
	return nil
}

func recoverable(code ErrorCode) bool {
	return code == CodeRateLimited || code == CodeAlreadyPending || code == CodeEnrollmentInvalid || code == CodeProofInvalid
}

func wait(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func stringPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
func firstRealm(values ...*string) *string {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}
func realmsAgree(a, b *string) bool { return a == nil || b == nil || *a == *b }

func serverRealmAgrees(expected, actual *string) bool {
	return expected == nil || actual != nil && *expected == *actual
}
