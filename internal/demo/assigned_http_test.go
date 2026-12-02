package demo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

type assignedStub struct {
	read func(context.Context, application.ReadRequest, string) (application.EnquiryDetails, error)
}

func (s assignedStub) GetEnquiry(ctx context.Context, r application.ReadRequest, id string) (application.EnquiryDetails, error) {
	if s.read == nil {
		return application.EnquiryDetails{}, application.ErrEnquiryReadFailed
	}
	return s.read(ctx, r, id)
}

const assignedQuery = "/api/enquiries/assigned-summary?organization_id=org-a&membership_id=member-a&enquiry_id=ENQ-00001"

func TestDemoAssignedHTTPStrictTransport(t *testing.T) {
	h, _, token, v := creationHTTP(t, creationStub{})
	calls := 0
	h.assigned = assignedStub{func(context.Context, application.ReadRequest, string) (application.EnquiryDetails, error) {
		calls++
		return application.EnquiryDetails{}, application.ErrEnquiryUnavailable
	}}
	for _, query := range []string{
		"", "?organization_id=org-a&membership_id=member-a", "?organization_id=org-a&membership_id=member-a&enquiry_id=bad%20id",
		"?organization_id=org-a&membership_id=member-a&enquiry_id=", "?organization_id=org-a&membership_id=member-a&enquiry_id=%ff",
		"?organization_id=org-a&membership_id=member-a&enquiry_id=%", "?organization_id=org-a&membership_id=member-a&enquiry_id=ENQ-1;extra=1",
		"?organization_id=org-a&membership_id=member-a&enquiry_id=" + strings.Repeat("a", 1024),
	} {
		requireCode(t, request(h, "GET", "/api/enquiries/assigned-summary"+query, "", token, v.csrf), 400, "invalid_request")
	}
	for _, extra := range []string{"enquiry_id=ENQ-2", "%65nquiry_id=ENQ-2", "organization_id=org-b", "actor_id=other", "grant_id=forged", "capability=enquiries.read", "assignee_membership_id=member-a", "authorized=true"} {
		requireCode(t, request(h, "GET", assignedQuery+"&"+extra, "", token, v.csrf), 400, "invalid_request")
	}
	requireCode(t, request(h, "GET", assignedQuery, "x", token, v.csrf), 400, "invalid_request")
	requireCode(t, request(h, "POST", assignedQuery, "", token, v.csrf), 405, "method_not_allowed")
	requireCode(t, request(h, "GET", assignedQuery, "", "", v.csrf), 401, "session_required")
	requireCode(t, request(h, "GET", assignedQuery, "", token, "wrong"), 403, "request_rejected")
	requireCode(t, request(h, "GET", strings.Replace(assignedQuery, "member-a", "other", 1), "", token, v.csrf), 404, "enquiry_unavailable")
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Host = "foreign.test" },
		func(r *http.Request) { r.Header.Set("Origin", "http://foreign.test") },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Del("X-SoftterOs-Demo") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
	} {
		r := assignedTestRequest(token, v.csrf)
		change(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		requireCode(t, w, 403, "request_rejected")
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.ContentLength = -1; r.Body = io.NopCloser(strings.NewReader("x")) },
		func(r *http.Request) {
			r.TransferEncoding = []string{"chunked"}
			r.Body = io.NopCloser(strings.NewReader(""))
		},
		func(r *http.Request) { r.ContentLength = 0; r.Body = io.NopCloser(strings.NewReader("x")) },
	} {
		r := assignedTestRequest(token, v.csrf)
		change(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		requireCode(t, w, 400, "invalid_request")
	}
	if calls != 0 {
		t.Fatal("invalid transport invoked reader")
	}
	// Browser GET without Origin is allowed only with same-origin Fetch Metadata.
	r := assignedTestRequest(token, v.csrf)
	r.Header.Del("Origin")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	requireCode(t, w, 404, "enquiry_unavailable")
	if calls != 1 {
		t.Fatal("valid same-origin GET never reached reader")
	}
}

func assignedTestRequest(token, csrf string) *http.Request {
	r := httptest.NewRequest("GET", "http://127.0.0.1:8080"+assignedQuery, nil)
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("X-SoftterOs-Demo", "1")
	r.Header.Set("X-SoftterOs-CSRF", csrf)
	r.Header.Set("Cookie", CookieName+"="+token)
	return r
}

