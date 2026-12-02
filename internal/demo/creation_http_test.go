package demo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

type creationStub struct {
	create  func(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.Created, error)
	recover func(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.RecoveredCreation, error)
}

func (s creationStub) Create(c context.Context, r enquirypg.CreationRequest, k string, i enquiries.Input) (enquirypg.Created, error) {
	if s.create == nil {
		return enquirypg.Created{}, enquirypg.ErrCreateConfiguration
	}
	return s.create(c, r, k, i)
}
func (s creationStub) Recover(c context.Context, r enquirypg.CreationRequest, k string, i enquiries.Input) (enquirypg.RecoveredCreation, error) {
	if s.recover == nil {
		return enquirypg.RecoveredCreation{}, enquirypg.ErrCreateConfiguration
	}
	return s.recover(c, r, k, i)
}

const sampleCommand = `{"organization_id":"org-a","membership_id":"member-a","request_key":"create-original","input":{"contact_name":"Synthetic Åsa","contact_email":"åsa+demo@example.test","destination":"Tromsø","traveller_count":2,"travel_start":"0001-01-01","travel_end":"2025-06-01"}}`

func creationHTTP(t *testing.T, stub CreationOperations) (*HTTPHandler, *Sessions, string, session) {
	t.Helper()
	c := testConfig(t)
	s, err := NewSessions(c)
	if err != nil {
		t.Fatal(err)
	}
	token, v, err := s.exchange(c.Bootstraps[0].Token)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHTTPHandler(s, listFunc(func(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error) {
		t.Fatal("creation called intake")
		return application.IntakePage{}, nil
	}), stub, reviewStub{}, assignedStub{}, staticFixture(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	return h, s, token, v
}

func TestDemoCreationStrictTransport(t *testing.T) {
	calls := 0
	h, _, token, v := creationHTTP(t, creationStub{create: func(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.Created, error) {
		calls++
		return enquirypg.Created{}, nil
	}})
	for _, body := range []string{
		strings.Replace(sampleCommand, `"input":`, `"actor_id":"forged","input":`, 1),
		strings.Replace(sampleCommand, `"input":`, `"organization_id":"org-b","input":`, 1),
		strings.Replace(sampleCommand, `"contact_name":`, `"Contact_Name":`, 1),
		strings.Replace(sampleCommand, `"Synthetic Åsa"`, `null`, 1),
		strings.Replace(sampleCommand, `"Synthetic Åsa"`, `"\ud800"`, 1),
		strings.Replace(sampleCommand, `"Synthetic Åsa"`, `"\udc00"`, 1),
		strings.Replace(sampleCommand, `"Synthetic Åsa"`, "\"\xff\"", 1),
		strings.Replace(sampleCommand, `"traveller_count":2`, `"traveller_count":2.0`, 1),
		strings.Replace(sampleCommand, `"travel_end":"2025-06-01"`, `"extra":"secret"`, 1),
		sampleCommand + `{}`,
	} {
		if got := request(h, "POST", "/api/enquiries", body, token, v.csrf); got.Code != 400 {
			t.Fatalf("malformed transport accepted: status %d", got.Code)
		}
	}
	if request(h, "POST", "/api/enquiries", strings.Repeat(" ", 16385), token, v.csrf).Code != 413 {
		t.Fatal("body limit")
	}
	if request(h, "POST", "/api/enquiries", strings.Replace(sampleCommand, "member-a", "member-b", 1), token, v.csrf).Code != 403 {
		t.Fatal("scope binding")
	}
	for _, alter := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Origin"); r.Header.Set("Sec-Fetch-Site", "same-origin") },
		func(r *http.Request) { r.Header.Set("Origin", "https://foreign.test") },
		func(r *http.Request) { r.Host = "foreign.test" },
		func(r *http.Request) { r.Header.Del("X-SoftterOs-CSRF") },
		func(r *http.Request) { r.Header.Del("X-SoftterOs-Demo") },
		func(r *http.Request) { r.Header.Del("Cookie") },
	} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/enquiries", strings.NewReader(sampleCommand))
		r.Header.Set("Origin", h.sessions.origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-SoftterOs-Demo", "1")
		r.Header.Set("X-SoftterOs-CSRF", v.csrf)
		r.AddCookie(&http.Cookie{Name: CookieName, Value: token})
		alter(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 403 {
			t.Fatal("protection bypass", w.Code)
		}
	}
	if calls != 0 {
		t.Fatal("invalid transport reached application")
	}
	for _, value := range []string{sampleCommand, strings.Replace(sampleCommand, "Synthetic Åsa", `Synthetic \ud83d\ude80`, 1), strings.Replace(sampleCommand, "åsa+demo@example.test", `a'b!#$%&*+-/=?^_`+"`"+`{|}~@example.test`, 1)} {
		if _, err := decodeCreation([]byte(value)); err != nil {
			t.Fatal("valid Unicode/address transport rejected")
		}
	}
}

func TestDemoCreationOutcomeMapping(t *testing.T) {
	for _, tc := range []struct {
		err      error
		recovery bool
		status   int
		code     string
	}{
		{authz.ErrUnauthorized, false, 403, "creation_denied"}, {enquiries.ErrInvalidInput, false, 422, "invalid_enquiry"},
		{enquirypg.ErrDuplicateCreation, false, 409, "creation_request_used"}, {enquirypg.ErrStorage, false, 503, "creation_failed"},
		{pg.ErrCommitRejected, false, 503, "creation_failed"}, {context.Canceled, false, 503, "creation_failed"},
		{errors.Join(authz.ErrUnauthorized, pg.ErrCleanup), false, 503, "creation_outcome_unknown"},
		{errors.Join(enquiries.ErrInvalidInput, pg.ErrCommitUnknown), false, 503, "creation_outcome_unknown"},
		{errors.Join(enquirypg.ErrDuplicateCreation, pg.ErrCleanup), false, 503, "creation_outcome_unknown"},
		{errors.New("private password=do-not-print"), false, 503, "creation_outcome_unknown"},
		{enquirypg.ErrCreationUnconfirmed, true, 409, "creation_unconfirmed"}, {enquirypg.ErrCreationMismatch, true, 409, "creation_mismatch"},
		{enquirypg.ErrStored, true, 500, "creation_receipt_invalid"}, {enquirypg.ErrStorage, true, 503, "recovery_failed"},
		{errors.Join(enquirypg.ErrCreationUnconfirmed, pg.ErrCleanup), true, 503, "recovery_failed"},
		{authz.ErrUnauthorized, true, 403, "creation_denied"},
	} {
		t.Run(tc.code+tc.err.Error(), func(t *testing.T) {
			h, _, token, v := creationHTTP(t, creationStub{
				create: func(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.Created, error) {
					return enquirypg.Created{EventID: "private-partial"}, tc.err
				},
				recover: func(context.Context, enquirypg.CreationRequest, string, enquiries.Input) (enquirypg.RecoveredCreation, error) {
					return enquirypg.RecoveredCreation{EventID: "private-partial"}, tc.err
				},
			})
			path := "/api/enquiries"
			if tc.recovery {
				path += "/creation-outcome"
			}
			w := request(h, "POST", path, sampleCommand, token, v.csrf)
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != tc.status || body.Error.Code != tc.code || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "acknowledgement") || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("outcome/empty-error contract", w.Code)
			}
		})
	}
}

