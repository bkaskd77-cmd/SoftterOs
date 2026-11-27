package demo

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func demoCommand(t *testing.T, org, member, key string) string {
	t.Helper()
	var body map[string]any
	if json.Unmarshal([]byte(sampleCommand), &body) != nil {
		t.Fatal("fixture JSON")
	}
	body["organization_id"], body["membership_id"], body["request_key"] = org, member, key
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func uniqueKey(t *testing.T) string {
	t.Helper()
	key, err := NewCreationID()
	if err != nil {
		t.Fatal(err)
	}
	return key
}
func requireCode(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	requireEmptyError(t, w, status)
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Error.Code != code {
		t.Fatalf("expected %s, received %s", code, body.Error.Code)
	}
}
func createdResponse(t *testing.T, w *httptest.ResponseRecorder, status int, org string) creationResponse {
	t.Helper()
	var result creationResponse
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("expected confirmed status %d, received %d: %s", status, w.Code, w.Body.String())
	}
	a := result.Acknowledgement
	if a.OrganizationID != org || !validID(a.EnquiryID) || !validID(a.EventID) || a.Action != "enquiry.created" || a.Version != 1 || a.At.IsZero() || a.At.Nanosecond()%1000 != 0 || !validID(result.RequestID) {
		t.Fatal("invalid minimal acknowledgement")
	}
	var shape map[string]json.RawMessage
	_ = json.Unmarshal(w.Body.Bytes(), &shape)
	if len(shape) != 2 {
		t.Fatal("unexpected response fields")
	}
	var fields map[string]any
	_ = json.Unmarshal(shape["acknowledgement"], &fields)
	if len(fields) != 6 {
		t.Fatal("unexpected acknowledgement fields")
	}
	return result
}

// Independent privileged observation is test plumbing only. Runtime requests
// still use the real restricted login without SET ROLE.
func checkCreationRows(t *testing.T, admin *pgx.Conn, org, member, actor, key string, ack creationAcknowledgement) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var count int
	var correct bool
	err := admin.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(
 e.state='New' AND e.version=1 AND e.assignee_membership_id IS NULL
 AND e.created_by=$3 AND e.creator_membership_id=$2
 AND e.contact_name='Synthetic Åsa' AND e.contact_email='åsa+demo@example.test'
 AND e.destination='Tromsø' AND e.traveller_count=2 AND e.travel_start='0001-01-01'::date AND e.travel_end='2025-06-01'::date
 AND v.actor_id=$3 AND v.membership_id=$2 AND v.action='enquiry.created' AND v.capability='enquiries.create'
 AND v.active_organization_id=$1 AND v.new_state='New' AND v.resulting_version=1
 AND r.actor_id=$3 AND r.command='enquiry.created' AND r.expected_version=0 AND r.resulting_version=1
 AND r.fingerprint_version=1 AND octet_length(r.fingerprint)=32 AND r.completed
 AND e.enquiry_id=$5 AND v.event_id=$6 AND v.at=$7 AND e.created_at=v.at),false)
 FROM softteros_enquiries.enquiry_command_receipts r
 JOIN softteros_enquiries.enquiry_events v ON v.organization_id=r.organization_id AND v.event_id=r.event_id AND v.enquiry_id=r.enquiry_id AND v.request_key=r.request_key
 JOIN softteros_enquiries.enquiries e ON e.organization_id=r.organization_id AND e.enquiry_id=r.enquiry_id
 WHERE r.organization_id=$1 AND r.membership_id=$2 AND r.request_key=$4`, org, member, actor, key, ack.EnquiryID, ack.EventID, ack.At).Scan(&count, &correct)
	if err != nil || count != 1 || !correct {
		t.Fatal("independent committed enquiry/event/receipt binding failed")
	}
	var events, receipts int
	if admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM softteros_enquiries.enquiry_events WHERE organization_id=$1 AND membership_id=$2 AND request_key=$3),(SELECT count(*) FROM softteros_enquiries.enquiry_command_receipts WHERE organization_id=$1 AND membership_id=$2 AND request_key=$3)`, org, member, key).Scan(&events, &receipts) != nil || events != 1 || receipts != 1 {
		t.Fatal("duplicate linked records")
	}
}