func TestDemoAssignedHTTPBindingAndProjection(t *testing.T) {
	h, s, token, v := creationHTTP(t, creationStub{})
	var previous string
	var saved context.Context
	var identity enquirypg.ReadIdentityRequest
	for _, tc := range []struct {
		state      enquiries.State
		version    uint64
		start, end string
	}{
		{enquiries.StateUnderReview, 2, "0001-01-01", "2025-06-01"}, {enquiries.StateQualified, 3, "", ""},
	} {
		h.assigned = assignedStub{func(ctx context.Context, r application.ReadRequest, id string) (application.EnquiryDetails, error) {
			if r.ActorID != "actor-alex" || r.OrganizationID != "org-a" || r.MembershipID != "member-a" || id != "ENQ-00001" || !validID(r.RequestID) || r.RequestID == previous {
				t.Fatal("read request binding mismatch")
			}
			previous = r.RequestID
			saved = ctx
			identity = enquirypg.ReadIdentityRequest{ActorID: r.ActorID, RequestID: r.RequestID}
			a, err := s.CurrentEnquiryRead(ctx, identity)
			if err != nil || !a.Actor.Human || a.Actor.ID != r.ActorID {
				t.Fatal("bound identity unavailable")
			}
			return application.EnquiryDetails{EnquiryID: id, State: tc.state, Version: tc.version, Destination: "Tromsø", TravellerCount: 2, TravelStart: tc.start, TravelEnd: tc.end}, nil
		}}
		w := request(h, "GET", assignedQuery, "", token, v.csrf)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("read failed")
		}
		var body struct {
			Summary   map[string]any `json:"summary"`
			RequestID string         `json:"request_id"`
		}
		var outer map[string]json.RawMessage
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || json.Unmarshal(w.Body.Bytes(), &outer) != nil || len(outer) != 2 || len(body.Summary) != 7 || body.RequestID != previous {
			t.Fatal("projection shape mismatch")
		}
		m := body.Summary
		if m["enquiry_id"] != "ENQ-00001" || m["state"] != string(tc.state) || m["version"] != float64(tc.version) || m["destination"] != "Tromsø" || m["traveller_count"] != float64(2) {
			t.Fatal("projection values mismatch")
		}
		if tc.start == "" {
			if m["travel_start"] != nil || m["travel_end"] != nil {
				t.Fatal("absent dates not null")
			}
		} else if m["travel_start"] != tc.start || m["travel_end"] != tc.end {
			t.Fatal("calendar dates changed")
		}
		if _, err := s.CurrentEnquiryRead(saved, identity); err == nil {
			t.Fatal("completed request identity remained valid")
		}
	}
}

func TestDemoAssignedHTTPFailuresSuppressView(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{application.ErrEnquiryUnavailable, 404, "enquiry_unavailable"},
		{application.ErrInvalidEnquiryID, 400, "invalid_request"},
		{application.ErrEnquiryReadFailed, 503, "enquiry_read_failed"},
		{errors.Join(application.ErrEnquiryUnavailable, pg.ErrCleanup), 503, "enquiry_read_failed"},
		{errors.Join(application.ErrEnquiryUnavailable, pg.ErrCommitUnknown), 503, "enquiry_read_failed"},
		{context.Canceled, 503, "enquiry_read_failed"}, {errors.New("private database details"), 503, "enquiry_read_failed"},
	} {
		h, _, token, v := creationHTTP(t, creationStub{})
		var diagnostic string
		h.diagnostic = func(code, id string) { diagnostic = code + id }
		h.assigned = assignedStub{func(context.Context, application.ReadRequest, string) (application.EnquiryDetails, error) {
			return application.EnquiryDetails{Destination: "private partial result"}, tc.err
		}}
		w := request(h, "GET", assignedQuery, "", token, v.csrf)
		requireCode(t, w, tc.status, tc.code)
		if strings.Contains(w.Body.String()+diagnostic, "private") {
			t.Fatal("private error or candidate escaped")
		}
	}
	for _, expire := range []bool{false, true} {
		h, s, token, v := creationHTTP(t, creationStub{})
		ctx, cancel := context.WithCancel(context.Background())
		h.assigned = assignedStub{func(context.Context, application.ReadRequest, string) (application.EnquiryDetails, error) {
			if expire {
				s.now = func() time.Time { return time.Now().Add(time.Hour) }
			} else {
				cancel()
			}
			return application.EnquiryDetails{EnquiryID: "ENQ-00001", Destination: "private candidate"}, nil
		}}
		r := assignedTestRequest(token, v.csrf).WithContext(ctx)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		cancel()
		if expire {
			requireCode(t, w, 401, "session_required")
		} else {
			requireCode(t, w, 503, "enquiry_read_failed")
		}
	}
	h, _, token, v := creationHTTP(t, creationStub{})
	for i := 0; i < cap(h.capacity); i++ {
		h.capacity <- struct{}{}
	}
	requireCode(t, request(h, "GET", assignedQuery, "", token, v.csrf), 503, "enquiry_read_failed")
}
