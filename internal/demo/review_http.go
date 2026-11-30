package demo

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

// The runtime supplies ReviewStarter directly; this adapter confers no grants.
type ReviewOperations interface {
	StartReview(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error)
	Recover(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error)
}

type reviewCommand struct {
	OrganizationID, MembershipID, EnquiryID, RequestKey string
	ExpectedVersion                                     uint64
}
type reviewAcknowledgement struct {
	OrganizationID       string          `json:"organization_id"`
	EnquiryID            string          `json:"enquiry_id"`
	EventID              string          `json:"event_id"`
	State                enquiries.State `json:"state"`
	Version              uint64          `json:"version"`
	AssigneeMembershipID string          `json:"assignee_membership_id"`
	At                   time.Time       `json:"at"`
}
type reviewResponse struct {
	Acknowledgement reviewAcknowledgement `json:"acknowledgement"`
	RequestID       string                `json:"request_id"`
}

func decodeReview(data []byte) (reviewCommand, error) {
	var c reviewCommand
	if !exactJSONUnicode(data) {
		return c, ErrConfiguration
	}
	v, err := commandObject(data, "organization_id", "membership_id", "enquiry_id", "expected_version", "request_key")
	if err != nil {
		return c, err
	}
	for key, target := range map[string]*string{"organization_id": &c.OrganizationID, "membership_id": &c.MembershipID, "enquiry_id": &c.EnquiryID, "request_key": &c.RequestKey} {
		if json.Unmarshal(v[key], target) != nil || !validID(*target) {
			return reviewCommand{}, ErrConfiguration
		}
	}
	if json.Unmarshal(v["expected_version"], &c.ExpectedVersion) != nil || c.ExpectedVersion != 1 {
		return reviewCommand{}, ErrConfiguration
	}
	return c, nil
}

func (h *HTTPHandler) review(w http.ResponseWriter, r *http.Request) {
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
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		var oversized *http.MaxBytesError
		if errors.As(err, &oversized) {
			h.failure(w, 413, "payload_too_large", "")
		} else {
			h.failure(w, 400, "invalid_request", "")
		}
		return
	}
	c, err := decodeReview(data)
	if err != nil {
		h.failure(w, 400, "invalid_request", "")
		return
	}
	ctx, finish, requestID, err := h.sessions.bind(r.Context(), token, v.csrf, c.OrganizationID, c.MembershipID)
	if err != nil {
		h.failure(w, 403, "review_denied", "")
		return
	}
	defer finish()
	request := enquirypg.ReviewRequest{ActorID: h.sessions.profiles[v.profile].ActorID, OrganizationID: c.OrganizationID, MembershipID: c.MembershipID, RequestID: requestID}
	recovery := r.URL.Path == "/api/enquiries/start-review-outcome"
	var result enquirypg.StartedReview
	if recovery {
		result, err = h.reviewer.Recover(ctx, request, c.EnquiryID, c.ExpectedVersion, c.RequestKey)
	} else {
		result, err = h.reviewer.StartReview(ctx, request, c.EnquiryID, c.ExpectedVersion, c.RequestKey)
	}
	if err != nil {
		status, code := reviewError(err, recovery)
		if h.diagnostic != nil {
			h.diagnostic(code, requestID)
		}
		h.failure(w, status, code, requestID)
		return
	}
	// A confirmed commit remains confirmed even if this response cannot be delivered.
	h.json(w, 200, reviewResponse{reviewAcknowledgement{result.OrganizationID, result.EnquiryID, result.EventID, result.State, result.Version, result.AssigneeMembershipID, result.At}, requestID})
}

func reviewError(err error, recovery bool) (int, string) {
	if errors.Is(err, pg.ErrCommitUnknown) || errors.Is(err, pg.ErrCleanup) {
		if recovery {
			return 503, "review_recovery_failed"
		}
		return 503, "review_outcome_unknown"
	}
	if errors.Is(err, authz.ErrTransitionUnauthorized) || errors.Is(err, authz.ErrUnauthorized) {
		return 403, "review_denied"
	}
	if errors.Is(err, enquirypg.ErrSelector) {
		return 400, "invalid_request"
	}
	if recovery {
		switch {
		case errors.Is(err, enquirypg.ErrReviewUnconfirmed):
			return 409, "review_unconfirmed"
		case errors.Is(err, enquirypg.ErrReviewMismatch):
			return 409, "review_mismatch"
		case errors.Is(err, enquirypg.ErrStored):
			return 500, "review_receipt_invalid"
		default:
			return 503, "review_recovery_failed"
		}
	}
	if errors.Is(err, enquirypg.ErrDuplicateReview) {
		return 409, "review_request_used"
	}
	if errors.Is(err, enquiries.ErrVersionConflict) || errors.Is(err, enquiries.ErrInvalidTransition) {
		return 409, "review_conflict"
	}
	// Only known pre-commit/confirmed-rollback outcomes, after excluding uncertainty.
	for _, known := range []error{enquirypg.ErrStorage, enquirypg.ErrStored, enquirypg.ErrReviewConfiguration, enquirypg.ErrReviewAuthorityUnavailable, enquiries.ErrInvalidID, pg.ErrConfig, pg.ErrScope, pg.ErrUnavailable, pg.ErrTransaction, pg.ErrCommitRejected, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return 503, "review_failed"
		}
	}
	return 503, "review_outcome_unknown"
}
