package demo

import (
	"context"
	"crypto/subtle"
	"io"
	"net/http"
	"net/url"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
)

// The runtime injects AssignedReader directly. This adapter grants no authority.
type AssignedEnquiryReader interface {
	GetEnquiry(context.Context, application.ReadRequest, string) (application.EnquiryDetails, error)
}

type assignedResponse struct {
	Summary   itemView `json:"summary"`
	RequestID string   `json:"request_id"`
}

func assignedSelectors(r *http.Request) (string, string, string, error) {
	// Reject framed bodies before reading or invoking the application. The
	// one-byte check also rejects a nonempty reader with a false zero length.
	if len(r.URL.RawQuery) > 1024 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return "", "", "", ErrConfiguration
	}
	if r.Body != nil && r.Body != http.NoBody {
		data, err := io.ReadAll(io.LimitReader(r.Body, 1))
		if err != nil || len(data) != 0 {
			return "", "", "", ErrConfiguration
		}
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 3 {
		return "", "", "", ErrConfiguration
	}
	for key, values := range values {
		if (key != "organization_id" && key != "membership_id" && key != "enquiry_id") || len(values) != 1 || !validID(values[0]) {
			return "", "", "", ErrConfiguration
		}
	}
	return values.Get("organization_id"), values.Get("membership_id"), values.Get("enquiry_id"), nil
}

func (h *HTTPHandler) assignedSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.failure(w, 405, "method_not_allowed", "")
		return
	}
	token, cookieOK := cookieToken(r)
	v, live := h.sessions.lookup(token)
	if !cookieOK || !live {
		h.failure(w, 401, "session_required", "")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-SoftterOs-CSRF")), []byte(v.csrf)) != 1 {
		h.failure(w, 403, "request_rejected", "")
		return
	}
	org, member, id, err := assignedSelectors(r)
	if err != nil {
		h.failure(w, 400, "invalid_request", "")
		return
	}
	profile := h.sessions.profiles[v.profile]
	allowed := false
	for _, scope := range profile.Scopes {
		if scope.OrganizationID == org && scope.MembershipID == member {
			allowed = true
		}
	}
	if !allowed {
		h.failure(w, 404, "enquiry_unavailable", "")
		return
	}
	ctx, finish, requestID, err := h.sessions.bind(r.Context(), token, v.csrf, org, member)
	if err != nil {
		if _, live := h.sessions.lookup(token); !live {
			h.failure(w, 401, "session_required", "")
		} else {
			h.failure(w, 503, "enquiry_read_failed", "")
		}
		return
	}
	defer finish()
	result, err := h.assigned.GetEnquiry(ctx, application.ReadRequest{ActorID: profile.ActorID, OrganizationID: org, MembershipID: member, RequestID: requestID}, id)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		status, code := 503, "enquiry_read_failed"
		// Only exact, pure unavailable/selector errors get non-operational codes.
		// Joined cleanup/completion failures must never become a denial.
		if err == application.ErrEnquiryUnavailable {
			status, code = 404, "enquiry_unavailable"
		} else if err == application.ErrInvalidEnquiryID {
			status, code = 400, "invalid_request"
		}
		if h.diagnostic != nil {
			h.diagnostic(code, requestID)
		}
		h.failure(w, status, code, requestID)
		return
	}
	if _, live := h.sessions.lookup(token); !live {
		h.failure(w, 401, "session_required", requestID)
		return
	}
	out := itemView{EnquiryID: result.EnquiryID, State: string(result.State), Version: result.Version, Destination: result.Destination, TravellerCount: result.TravellerCount}
	if result.TravelStart != "" {
		start, end := result.TravelStart, result.TravelEnd
		out.TravelStart, out.TravelEnd = &start, &end
	}
	h.json(w, 200, assignedResponse{Summary: out, RequestID: requestID})
}
