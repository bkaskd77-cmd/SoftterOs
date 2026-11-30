package demo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type reviewFixture struct {
	http                                         *httpFixture
	admin                                        *pgx.Conn
	org, member, actor, id, grant, creationFacts string
}

func reviewBody(org, member, id, key string) string {
	b, _ := json.Marshal(map[string]any{"organization_id": org, "membership_id": member, "enquiry_id": id, "expected_version": 1, "request_key": key})
	return string(b)
}
func (f *reviewFixture) call(key string, recover bool) *httptest.ResponseRecorder {
	path := "/api/enquiries/start-review"
	if recover {
		path += "-outcome"
	}
	return request(f.http.handler, "POST", path, reviewBody(f.org, f.member, f.id, key), f.http.token, f.http.csrf)
}

func newReviewFixture(t *testing.T, profile string) *reviewFixture {
	t.Helper()
	h := integrationHTTP(t, profile)
	f := &reviewFixture{http: h, admin: adminConnection(t, h.config), org: "capture", member: "alex-both", actor: "demo-alex"}
	if profile == "blair" {
		f.org, f.member, f.actor = "capture-other", "blair-create", "demo-blair"
	}
	key := uniqueKey(t)
	a := createdResponse(t, request(h.handler, "POST", "/api/enquiries", demoCommand(t, f.org, f.member, key), h.token, h.csrf), 201, f.org).Acknowledgement
	f.id = a.EnquiryID
	checkCreationRows(t, f.admin, f.org, f.member, f.actor, key, a)
	// Creation must never provision a review grant, even with an entitlement.
	var grants int
	if f.admin.QueryRow(context.Background(), `SELECT count(*) FROM softteros_access.enquiry_transition_grants WHERE organization_id=$1 AND enquiry_id=$2`, f.org, f.id).Scan(&grants) != nil || grants != 0 {
		t.Fatal("creation granted review")
	}
	f.creationFacts = originalCreationFacts(t, f)
	return f
}
func originalCreationFacts(t *testing.T, f *reviewFixture) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var value string
	err := f.admin.QueryRow(ctx, `SELECT jsonb_build_object('creator',e.created_by,'membership',e.creator_membership_id,'created_at',e.created_at,
 'name',e.contact_name,'email',e.contact_email,'destination',e.destination,'count',e.traveller_count,'start',e.travel_start,'end',e.travel_end,
 'event',(SELECT to_jsonb(v) FROM softteros_enquiries.enquiry_events v WHERE v.organization_id=e.organization_id AND v.enquiry_id=e.enquiry_id AND v.resulting_version=1),
 'receipt',(SELECT to_jsonb(r) FROM softteros_enquiries.enquiry_command_receipts r WHERE r.organization_id=e.organization_id AND r.enquiry_id=e.enquiry_id AND r.command='enquiry.created'))::text
 FROM softteros_enquiries.enquiries e WHERE e.organization_id=$1 AND e.enquiry_id=$2`, f.org, f.id).Scan(&value)
	if err != nil {
		t.Fatal("creation observation failed")
	}
	return value
}

