package demo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

type listFunc func(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error)

func (f listFunc) ListIntake(c context.Context, r application.ReadRequest, p application.IntakePageRequest) (application.IntakePage, error) {
	return f(c, r, p)
}

func staticFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>Synthetic intake</title>"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func request(h http.Handler, method, path, body, cookie, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("X-SoftterOs-Demo", "1")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	}
	if csrf != "" {
		r.Header.Set("X-SoftterOs-CSRF", csrf)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestDemoHTTPProjectionAndTrustedRequest(t *testing.T) {
	c := testConfig(t)
	s, _ := NewSessions(c)
	calls := 0
	h, err := NewHTTPHandler(s, listFunc(func(ctx context.Context, r application.ReadRequest, p application.IntakePageRequest) (application.IntakePage, error) {
		calls++
		if r.ActorID != "actor-alex" || r.OrganizationID != "org-b" || r.MembershipID != "member-b" || !strings.HasPrefix(r.RequestID, "req_") || p.Limit != 25 || p.AfterEnquiryID != "ENQ-00001" {
			t.Fatal("trusted binding/page incorrect")
		}
		if _, err := s.CurrentEnquiryRead(ctx, enquirypg.ReadIdentityRequest{ActorID: r.ActorID, RequestID: r.RequestID}); err != nil {
			t.Fatal(err)
		}
		return application.IntakePage{Items: []application.IntakeSummary{{EnquiryID: "ENQ-00002", State: enquiries.StateNew, Version: 1, Destination: "Tromsø", TravellerCount: 2, TravelStart: "0001-01-01", TravelEnd: "2025-06-08"}}, NextAfterEnquiryID: "ENQ-00002"}, nil
	}), creationStub{}, reviewStub{}, assignedStub{}, staticFixture(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	boot := request(h, "POST", "/api/demo/session", `{"bootstrap_token":"`+c.Bootstraps[0].Token+`"}`, "", "")
	if boot.Code != 200 {
		t.Fatal("bootstrap failed")
	}
	cookies := boot.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Domain != "" {
		t.Fatal("demo cookie contract")
	}
	var view sessionView
	if json.Unmarshal(boot.Body.Bytes(), &view) != nil {
		t.Fatal("invalid session JSON")
	}
	w := request(h, "GET", "/api/enquiries/intake?organization_id=org-b&membership_id=member-b&limit=25&after_enquiry_id=ENQ-00001", "", cookies[0].Value, view.CSRFToken)
	want := `{"items":[{"enquiry_id":"ENQ-00002","state":"New","version":1,"destination":"Tromsø","traveller_count":2,"travel_start":"0001-01-01","travel_end":"2025-06-08"}],"next_after_enquiry_id":"ENQ-00002"}`
	if w.Code != 200 || w.Body.String() != want || calls != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected projection/status: %d", w.Code)
	}
	if request(h, "POST", "/api/demo/session", `{"bootstrap_token":"`+c.Bootstraps[0].Token+`"}`, "", "").Code != 401 {
		t.Fatal("HTTP bootstrap replay")
	}
}

func TestDemoHTTPRejectsUntrustedInput(t *testing.T) {
	c := testConfig(t)
	s, _ := NewSessions(c)
	token, v, _ := s.exchange(c.Bootstraps[0].Token)
	calls := 0
	h, _ := NewHTTPHandler(s, listFunc(func(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error) {
		calls++
		return application.IntakePage{}, nil
	}), creationStub{}, reviewStub{}, assignedStub{}, staticFixture(t), nil)
	base := "/api/enquiries/intake?organization_id=org-a&membership_id=member-a"
	for name, change := range map[string]func(*http.Request){
		"foreign host":   func(r *http.Request) { r.Host = "attacker.test:8080" },
		"foreign origin": func(r *http.Request) { r.Header.Set("Origin", "https://attacker.test") },
		"forwarded host": func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "127.0.0.1:8080") },
		"cross site":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"no intent":      func(r *http.Request) { r.Header.Del("X-SoftterOs-Demo") },
		"no CSRF":        func(r *http.Request) { r.Header.Del("X-SoftterOs-CSRF") },
		"no session":     func(r *http.Request) { r.Header.Del("Cookie") },
		"two cookies":    func(r *http.Request) { r.AddCookie(&http.Cookie{Name: CookieName, Value: token}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://127.0.0.1:8080"+base, nil)
			r.Header.Set("Origin", s.origin)
			r.Header.Set("X-SoftterOs-Demo", "1")
			r.Header.Set("X-SoftterOs-CSRF", v.csrf)
			r.AddCookie(&http.Cookie{Name: CookieName, Value: token})
			change(r)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 403 && w.Code != 401 {
				t.Fatal("request protection accepted", w.Code)
			}
		})
	}
	for _, suffix := range []string{"&actor_id=forged", "&authorized=true", "&capability=enquiries.intake.read", "&limit=-1", "&limit=101", "&limit=", "&limit=25&limit=25", "&after_enquiry_id=bad/value", "&limit=1.5"} {
		if w := request(h, "GET", base+suffix, "", token, v.csrf); w.Code != 400 {
			t.Fatal("invalid input accepted", suffix, w.Code)
		}
	}
	if request(h, "GET", "/api/enquiries/intake?organization_id=org-b&membership_id=member-a", "", token, v.csrf).Code != 403 {
		t.Fatal("mismatched scope accepted")
	}
	if calls != 0 {
		t.Fatal("SQL collaborator called for rejected transport")
	}
}

