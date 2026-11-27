package demo

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

// Only FirstCreator supplies this in the runtime. No check-then-write adapter.
type CreationOperations interface {
	Create(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.Created, error)
	Recover(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.RecoveredCreation, error)
}

type creationCommand struct {
	OrganizationID, MembershipID, RequestKey string
	Input                                    enquiries.Input
}
type creationAcknowledgement struct {
	OrganizationID string    `json:"organization_id"`
	EnquiryID      string    `json:"enquiry_id"`
	EventID        string    `json:"event_id"`
	Action         string    `json:"action"`
	Version        uint64    `json:"version"`
	At             time.Time `json:"at"`
}
type creationResponse struct {
	Acknowledgement creationAcknowledgement `json:"acknowledgement"`
	RequestID       string                  `json:"request_id"`
}

// Reject duplicate/case-alias/unknown keys, missing values and JSON repairs.
// Business validity remains the existing domain's responsibility.
func commandObject(data []byte, keys ...string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	opening, err := d.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, ErrConfiguration
	}
	values := map[string]json.RawMessage{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, ErrConfiguration
		}
		known := false
		for _, allowed := range keys {
			if allowed == key {
				known = true
			}
		}
		if !known || values[key] != nil {
			return nil, ErrConfiguration
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return nil, ErrConfiguration
		}
		values[key] = value
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || len(values) != len(keys) {
		return nil, ErrConfiguration
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, ErrConfiguration
	}
	return values, nil
}

func exactJSONUnicode(data []byte) bool {
	if !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	// encoding/json replaces lone UTF-16 surrogates; forbid that silent change.
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		for i++; i < len(data) && data[i] != '"'; i++ {
			if data[i] != '\\' {
				continue
			}
			i++
			if data[i] != 'u' {
				continue
			}
			n, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
			i += 4
			if n >= 0xdc00 && n <= 0xdfff {
				return false
			}
			if n >= 0xd800 && n <= 0xdbff {
				if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
					return false
				}
				low, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
				if err != nil || low < 0xdc00 || low > 0xdfff {
					return false
				}
				i += 6
			}
		}
	}
	return true
}

func decodeCreation(data []byte) (creationCommand, error) {
	var result creationCommand
	if !exactJSONUnicode(data) {
		return result, ErrConfiguration
	}
	outer, err := commandObject(data, "organization_id", "membership_id", "request_key", "input")
	if err != nil {
		return result, err
	}
	inner, err := commandObject(outer["input"], "contact_name", "contact_email", "destination", "traveller_count", "travel_start", "travel_end")
	if err != nil {
		return result, err
	}
	for key, target := range map[string]*string{"organization_id": &result.OrganizationID, "membership_id": &result.MembershipID, "request_key": &result.RequestKey} {
		if json.Unmarshal(outer[key], target) != nil || !validID(*target) {
			return creationCommand{}, ErrConfiguration
		}
	}
	for key, target := range map[string]*string{"contact_name": &result.Input.ContactName, "contact_email": &result.Input.ContactEmail, "destination": &result.Input.Destination, "travel_start": &result.Input.TravelStart, "travel_end": &result.Input.TravelEnd} {
		if json.Unmarshal(inner[key], target) != nil {
			return creationCommand{}, ErrConfiguration
		}
	}
	if json.Unmarshal(inner["traveller_count"], &result.Input.TravellerCount) != nil {
		return creationCommand{}, ErrConfiguration
	}
	return result, nil
}

