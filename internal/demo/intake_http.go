package demo

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

type IntakeLister interface {
	ListIntake(context.Context, application.ReadRequest, application.IntakePageRequest) (application.IntakePage, error)
}

type HTTPHandler struct {
	sessions   *Sessions
	lister     IntakeLister
	creator    CreationOperations
	reviewer   ReviewOperations
	assigned   AssignedEnquiryReader
	assets     map[string]asset
	csp        string
	diagnostic func(string, string)
	capacity   chan struct{}
}
type asset struct {
	data []byte
	kind string
}
type sessionView struct {
	Scopes         []Choice `json:"scopes"`
	CSRFToken      string   `json:"csrf_token"`
	OperationOwner string   `json:"operation_owner"`
}
type itemView struct {
	EnquiryID      string  `json:"enquiry_id"`
	State          string  `json:"state"`
	Version        uint64  `json:"version"`
	Destination    string  `json:"destination"`
	TravellerCount int     `json:"traveller_count"`
	TravelStart    *string `json:"travel_start"`
	TravelEnd      *string `json:"travel_end"`
}
type pageView struct {
	Items []itemView `json:"items"`
	Next  *string    `json:"next_after_enquiry_id"`
}

// Static assets are read only from the explicit export, bounded and detached at
// startup. No directory listing, repository fallback, symlink or arbitrary path.
func NewHTTPHandler(s *Sessions, lister IntakeLister, creator CreationOperations, reviewer ReviewOperations, assigned AssignedEnquiryReader, staticDir string, diagnostic func(string, string)) (*HTTPHandler, error) {
	if s == nil || lister == nil || creator == nil || reviewer == nil || assigned == nil || !filepath.IsAbs(staticDir) {
		return nil, ErrConfiguration
	}
	h := &HTTPHandler{sessions: s, lister: lister, creator: creator, reviewer: reviewer, assigned: assigned, assets: map[string]asset{}, diagnostic: diagnostic, capacity: make(chan struct{}, 16)}
	inline := regexp.MustCompile(`(?s)<script\b[^>]*>(.*?)</script>`)
	hashes := map[string]bool{}
	total := 0
	err := filepath.WalkDir(staticDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			return ErrConfiguration
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 || len(h.assets) >= 512 {
			return ErrConfiguration
		}
		total += int(info.Size())
		if total > 64<<20 {
			return ErrConfiguration
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return ErrConfiguration
		}
		rel, err := filepath.Rel(staticDir, path)
		if err != nil {
			return ErrConfiguration
		}
		key := "/" + filepath.ToSlash(rel)
		kind := mime.TypeByExtension(filepath.Ext(key))
		if kind == "" {
			kind = "application/octet-stream"
		}
		h.assets[key] = asset{data, kind}
		if strings.HasSuffix(key, ".html") {
			for _, match := range inline.FindAllSubmatch(data, -1) {
				if len(match[1]) > 0 {
					sum := sha256.Sum256(match[1])
					hashes["'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'"] = true
				}
			}
		}
		return nil
	})
	if err != nil || h.assets["/index.html"].data == nil {
		return nil, ErrConfiguration
	}
	h.csp = "default-src 'self'; script-src 'self'"
	for hash := range hashes {
		h.csp += " " + hash
	}
	h.csp += "; style-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
	return h, nil
}