// Test-only privileged authority writer. It is never linked to HTTP provisioning.
func reviewAuthorityWrite(t *testing.T, f *reviewFixture, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := f.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, release := context.WithTimeout(context.Background(), 3*time.Second)
		defer release()
		_ = tx.Rollback(cleanup)
	}()
	if _, err = tx.Exec(ctx, `SELECT revision FROM softteros_access.actor_authority_fences WHERE actor_id=$1 FOR UPDATE`, f.actor); err != nil {
		t.Fatal("writer actor fence")
	}
	if _, err = tx.Exec(ctx, `SELECT revision FROM softteros_access.organization_authority_fences WHERE organization_id=$1 FOR UPDATE`, f.org); err != nil {
		t.Fatal("writer organization fence")
	}
	if err = write(ctx, tx); err != nil {
		t.Fatalf("test authority fixture: %v", err)
	}
	if _, err = tx.Exec(ctx, `UPDATE softteros_access.organization_authority_fences SET revision=revision+1 WHERE organization_id=$1`, f.org); err != nil {
		t.Fatal("writer revision")
	}
	if tx.Commit(ctx) != nil {
		t.Fatal("writer commit")
	}
}
func grantReview(t *testing.T, f *reviewFixture, member string) string {
	t.Helper()
	id := uniqueKey(t)
	reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(c, `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.review') ON CONFLICT DO NOTHING`, f.org, member); err != nil {
			return err
		}
		_, err := tx.Exec(c, `INSERT INTO softteros_access.enquiry_transition_grants VALUES($1,$2,$3,$4,$5,'enquiries.review',true,false,'2000-01-01+00','9999-01-01+00')`, f.org, id, f.actor, member, f.id)
		return err
	})
	return id
}
func reviewAck(t *testing.T, w *httptest.ResponseRecorder, f *reviewFixture, member string) reviewResponse {
	t.Helper()
	var result reviewResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("expected review confirmation, received %d %s", w.Code, w.Body.String())
	}
	a := result.Acknowledgement
	if a.OrganizationID != f.org || a.EnquiryID != f.id || a.AssigneeMembershipID != member || a.State != "Under review" || a.Version != 2 || !validID(a.EventID) || a.At.IsZero() || a.At.Nanosecond()%1000 != 0 || !validID(result.RequestID) {
		t.Fatal("historical review acknowledgement mismatch")
	}
	var outer map[string]json.RawMessage
	_ = json.Unmarshal(w.Body.Bytes(), &outer)
	var fields map[string]any
	_ = json.Unmarshal(outer["acknowledgement"], &fields)
	if len(outer) != 2 || len(fields) != 7 {
		t.Fatal("unexpected review response fields")
	}
	return result
}
func checkReviewRows(t *testing.T, f *reviewFixture, key, member, grant string, a reviewAcknowledgement) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var correct bool
	var count int
	err := f.admin.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(e.state='Under review' AND e.version=2 AND e.assignee_membership_id=$3
 AND v.actor_id=$4 AND v.membership_id=$3 AND v.grant_id=$5 AND v.active_organization_id=$1 AND v.capability='enquiries.review'
 AND v.action='enquiry.review_started' AND v.previous_state='New' AND v.new_state='Under review' AND v.previous_version=1 AND v.resulting_version=2
 AND v.previous_assignee_membership_id IS NULL AND v.assignee_membership_id=$3 AND v.actor_authority_revision>0 AND v.organization_authority_revision>0
 AND r.actor_id=$4 AND r.command='enquiry.review_started' AND r.expected_version=1 AND r.resulting_version=2 AND r.completed
 AND r.fingerprint_version=1 AND octet_length(r.fingerprint)=32 AND v.event_id=$7 AND v.at=$8 AND e.last_changed_at=v.at),false)
 FROM softteros_enquiries.enquiries e JOIN softteros_enquiries.enquiry_events v ON v.organization_id=e.organization_id AND v.enquiry_id=e.enquiry_id
 JOIN softteros_enquiries.enquiry_command_receipts r ON r.organization_id=v.organization_id AND r.enquiry_id=v.enquiry_id AND r.event_id=v.event_id AND r.request_key=v.request_key AND r.membership_id=v.membership_id
 WHERE e.organization_id=$1 AND e.enquiry_id=$2 AND r.membership_id=$3 AND r.request_key=$6`, f.org, f.id, member, f.actor, grant, key, a.EventID, a.At).Scan(&count, &correct)
	if err != nil || count != 1 || !correct {
		t.Fatal("independent committed review binding failed")
	}
	var events, receipts int
	if f.admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM softteros_enquiries.enquiry_events WHERE organization_id=$1 AND enquiry_id=$2 AND action='enquiry.review_started'),(SELECT count(*) FROM softteros_enquiries.enquiry_command_receipts WHERE organization_id=$1 AND enquiry_id=$2 AND command='enquiry.review_started')`, f.org, f.id).Scan(&events, &receipts) != nil || events != 1 || receipts != 1 {
		t.Fatal("review was not committed exactly once")
	}
	if originalCreationFacts(t, f) != f.creationFacts {
		t.Fatal("original creation records changed")
	}
}