func TestDemoCreationFreshBindingAndConfirmedSuccess(t *testing.T) {
	var s *Sessions
	var ids []string
	at := time.Date(2026, 11, 26, 10, 0, 0, 123456000, time.UTC)
	check := func(ctx context.Context, r enquirypg.CreationRequest, key string, input enquiries.Input) {
		if r.ActorID != "actor-alex" || r.OrganizationID != "org-a" || r.MembershipID != "member-a" || key != "create-original" || input.TravelStart != "0001-01-01" {
			t.Fatal("binding/input changed")
		}
		if _, err := s.CurrentCreation(ctx, enquirypg.CreationIdentityRequest{ActorID: r.ActorID, RequestID: r.RequestID}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.RequestID)
	}
	stub := creationStub{
		create: func(ctx context.Context, r enquirypg.CreationRequest, key string, input enquiries.Input) (enquirypg.Created, error) {
			check(ctx, r, key, input)
			policy := authz.NewContext(authz.ContextInput{Actor: authz.Actor{ID: r.ActorID, Authenticated: true, Human: true}, ActiveOrganizationID: r.OrganizationID, Membership: authz.Membership{ID: r.MembershipID, ActorID: r.ActorID, OrganizationID: r.OrganizationID, Active: true, ValidFrom: at.Add(-time.Hour), ValidUntil: at.Add(time.Hour), Capabilities: []authz.Capability{authz.CapabilityCreateEnquiry}}})
			creator, _ := application.NewCreator(func() time.Time { return at }, func() (string, error) { return "enquiry-original", nil })
			result, err := creator.Create(policy, input)
			if err != nil {
				t.Fatal(err)
			}
			return enquirypg.Created{Enquiry: result.Enquiry, Audit: result.Audit, EventID: "event-original"}, nil
		},
		recover: func(ctx context.Context, r enquirypg.CreationRequest, key string, input enquiries.Input) (enquirypg.RecoveredCreation, error) {
			check(ctx, r, key, input)
			return enquirypg.RecoveredCreation{OrganizationID: "org-a", EnquiryID: "enquiry-original", EventID: "event-original", Action: "enquiry.created", Version: 1, At: at}, nil
		},
	}
	h, registry, token, v := creationHTTP(t, stub)
	s = registry
	first := request(h, "POST", "/api/enquiries", sampleCommand, token, v.csrf)
	second := request(h, "POST", "/api/enquiries/creation-outcome", sampleCommand, token, v.csrf)
	var a, b creationResponse
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	want := creationAcknowledgement{"org-a", "enquiry-original", "event-original", "enquiry.created", 1, at}
	if first.Code != 201 || second.Code != 200 || a.Acknowledgement != want || b.Acknowledgement != want || len(ids) != 2 || ids[0] == ids[1] {
		t.Fatal("fresh attempt or historical acknowledgement")
	}
	// Simulated completion timing: session loss after confirmed commit must not
	// replace success. Real persistence/HTTP reply loss has a separate DB test.
	h.creator = creationStub{create: func(ctx context.Context, r enquirypg.CreationRequest, k string, i enquiries.Input) (enquirypg.Created, error) {
		result, err := stub.Create(ctx, r, k, i)
		s.mu.Lock()
		s.active = map[[32]byte]session{}
		s.mu.Unlock()
		return result, err
	}}
	if request(h, "POST", "/api/enquiries", sampleCommand, token, v.csrf).Code != 201 {
		t.Fatal("late session loss downgraded commit")
	}
}