func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", h.csp)
	if r.Host != h.sessions.host || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-Host") != "" ||
		(r.Header.Get("Origin") != "" && r.Header.Get("Origin") != h.sessions.origin) {
		h.failure(w, 403, "request_rejected", "")
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		if r.Method != "GET" && r.Method != "HEAD" {
			h.failure(w, 405, "method_not_allowed", "")
			return
		}
		key := r.URL.Path
		if key == "/" {
			key = "/index.html"
		}
		a, ok := h.assets[key]
		if !ok {
			h.failure(w, 404, "not_found", "")
			return
		}
		w.Header().Set("Content-Type", a.kind)
		w.Header().Set("Content-Length", strconv.Itoa(len(a.data)))
		if r.Method != "HEAD" {
			_, _ = w.Write(a.data)
		}
		return
	}
	// API calls are fetches from this origin, never cross-origin simple requests.
	if r.Header.Get("X-SoftterOs-Demo") != "1" || (r.Header.Get("Origin") != h.sessions.origin && r.Header.Get("Sec-Fetch-Site") != "same-origin") ||
		(r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
		h.failure(w, 403, "request_rejected", "")
		return
	}
	select {
	case h.capacity <- struct{}{}:
		defer func() { <-h.capacity }()
	default:
		code := "intake_failed"
		if r.URL.Path == "/api/enquiries" {
			code = "creation_failed"
		}
		if r.URL.Path == "/api/enquiries/creation-outcome" {
			code = "recovery_failed"
		}
		if r.URL.Path == "/api/enquiries/start-review" {
			code = "review_failed"
		}
		if r.URL.Path == "/api/enquiries/start-review-outcome" {
			code = "review_recovery_failed"
		}
		if r.URL.Path == "/api/enquiries/assigned-summary" {
			code = "enquiry_read_failed"
		}
		h.failure(w, 503, code, "") // No application operation was invoked.
		return
	}
	switch r.URL.Path {
	case "/api/demo/session":
		h.session(w, r)
	case "/api/enquiries/intake":
		h.intake(w, r)
	case "/api/enquiries", "/api/enquiries/creation-outcome":
		h.creation(w, r)
	case "/api/enquiries/start-review", "/api/enquiries/start-review-outcome":
		h.review(w, r)
	case "/api/enquiries/assigned-summary":
		h.assignedSummary(w, r)
	default:
		h.failure(w, 404, "not_found", "")
	}
}

func cookieToken(r *http.Request) (string, bool) {
	var token string
	for _, cookie := range r.Cookies() {
		if cookie.Name == CookieName {
			if token != "" {
				return "", false
			}
			token = cookie.Value
		}
	}
	_, ok := tokenHash(token)
	return token, ok
}

