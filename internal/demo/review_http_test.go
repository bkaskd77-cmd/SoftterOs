package demo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

type reviewStub struct {
	start   func(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error)
	recover func(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error)
}

func (s reviewStub) StartReview(c context.Context, r enquirypg.ReviewRequest, id string, v uint64, k string) (enquirypg.StartedReview, error) {
	if s.start == nil {
		return enquirypg.StartedReview{}, enquirypg.ErrReviewConfiguration
	}
	return s.start(c, r, id, v, k)
}
func (s reviewStub) Recover(c context.Context, r enquirypg.ReviewRequest, id string, v uint64, k string) (enquirypg.StartedReview, error) {
	if s.recover == nil {
		return enquirypg.StartedReview{}, enquirypg.ErrReviewConfiguration
	}
	return s.recover(c, r, id, v, k)
}

const sampleReview = `{"organization_id":"org-a","membership_id":"member-a","enquiry_id":"ENQ-00001","expected_version":1,"request_key":"review-original"}`

func TestDemoReviewStrictTransport(t *testing.T) {
	calls := 0
	invoke := func(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error) {
		calls++
		return enquirypg.StartedReview{}, authz.ErrTransitionUnauthorized
	}
	h, _, token, v := creationHTTP(t, creationStub{})
	h.reviewer = reviewStub{invoke, invoke}
	for _, path := range []string{"/api/enquiries/start-review", "/api/enquiries/start-review-outcome"} {
		for _, body := range []string{`{}`, sampleReview + `{}`, strings.Replace(sampleReview, `"expected_version":1`, `"expected_version":2`, 1), strings.Replace(sampleReview, `"expected_version":1`, `"expected_version":1.0`, 1), strings.Replace(sampleReview, `"expected_version":1`, `"expected_version":"1"`, 1), strings.Replace(sampleReview, `"enquiry_id":"ENQ-00001"`, `"enquiry_id":null`, 1), strings.Replace(sampleReview, `"enquiry_id":"ENQ-00001"`, `"Enquiry_ID":"ENQ-00001"`, 1), strings.Replace(sampleReview, `"enquiry_id":"ENQ-00001"`, `"enquiry_id":"ENQ-00001","enquiry_id":"ENQ-2"`, 1), strings.Replace(sampleReview, `"org-a"`, `"\ud800"`, 1), strings.Replace(sampleReview, `"org-a"`, "\"\xff\"", 1)} {
			requireCode(t, request(h, "POST", path, body, token, v.csrf), 400, "invalid_request")
		}
		for _, claim := range []string{"actor_id", "assignee_membership_id", "grant_id", "capabilities", "authorized"} {
			requireCode(t, request(h, "POST", path, strings.TrimSuffix(sampleReview, "}")+`,"`+claim+`":"forged"}`, token, v.csrf), 400, "invalid_request")
		}
		requireCode(t, request(h, "POST", path, strings.Repeat(" ", 2049), token, v.csrf), 413, "payload_too_large")
		requireCode(t, request(h, "POST", path+"?extra=1", sampleReview, token, v.csrf), 400, "invalid_request")
		requireCode(t, request(h, "POST", path, sampleReview, "", v.csrf), 401, "session_required")
		requireCode(t, request(h, "POST", path, sampleReview, token, "wrong"), 403, "request_rejected")
		requireCode(t, request(h, "POST", path, strings.Replace(sampleReview, "member-a", "other-member", 1), token, v.csrf), 403, "review_denied")
		for _, header := range []string{"Host", "Origin", "X-SoftterOs-Demo", "Content-Type"} {
			r := httptest.NewRequest("POST", "http://127.0.0.1:8080"+path, strings.NewReader(sampleReview))
			r.Header.Set("Origin", "http://127.0.0.1:8080")
			r.Header.Set("X-SoftterOs-Demo", "1")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-SoftterOs-CSRF", v.csrf)
			r.Header.Set("Cookie", CookieName+"="+token)
			expected := 403
			if header == "Host" {
				r.Host = "foreign.test"
			} else if header == "Content-Type" {
				r.Header.Set(header, "application/jsonp")
				expected = 415
			} else {
				r.Header.Del(header)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			requireEmptyError(t, w, expected)
		}
	}
	if calls != 0 {
		t.Fatal("rejected transport invoked review")
	}
}

func TestDemoReviewOutcomePrecedence(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{authz.ErrTransitionUnauthorized, 403, "review_denied"}, {enquiries.ErrVersionConflict, 409, "review_conflict"}, {enquiries.ErrInvalidTransition, 409, "review_conflict"}, {enquirypg.ErrDuplicateReview, 409, "review_request_used"}, {enquirypg.ErrStorage, 503, "review_failed"}, {pg.ErrCommitRejected, 503, "review_failed"}, {context.Canceled, 503, "review_failed"}, {errors.New("private underlying failure"), 503, "review_outcome_unknown"}, {errors.Join(authz.ErrTransitionUnauthorized, pg.ErrCleanup), 503, "review_outcome_unknown"}, {errors.Join(enquiries.ErrVersionConflict, pg.ErrCommitUnknown), 503, "review_outcome_unknown"},
	}
	for _, c := range tests {
		h, _, token, v := creationHTTP(t, creationStub{})
		h.reviewer = reviewStub{start: func(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error) {
			return enquirypg.StartedReview{EnquiryID: "private-partial"}, c.err
		}}
		w := request(h, "POST", "/api/enquiries/start-review", sampleReview, token, v.csrf)
		requireCode(t, w, c.status, c.code)
		if strings.Contains(w.Body.String(), "private") {
			t.Fatal("private error/result leaked")
		}
	}
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{{enquirypg.ErrReviewUnconfirmed, 409, "review_unconfirmed"}, {enquirypg.ErrReviewMismatch, 409, "review_mismatch"}, {enquirypg.ErrStored, 500, "review_receipt_invalid"}, {authz.ErrTransitionUnauthorized, 403, "review_denied"}, {pg.ErrCommitUnknown, 503, "review_recovery_failed"}, {errors.Join(authz.ErrTransitionUnauthorized, pg.ErrCleanup), 503, "review_recovery_failed"}, {enquirypg.ErrStorage, 503, "review_recovery_failed"}} {
		h, _, token, v := creationHTTP(t, creationStub{})
		h.reviewer = reviewStub{recover: func(context.Context, enquirypg.ReviewRequest, string, uint64, string) (enquirypg.StartedReview, error) {
			return enquirypg.StartedReview{EnquiryID: "private-partial"}, c.err
		}}
		requireCode(t, request(h, "POST", "/api/enquiries/start-review-outcome", sampleReview, token, v.csrf), c.status, c.code)
	}
}