func (h *HTTPHandler) creation(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		h.failure(w, 405, "method_not_allowed", "")
		return
	}
	if r.Header.Get("Origin") != h.sessions.origin {
		h.failure(w, 403, "request_rejected", "")
		return
	}
	if r.URL.RawQuery != "" {
		h.failure(w, 400, "invalid_request", "")
		return
	}
	token, ok := cookieToken(r)
	v, live := h.sessions.lookup(token)
	if !ok || !live {
		h.failure(w, 401, "session_required", "")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-SoftterOs-CSRF")), []byte(v.csrf)) != 1 {
		h.failure(w, 403, "request_rejected", "")
		return
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" || len(params) > 1 || (len(params) == 1 && params["charset"] != "utf-8") {
		h.failure(w, 415, "unsupported_media_type", "")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		var oversized *http.MaxBytesError
		if errors.As(err, &oversized) {
			h.failure(w, 413, "payload_too_large", "")
		} else {
			h.failure(w, 400, "invalid_request", "")
		}
		return
	}
	command, err := decodeCreation(data)
	if err != nil {
		h.failure(w, 400, "invalid_request", "")
		return
	}
	ctx, finish, requestID, err := h.sessions.bind(r.Context(), token, v.csrf, command.OrganizationID, command.MembershipID)
	if err != nil {
		h.failure(w, 403, "creation_denied", "")
		return
	}
	defer finish()
	request := enquirypg.CreationRequest{ActorID: h.sessions.profiles[v.profile].ActorID, OrganizationID: command.OrganizationID, MembershipID: command.MembershipID, RequestID: requestID}
	recovery := r.URL.Path == "/api/enquiries/creation-outcome"
	var ack creationAcknowledgement
	status := 201
	if recovery {
		var result enquirypg.RecoveredCreation
		result, err = h.creator.Recover(ctx, request, command.RequestKey, command.Input)
		ack = creationAcknowledgement{result.OrganizationID, result.EnquiryID, result.EventID, result.Action, result.Version, result.At}
		status = 200
	} else {
		var result enquirypg.Created
		result, err = h.creator.Create(ctx, request, command.RequestKey, command.Input)
		ack = creationAcknowledgement{result.Audit.OrganizationID, result.Audit.EnquiryID, result.EventID, result.Audit.Action, result.Enquiry.Version(), result.Audit.At}
	}
	if err != nil {
		status, code := creationError(err, recovery)
		if h.diagnostic != nil {
			h.diagnostic(code, requestID)
		}
		h.failure(w, status, code, requestID)
		return
	}
	// A confirmed creation must never be downgraded by a later session/context
	// check. Losing delivery is uncertainty at the client, not a server rollback.
	h.json(w, status, creationResponse{ack, requestID})
}

func creationError(err error, recovery bool) (int, string) {
	if errors.Is(err, pg.ErrCommitUnknown) || errors.Is(err, pg.ErrCleanup) {
		if recovery {
			return 503, "recovery_failed"
		}
		return 503, "creation_outcome_unknown"
	}
	if errors.Is(err, authz.ErrUnauthorized) {
		return 403, "creation_denied"
	}
	if errors.Is(err, enquiries.ErrInvalidInput) {
		return 422, "invalid_enquiry"
	}
	if recovery {
		switch {
		case errors.Is(err, enquirypg.ErrCreationUnconfirmed):
			return 409, "creation_unconfirmed"
		case errors.Is(err, enquirypg.ErrCreationMismatch):
			return 409, "creation_mismatch"
		case errors.Is(err, enquirypg.ErrStored):
			return 500, "creation_receipt_invalid"
		default:
			return 503, "recovery_failed"
		}
	}
	if errors.Is(err, enquirypg.ErrDuplicateCreation) {
		return 409, "creation_request_used"
	}
	// These existing FirstCreator/WithTx outcomes are before commit or confirmed
	// rollback, but only after excluding unresolved cleanup/commit above.
	for _, known := range []error{enquirypg.ErrStorage, enquirypg.ErrCreationUnavailable, enquirypg.ErrCreateConfiguration, enquirypg.ErrCreationConfiguration, enquirypg.ErrSelector, enquiries.ErrInvalidID, application.ErrIdentifierGeneration, application.ErrConfiguration, pg.ErrConfig, pg.ErrScope, pg.ErrUnavailable, pg.ErrTransaction, pg.ErrCommitRejected, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return 503, "creation_failed"
		}
	}
	return 503, "creation_outcome_unknown"
}