func (h *HTTPHandler) session(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		h.failure(w, 400, "invalid_request", "")
		return
	}
	var v session
	switch r.Method {
	case "POST":
		kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || kind != "application/json" || r.Header.Get("Origin") != h.sessions.origin {
			h.failure(w, 400, "invalid_request", "")
			return
		}
		var body struct {
			Token string `json:"bootstrap_token"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
			h.failure(w, 400, "invalid_request", "")
			return
		}
		token, created, err := h.sessions.exchange(body.Token)
		if err != nil {
			h.failure(w, 401, "session_required", "")
			return
		}
		v = created
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 1800, Expires: v.expires})
	case "GET":
		if r.ContentLength > 0 {
			h.failure(w, 400, "invalid_request", "")
			return
		}
		token, ok := cookieToken(r)
		if !ok {
			h.failure(w, 401, "session_required", "")
			return
		}
		v, ok = h.sessions.lookup(token)
		if !ok {
			h.failure(w, 401, "session_required", "")
			return
		}
	default:
		h.failure(w, 405, "method_not_allowed", "")
		return
	}
	h.json(w, 200, sessionView{Scopes: h.sessions.profiles[v.profile].Scopes, CSRFToken: v.csrf, OperationOwner: h.sessions.operationOwners[v.profile]})
}

func parsePage(r *http.Request) (string, string, application.IntakePageRequest, error) {
	values, err := urlValues(r)
	if err != nil {
		return "", "", application.IntakePageRequest{}, err
	}
	org, member := values["organization_id"], values["membership_id"]
	if !validID(org) || !validID(member) {
		return "", "", application.IntakePageRequest{}, ErrConfiguration
	}
	page := application.IntakePageRequest{AfterEnquiryID: values["after_enquiry_id"]}
	if page.AfterEnquiryID != "" && !validID(page.AfterEnquiryID) {
		return "", "", page, ErrConfiguration
	}
	if limit, ok := values["limit"]; ok {
		if limit == "" || len(limit) > 3 {
			return "", "", page, ErrConfiguration
		}
		for _, b := range []byte(limit) {
			if b < '0' || b > '9' {
				return "", "", page, ErrConfiguration
			}
		}
		page.Limit, err = strconv.Atoi(limit)
		if err != nil || page.Limit > 100 {
			return "", "", page, ErrConfiguration
		}
	}
	return org, member, page, nil
}

func urlValues(r *http.Request) (map[string]string, error) {
	if len(r.URL.RawQuery) > 1024 || r.ContentLength > 0 {
		return nil, ErrConfiguration
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, ErrConfiguration
	}
	result := map[string]string{}
	for key, value := range query {
		if len(value) != 1 {
			return nil, ErrConfiguration
		}
		switch key {
		case "organization_id", "membership_id", "limit", "after_enquiry_id":
			result[key] = value[0]
		default:
			return nil, ErrConfiguration
		}
	}
	return result, nil
}

func (h *HTTPHandler) intake(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		h.failure(w, 405, "method_not_allowed", "")
		return
	}
	token, ok := cookieToken(r)
	if !ok {
		h.failure(w, 401, "session_required", "")
		return
	}
	v, ok := h.sessions.lookup(token)
	if !ok {
		h.failure(w, 401, "session_required", "")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-SoftterOs-CSRF")), []byte(v.csrf)) != 1 {
		h.failure(w, 403, "request_rejected", "")
		return
	}
	org, member, page, err := parsePage(r)
	if err != nil {
		h.failure(w, 400, "invalid_request", "")
		return
	}
	ctx, finish, requestID, err := h.sessions.bind(r.Context(), token, v.csrf, org, member)
	if err != nil {
		h.failure(w, 403, "intake_unavailable", "")
		return
	}
	defer finish()
	profile := h.sessions.profiles[v.profile]
	result, err := h.lister.ListIntake(ctx, application.ReadRequest{ActorID: profile.ActorID, OrganizationID: org, MembershipID: member, RequestID: requestID}, page)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if err == application.ErrEnquiryUnavailable {
			h.failure(w, 403, "intake_unavailable", requestID)
			return
		}
		category := "read_failed"
		for _, cause := range []struct {
			err  error
			name string
		}{{context.Canceled, "cancelled"}, {context.DeadlineExceeded, "deadline"}, {pg.ErrCleanup, "cleanup"}, {pg.ErrCommitUnknown, "completion_unknown"}} {
			if errors.Is(err, cause.err) {
				category += "." + cause.name
			}
		}
		if h.diagnostic != nil {
			h.diagnostic(category, requestID)
		}
		h.failure(w, 503, "intake_failed", requestID)
		return
	}
	if _, ok := h.sessions.lookup(token); !ok {
		h.failure(w, 401, "session_required", requestID)
		return
	}
	out := pageView{Items: make([]itemView, 0, len(result.Items))}
	for _, item := range result.Items {
		v := itemView{EnquiryID: item.EnquiryID, State: string(item.State), Version: item.Version, Destination: item.Destination, TravellerCount: item.TravellerCount}
		if item.TravelStart != "" {
			start, end := item.TravelStart, item.TravelEnd
			v.TravelStart, v.TravelEnd = &start, &end
		}
		out.Items = append(out.Items, v)
	}
	if result.NextAfterEnquiryID != "" {
		out.Next = &result.NextAfterEnquiryID
	}
	h.json(w, 200, out)
}

func (h *HTTPHandler) failure(w http.ResponseWriter, status int, code, id string) {
	h.json(w, status, struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}{Error: struct {
		Code string `json:"code"`
	}{code}, RequestID: id})
}
func (h *HTTPHandler) json(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		http.Error(w, "response unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// Work retains the existing 20s budget; transport allows independent rollback /
// verification / discard (up to 9s) to finish before its write deadline.
func Server(address string, handler http.Handler) *http.Server {
	return &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
}