func TestDemoHTTPErrorsNeverReturnPartialPage(t *testing.T) {
	for name, fixture := range map[string]struct {
		err    error
		status int
	}{
		"denied":                       {application.ErrEnquiryUnavailable, 403},
		"storage":                      {errors.New("private database password=must-not-leak"), 503},
		"cleanup":                      {errors.Join(application.ErrEnquiryUnavailable, pg.ErrCleanup), 503},
		"unknown completion simulated": {pg.ErrCommitUnknown, 503},
		"cancelled":                    {context.Canceled, 503},
	} {
		t.Run(name, func(t *testing.T) {
			c := testConfig(t)
			s, _ := NewSessions(c)
			token, v, _ := s.exchange(c.Bootstraps[0].Token)
			var diagnostic string
			h, _ := NewHTTPHandler(s, listFunc(func(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error) {
				return application.IntakePage{Items: []application.IntakeSummary{{Destination: "private partial result"}}, NextAfterEnquiryID: "secret-cursor"}, fixture.err
			}), creationStub{}, reviewStub{}, assignedStub{}, staticFixture(t), func(category, id string) { diagnostic = category + id })
			w := request(h, "GET", "/api/enquiries/intake?organization_id=org-a&membership_id=member-a", "", token, v.csrf)
			if w.Code != fixture.status || strings.Contains(w.Body.String()+diagnostic, "private") || strings.Contains(w.Body.String(), "cursor") || strings.Contains(w.Body.String(), "items") {
				t.Fatal("failed operation exposed result/diagnostic")
			}
		})
	}
}

func TestDemoHTTPEmptyAndStaticBoundaries(t *testing.T) {
	c := testConfig(t)
	s, _ := NewSessions(c)
	token, v, _ := s.exchange(c.Bootstraps[0].Token)
	dir := staticFixture(t)
	h, _ := NewHTTPHandler(s, listFunc(func(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error) {
		return application.IntakePage{}, nil
	}), creationStub{}, reviewStub{}, assignedStub{}, dir, nil)
	w := request(h, "GET", "/api/enquiries/intake?organization_id=org-a&membership_id=member-a", "", token, v.csrf)
	if w.Code != 200 || w.Body.String() != `{"items":[],"next_after_enquiry_id":null}` {
		t.Fatal("authorized empty page was not success")
	}
	for _, path := range []string{"/AGENTS.md", "/../go.mod", "/.env", "/api/provision", "/api/enquiries/create"} {
		if request(h, "GET", path, "", token, v.csrf).Code != 404 {
			t.Fatal("unexpected route", path)
		}
	}
	if request(h, "GET", "/", "", "", "").Code != 200 {
		t.Fatal("export index unavailable")
	}
	if err := os.Symlink(filepath.Join(dir, "index.html"), filepath.Join(dir, "link.html")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewHTTPHandler(s, listFunc(func(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error) {
		return application.IntakePage{}, nil
	}), creationStub{}, reviewStub{}, assignedStub{}, dir, nil); err == nil {
		t.Fatal("symlink export accepted")
	}
}