func TestIntegrationDemoReviewIndependentAuthorityAndTenants(t *testing.T) {
	for _, profile := range []string{"alex", "blair"} {
		f := newReviewFixture(t, profile)
		digest := businessDigest(t, f.admin)
		requireCode(t, f.call(uniqueKey(t), false), 403, "review_denied")
		if digest != businessDigest(t, f.admin) {
			t.Fatal("denial wrote records")
		}
		f.grant = grantReview(t, f, f.member)
		if profile == "alex" {
			grantReview(t, f, "alex-create-expired")
			requireCode(t, request(f.http.handler, "POST", "/api/enquiries/start-review", reviewBody(f.org, "alex-create-expired", f.id, uniqueKey(t)), f.http.token, f.http.csrf), 403, "review_denied")
		}
		reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(c, `DELETE FROM softteros_access.membership_enquiry_capabilities WHERE organization_id=$1 AND membership_id=$2 AND capability='enquiries.review'`, f.org, f.member)
			return err
		})
		requireCode(t, f.call(uniqueKey(t), false), 403, "review_denied") // Eligible grant plus create/intake still insufficient.
		reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(c, `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.review')`, f.org, f.member)
			return err
		})
		key := uniqueKey(t)
		first := reviewAck(t, f.call(key, false), f, f.member)
		checkReviewRows(t, f, key, f.member, f.grant, first.Acknowledgement)
		digest = businessDigest(t, f.admin)
		for range 2 {
			got := reviewAck(t, f.call(key, true), f, f.member)
			if got.Acknowledgement != first.Acknowledgement || got.RequestID == first.RequestID {
				t.Fatal("historical recovery identity changed")
			}
		}
		requireCode(t, f.call(uniqueKey(t), true), 409, "review_unconfirmed")
		if digest != businessDigest(t, f.admin) {
			t.Fatal("recovery wrote records")
		}
		otherProfile := "blair"
		if profile == "blair" {
			otherProfile = "alex"
		}
		other := integrationHTTP(t, otherProfile)
		requireCode(t, request(other.handler, "POST", "/api/enquiries/start-review-outcome", reviewBody(f.org, f.member, f.id, key), other.token, other.csrf), 403, "review_denied")
	}
}

func TestIntegrationDemoReviewIneligibleAndAmbiguousGrants(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	digest := businessDigest(t, f.admin)
	for _, change := range []string{"revoked=true", "active=false", "valid_until='2001-01-01+00'", "valid_from='9998-01-01+00'"} {
		reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET `+change+` WHERE organization_id=$1 AND grant_id=$2`, f.org, f.grant)
			return err
		})
		requireCode(t, f.call(uniqueKey(t), false), 403, "review_denied")
		requireCode(t, f.call(uniqueKey(t), true), 403, "review_denied")
		reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET active=true,revoked=false,valid_from='2000-01-01+00',valid_until='9999-01-01+00' WHERE organization_id=$1 AND grant_id=$2`, f.org, f.grant)
			return err
		})
	}
	second := grantReview(t, f, f.member)
	requireCode(t, f.call(uniqueKey(t), false), 403, "review_denied")
	reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET revoked=true WHERE organization_id=$1 AND grant_id=$2`, f.org, second)
		return err
	})
	requireCode(t, f.call(uniqueKey(t), true), 409, "review_unconfirmed") // Positive current-authority control, no mutation.
	if digest != businessDigest(t, f.admin) {
		t.Fatal("grant denials changed business history")
	}
	for _, binding := range []struct {
		name, member, capability string
	}{
		{"wrong capability", "alex-both", "enquiries.qualify"},
		{"wrong membership", "alex-create", "enquiries.review"},
	} {
		t.Run(binding.name, func(t *testing.T) {
			// Fresh creation has no grant. Insert only the intended negative binding;
			// never rebind a grant or leave an eligible default grant beside it.
			f := newReviewFixture(t, "alex")
			f.grant = uniqueKey(t)
			reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
				// Keep the requested membership's review entitlement valid and the
				// differently bound grant otherwise usable by its own membership.
				if _, err := tx.Exec(c, `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.review'),($1,$3,$4) ON CONFLICT DO NOTHING`, f.org, f.member, binding.member, binding.capability); err != nil {
					return err
				}
				_, err := tx.Exec(c, `INSERT INTO softteros_access.enquiry_transition_grants VALUES($1,$2,$3,$4,$5,$6,true,false,'2000-01-01+00','9999-01-01+00')`, f.org, f.grant, f.actor, binding.member, f.id, binding.capability)
				return err
			})
			digest := businessDigest(t, f.admin)
			requireCode(t, f.call(uniqueKey(t), false), 403, "review_denied")
			requireCode(t, f.call(uniqueKey(t), true), 403, "review_denied")
			if digest != businessDigest(t, f.admin) {
				t.Fatal("grant denials changed business history")
			}
		})
	}
}