func TestDemoReviewFreshBindingAndConfirmedCompletion(t *testing.T) {
	h, s, token, v := creationHTTP(t, creationStub{})
	var previous string
	var saved context.Context
	var savedRequest enquirypg.ReviewIdentityRequest
	invoke := func(ctx context.Context, r enquirypg.ReviewRequest, id string, version uint64, key string) (enquirypg.StartedReview, error) {
		if r.ActorID != "actor-alex" || r.OrganizationID != "org-a" || r.MembershipID != "member-a" || !validID(r.RequestID) || r.RequestID == previous || id != "ENQ-00001" || version != 1 || key != "review-original" {
			t.Fatal("request binding changed")
		}
		previous = r.RequestID
		saved = ctx
		savedRequest = enquirypg.ReviewIdentityRequest{ActorID: r.ActorID, RequestID: r.RequestID}
		a, err := s.CurrentEnquiryReview(ctx, savedRequest)
		if err != nil || !a.Actor.Human || a.Actor.ID != r.ActorID {
			t.Fatal("fresh identity unavailable")
		}
		if _, err = s.CurrentEnquiryReview(ctx, enquirypg.ReviewIdentityRequest{ActorID: "other", RequestID: r.RequestID}); err == nil {
			t.Fatal("foreign identity accepted")
		}
		return enquirypg.StartedReview{OrganizationID: r.OrganizationID, EnquiryID: id, EventID: "event-review", State: enquiries.StateUnderReview, Version: 2, AssigneeMembershipID: r.MembershipID, At: time.Date(2026, 11, 27, 12, 0, 0, 123456000, time.UTC)}, nil
	}
	h.reviewer = reviewStub{invoke, invoke}
	for _, path := range []string{"/api/enquiries/start-review", "/api/enquiries/start-review-outcome"} {
		w := request(h, "POST", path, sampleReview, token, v.csrf)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("confirmed response unavailable")
		}
		var body reviewResponse
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Acknowledgement.AssigneeMembershipID != "member-a" || body.Acknowledgement.Version != 2 {
			t.Fatal("bad historical acknowledgement")
		}
		if _, err := s.CurrentEnquiryReview(saved, savedRequest); err == nil {
			t.Fatal("completed request attestation reused")
		}
	}
	h.reviewer = reviewStub{start: func(c context.Context, r enquirypg.ReviewRequest, id string, version uint64, key string) (enquirypg.StartedReview, error) {
		result, err := invoke(c, r, id, version, key)
		s.now = func() time.Time { return time.Now().Add(time.Hour) }
		return result, err
	}}
	if request(h, "POST", "/api/enquiries/start-review", sampleReview, token, v.csrf).Code != 200 {
		t.Fatal("confirmed commit downgraded after session expiry")
	}
}