func TestIntegrationDemoCreationIndependentPermissionsAndRecovery(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	key := uniqueKey(t)
	body := demoCommand(t, "capture", "alex-create", key)
	first := createdResponse(t, request(f.handler, "POST", "/api/enquiries", body, f.token, f.csrf), 201, "capture")
	checkCreationRows(t, admin, "capture", "alex-create", "demo-alex", key, first.Acknowledgement)
	requireEmptyError(t, f.get("organization_id=capture&membership_id=alex-create"), 403)
	digest := businessDigest(t, admin)
	for range 2 {
		recovered := createdResponse(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", body, f.token, f.csrf), 200, "capture")
		if recovered.Acknowledgement != first.Acknowledgement || recovered.RequestID == first.RequestID {
			t.Fatal("recovery did not preserve original acknowledgement with fresh request")
		}
	}
	if businessDigest(t, admin) != digest {
		t.Fatal("recovery wrote business records")
	}
	requireCode(t, request(f.handler, "POST", "/api/enquiries", demoCommand(t, "meridian", "alex-meridian", uniqueKey(t)), f.token, f.csrf), 403, "creation_denied")
	for _, member := range []string{"alex-create-expired", "blair-create"} {
		requireCode(t, request(f.handler, "POST", "/api/enquiries", demoCommand(t, "capture", member, uniqueKey(t)), f.token, f.csrf), 403, "creation_denied")
	}
	requireCode(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", strings.Replace(body, "Tromsø", "Bergen", 1), f.token, f.csrf), 409, "creation_mismatch")
	requireCode(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", demoCommand(t, "capture", "alex-both", key), f.token, f.csrf), 409, "creation_unconfirmed")
	other := integrationHTTP(t, "blair")
	requireCode(t, request(other.handler, "POST", "/api/enquiries/creation-outcome", body, other.token, other.csrf), 403, "creation_denied")
	secondBody := demoCommand(t, "capture-other", "blair-create", key)
	requireCode(t, request(other.handler, "POST", "/api/enquiries/creation-outcome", secondBody, other.token, other.csrf), 409, "creation_unconfirmed")
	second := createdResponse(t, request(other.handler, "POST", "/api/enquiries", secondBody, other.token, other.csrf), 201, "capture-other")
	checkCreationRows(t, admin, "capture-other", "blair-create", "demo-blair", key, second.Acknowledgement)
}

func TestIntegrationDemoCreationConcurrentDuplicateRequests(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	key := uniqueKey(t)
	body := demoCommand(t, "capture", "alex-both", key)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- request(f.handler, "POST", "/api/enquiries", body, f.token, f.csrf)
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	success, duplicate := 0, 0
	var ack creationAcknowledgement
	for w := range results {
		if w.Code == 201 {
			success++
			ack = createdResponse(t, w, 201, "capture").Acknowledgement
		} else {
			requireCode(t, w, 409, "creation_request_used")
			duplicate++
		}
	}
	if success != 1 || duplicate != 1 {
		t.Fatal("concurrent key did not commit exactly once")
	}
	checkCreationRows(t, admin, "capture", "alex-both", "demo-alex", key, ack)
	digest := businessDigest(t, admin)
	for _, payload := range []string{body, strings.Replace(body, "Tromsø", "Bergen", 1)} {
		requireCode(t, request(f.handler, "POST", "/api/enquiries", payload, f.token, f.csrf), 409, "creation_request_used")
	}
	if businessDigest(t, admin) != digest {
		t.Fatal("duplicate modified records")
	}
	if f.get("organization_id=capture&membership_id=alex-both").Code != 200 {
		t.Fatal("independently granted intake denied")
	}
}

func creationEntitlement(t *testing.T, conn *pgx.Conn, present bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, release := context.WithTimeout(context.Background(), 3*time.Second)
		defer release()
		_ = tx.Rollback(cleanup)
	}()
	for _, q := range []string{`SELECT revision FROM softteros_access.actor_authority_fences WHERE actor_id='demo-alex' FOR UPDATE`, `SELECT revision FROM softteros_access.organization_authority_fences WHERE organization_id='capture' FOR UPDATE`} {
		if _, err = tx.Exec(ctx, q); err != nil {
			t.Fatal("fixture fence")
		}
	}
	q := `DELETE FROM softteros_access.membership_enquiry_capabilities WHERE organization_id='capture' AND membership_id='alex-create' AND capability='enquiries.create'`
	if present {
		q = `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES('capture','alex-create','enquiries.create')`
	}
	if _, err = tx.Exec(ctx, q); err != nil {
		t.Fatal("fixture entitlement")
	}
	if _, err = tx.Exec(ctx, `UPDATE softteros_access.organization_authority_fences SET revision=revision+1 WHERE organization_id='capture'`); err != nil {
		t.Fatal("fixture revision")
	}
	if tx.Commit(ctx) != nil {
		t.Fatal("fixture commit")
	}
}

func TestIntegrationDemoCreationFreshRecoveryAuthorization(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	body := demoCommand(t, "capture", "alex-create", uniqueKey(t))
	createdResponse(t, request(f.handler, "POST", "/api/enquiries", body, f.token, f.csrf), 201, "capture")
	digest := businessDigest(t, admin)
	creationEntitlement(t, admin, false)
	t.Cleanup(func() { creationEntitlement(t, admin, true) })
	requireCode(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", body, f.token, f.csrf), 403, "creation_denied")
	requireCode(t, request(f.handler, "POST", "/api/enquiries", demoCommand(t, "capture", "alex-create", uniqueKey(t)), f.token, f.csrf), 403, "creation_denied")
	if businessDigest(t, admin) != digest {
		t.Fatal("denied operation wrote records")
	}
	f.sessions.mu.Lock()
	f.sessions.active = map[[32]byte]session{}
	f.sessions.mu.Unlock()
	requireCode(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", body, f.token, f.csrf), 401, "session_required")
}

func TestIntegrationDemoCreationValidationCancellationAndStorage(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	digest := businessDigest(t, admin)
	body := demoCommand(t, "capture", "alex-create", uniqueKey(t))
	for _, bad := range []string{strings.Replace(body, "åsa+demo@example.test", "a<b@example.test", 1), strings.Replace(body, "åsa+demo@example.test", "a>b@example.test", 1), strings.Replace(body, "2025-06-01", "0000-01-01", 1), strings.Replace(body, "0001-01-01", "", 1)} {
		requireCode(t, request(f.handler, "POST", "/api/enquiries", bad, f.token, f.csrf), 422, "invalid_enquiry")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/enquiries", strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("Origin", f.sessions.origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-SoftterOs-Demo", "1")
	r.Header.Set("X-SoftterOs-CSRF", f.csrf)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: f.token})
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	requireCode(t, w, 503, "creation_failed")
	if businessDigest(t, admin) != digest {
		t.Fatal("invalid/cancelled call persisted records")
	}
	requireCode(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", body, f.token, f.csrf), 409, "creation_unconfirmed")
	if f.db.Close(context.Background()) != nil {
		t.Fatal("test pool close")
	}
	requireCode(t, request(f.handler, "POST", "/api/enquiries", body, f.token, f.csrf), 503, "creation_failed")
	requireCode(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", body, f.token, f.csrf), 503, "recovery_failed")
}

func TestIntegrationDemoCreationCommittedHTTPReplyLost(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	key := uniqueKey(t)
	body := demoCommand(t, "capture", "alex-create", key)
	// Test-only HTTP delivery boundary: real handler + FirstCreator + pgx commit,
	// with the successful response held entirely off the actual HTTP connection.
	// This is not a fabricated application error or general network certification.
	observed := make(chan *httptest.ResponseRecorder, 1)
	release := make(chan struct{})
	worker := make(chan error, 1)
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buffer := httptest.NewRecorder()
		f.handler.ServeHTTP(buffer, r)
		observed <- buffer
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			err = conn.Close()
		}
		worker <- err
	}))
	server.Start()
	defer server.Close()
	defer unblock()
	u, _ := url.Parse(server.URL)
	f.sessions.host = u.Host
	f.sessions.origin = server.URL
	r, err := http.NewRequest("POST", server.URL+"/api/enquiries", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", server.URL)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-SoftterOs-Demo", "1")
	r.Header.Set("X-SoftterOs-CSRF", f.csrf)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: f.token})
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	caller := make(chan error, 1)
	go func() {
		response, err := client.Do(r)
		if response != nil {
			_, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
			_ = response.Body.Close()
			if err == nil {
				err = readErr
			}
		}
		caller <- err
	}()
	var committed *httptest.ResponseRecorder
	select {
	case committed = <-observed:
	case <-time.After(10 * time.Second):
		t.Fatal("commit observation deadline")
	}
	ack := createdResponse(t, committed, 201, "capture").Acknowledgement
	checkCreationRows(t, admin, "capture", "alex-create", "demo-alex", key, ack) // Before releasing caller's loss.
	digest := businessDigest(t, admin)
	unblock()
	select {
	case err = <-caller:
		if err == nil {
			t.Fatal("client unexpectedly received success")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("caller did not finish")
	}
	select {
	case err = <-worker:
		if err != nil {
			t.Fatal("owned connection cleanup")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP worker not released")
	}
	f.sessions.host = "127.0.0.1:8080"
	f.sessions.origin = "http://127.0.0.1:8080"
	for range 2 {
		result := createdResponse(t, request(f.handler, "POST", "/api/enquiries/creation-outcome", body, f.token, f.csrf), 200, "capture")
		if result.Acknowledgement != ack {
			t.Fatal("lost reply recovery mismatch")
		}
	}
	if businessDigest(t, admin) != digest {
		t.Fatal("lost-reply recovery wrote records")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var open int
	if admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename=$1 AND xact_start IS NOT NULL`, f.config.RuntimeUser).Scan(&open) != nil || open != 0 {
		t.Fatal("open runtime transaction after recovery")
	}
}