func TestIntegrationDemoReviewOriginalGrantRequiredForRecovery(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	key := uniqueKey(t)
	first := reviewAck(t, f.call(key, false), f, f.member)
	digest := businessDigest(t, f.admin)
	replacement := grantReview(t, f, f.member)
	reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET revoked=true WHERE organization_id=$1 AND grant_id=$2`, f.org, f.grant)
		return err
	})
	requireCode(t, f.call(key, true), 403, "review_denied") // Sole eligible replacement cannot recover original event.
	reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET revoked=(grant_id=$3) WHERE organization_id=$1 AND grant_id IN ($2,$3)`, f.org, f.grant, replacement)
		return err
	})
	if reviewAck(t, f.call(key, true), f, f.member).Acknowledgement != first.Acknowledgement {
		t.Fatal("original grant recovery failed")
	}
	reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET valid_until=clock_timestamp() WHERE organization_id=$1 AND grant_id=$2`, f.org, f.grant)
		return err
	})
	requireCode(t, f.call(key, true), 403, "review_denied")
	if digest != businessDigest(t, f.admin) {
		t.Fatal("recovery changed records")
	}
}

func TestIntegrationDemoReviewDuplicateAndStaleRequests(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	key := uniqueKey(t)
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; responses <- f.call(key, false) }()
	}
	close(start)
	wg.Wait()
	close(responses)
	wins, duplicates := 0, 0
	var a reviewAcknowledgement
	for response := range responses {
		if response.Code == 200 {
			wins++
			a = reviewAck(t, response, f, f.member).Acknowledgement
		} else {
			requireCode(t, response, 409, "review_request_used")
			duplicates++
		}
	}
	if wins != 1 || duplicates != 1 {
		t.Fatal("same-key commands did not commit once")
	}
	checkReviewRows(t, f, key, f.member, f.grant, a)
	digest := businessDigest(t, f.admin)
	requireCode(t, f.call(key, false), 409, "review_request_used")
	requireCode(t, f.call(uniqueKey(t), false), 409, "review_conflict")
	if digest != businessDigest(t, f.admin) {
		t.Fatal("duplicate/stale request left partial writes")
	}
}

func TestIntegrationDemoReviewCompetingMemberships(t *testing.T) {
	f := newReviewFixture(t, "alex")
	members := []string{"alex-both", "alex-create"}
	grants := []string{grantReview(t, f, members[0]), grantReview(t, f, members[1])}
	keys := []string{uniqueKey(t), uniqueKey(t)}
	type result struct {
		i int
		w *httptest.ResponseRecorder
	}
	out := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			out <- result{i, request(f.http.handler, "POST", "/api/enquiries/start-review", reviewBody(f.org, members[i], f.id, keys[i]), f.http.token, f.http.csrf)}
		}(i)
	}
	close(start)
	wg.Wait()
	close(out)
	wins, losers := 0, 0
	for r := range out {
		if r.w.Code == 200 {
			wins++
			a := reviewAck(t, r.w, f, members[r.i]).Acknowledgement
			checkReviewRows(t, f, keys[r.i], members[r.i], grants[r.i], a)
		} else {
			losers++
			requireCode(t, r.w, 409, "review_conflict")
			var count int
			if f.admin.QueryRow(context.Background(), `SELECT count(*) FROM softteros_enquiries.enquiry_command_receipts WHERE organization_id=$1 AND membership_id=$2 AND request_key=$3`, f.org, members[r.i], keys[r.i]).Scan(&count) != nil || count != 0 {
				t.Fatal("loser receipt survived rollback")
			}
		}
	}
	if wins != 1 || losers != 1 {
		t.Fatal("competing memberships did not resolve one claim")
	}
}

func TestIntegrationDemoReviewCancellationStorageAndRestrictedRole(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	digest := businessDigest(t, f.admin)
	err := f.http.db.WithTx(context.Background(), pg.Scope{ActorID: f.actor, OrganizationID: f.org}, func(c context.Context, tx pg.Executor) error {
		_, err := tx.Exec(c, `UPDATE softteros_access.enquiry_transition_grants SET revoked=true WHERE organization_id=$1 AND grant_id=$2`, f.org, f.grant)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatal("runtime authority write was not permission-denied")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/enquiries/start-review", strings.NewReader(reviewBody(f.org, f.member, f.id, uniqueKey(t)))).WithContext(ctx)
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-SoftterOs-Demo", "1")
	r.Header.Set("X-SoftterOs-CSRF", f.http.csrf)
	r.Header.Set("Cookie", CookieName+"="+f.http.token)
	w := httptest.NewRecorder()
	f.http.handler.ServeHTTP(w, r)
	requireCode(t, w, 503, "review_failed")
	requireCode(t, f.call(uniqueKey(t), true), 409, "review_unconfirmed")
	if digest != businessDigest(t, f.admin) {
		t.Fatal("cancelled command changed records")
	}
	if f.http.db.Close(context.Background()) != nil {
		t.Fatal("owned pool close failed")
	}
	requireCode(t, f.call(uniqueKey(t), false), 503, "review_failed")
	requireCode(t, f.call(uniqueKey(t), true), 503, "review_recovery_failed")
}

func TestIntegrationDemoReviewCommittedHTTPReplyLost(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	admin := f.admin
	key := uniqueKey(t)
	body := reviewBody(f.org, f.member, f.id, key)
	// Test-only HTTP delivery boundary: real handler + ReviewStarter + pgx commit,
	// with the successful response held entirely off the actual HTTP connection.
	// This is not a fabricated application error or general network certification.
	observed := make(chan *httptest.ResponseRecorder, 1)
	release := make(chan struct{})
	worker := make(chan error, 1)
	callerDone := make(chan struct{})
	workerDone := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(workerDone)
		buffer := httptest.NewRecorder()
		f.http.handler.ServeHTTP(buffer, r)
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
	f.http.sessions.host = u.Host
	f.http.sessions.origin = server.URL
	r, err := http.NewRequest("POST", server.URL+"/api/enquiries/start-review", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", server.URL)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-SoftterOs-Demo", "1")
	r.Header.Set("X-SoftterOs-CSRF", f.http.csrf)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: f.http.token})
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	caller := make(chan error, 1)
	go func() {
		defer close(callerDone)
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
	defer func() {
		unblock()
		select {
		case <-callerDone:
		case <-time.After(16 * time.Second):
			t.Error("caller cleanup deadline")
		}
		select {
		case <-workerDone:
		case <-time.After(11 * time.Second):
			t.Error("HTTP worker cleanup deadline")
		}
	}()
	var committed *httptest.ResponseRecorder
	select {
	case committed = <-observed:
	case <-time.After(10 * time.Second):
		t.Fatal("commit observation deadline")
	}
	ack := reviewAck(t, committed, f, f.member).Acknowledgement
	checkReviewRows(t, f, key, f.member, f.grant, ack) // Before releasing caller's loss.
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
	f.http.sessions.host = "127.0.0.1:8080"
	f.http.sessions.origin = "http://127.0.0.1:8080"
	for range 2 {
		result := reviewAck(t, request(f.http.handler, "POST", "/api/enquiries/start-review-outcome", body, f.http.token, f.http.csrf), f, f.member)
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
	if admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename=$1 AND xact_start IS NOT NULL`, f.http.config.RuntimeUser).Scan(&open) != nil || open != 0 {
		t.Fatal("open runtime transaction after recovery")
	}
}
