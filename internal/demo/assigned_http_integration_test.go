package demo

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func assignedGet(f *httpFixture, org, member, id string) *httptest.ResponseRecorder {
	q := url.Values{"organization_id": {org}, "membership_id": {member}, "enquiry_id": {id}}
	return request(f.handler, "GET", "/api/enquiries/assigned-summary?"+q.Encode(), "", f.token, f.csrf)
}

// All authority changes are offline fixture setup under the existing exclusive
// fences. HTTP continues to use the actual restricted login, never SET ROLE.
func assignedCapability(t *testing.T, f *reviewFixture, member, capability string, enabled bool) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var before bool
	if err := f.admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM softteros_access.membership_enquiry_capabilities WHERE organization_id=$1 AND membership_id=$2 AND capability=$3)`, f.org, member, capability).Scan(&before); err != nil {
		t.Fatal("capability observation failed")
	}
	apply := func(value bool) {
		reviewAuthorityWrite(t, f, func(ctx context.Context, tx pgx.Tx) error {
			query := `DELETE FROM softteros_access.membership_enquiry_capabilities WHERE organization_id=$1 AND membership_id=$2 AND capability=$3`
			if value {
				query = `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,$3) ON CONFLICT DO NOTHING`
			}
			_, err := tx.Exec(ctx, query, f.org, member, capability)
			return err
		})
	}
	apply(enabled)
	var once sync.Once
	restore := func() { once.Do(func() { apply(before) }) }
	t.Cleanup(restore)
	return restore
}

func assignedProjection(t *testing.T, w *httptest.ResponseRecorder, id, state string, version int, dated bool) {
	t.Helper()
	var outer map[string]json.RawMessage
	var body struct {
		Summary   map[string]any `json:"summary"`
		RequestID string         `json:"request_id"`
	}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &outer) != nil || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(outer) != 2 || len(body.Summary) != 7 || !validID(body.RequestID) {
		t.Fatalf("assigned projection shape/status: %d %s", w.Code, w.Body.String())
	}
	m := body.Summary
	if m["enquiry_id"] != id || m["state"] != state || m["version"] != float64(version) || m["destination"] != "Tromsø" || m["traveller_count"] != float64(2) {
		t.Fatal("independent assigned projection mismatch")
	}
	if dated {
		if m["travel_start"] != "0001-01-01" || m["travel_end"] != "2025-06-01" {
			t.Fatal("historical calendar dates changed")
		}
	} else if m["travel_start"] != nil || m["travel_end"] != nil {
		t.Fatal("absent dates must both be null")
	}
}

func TestIntegrationDemoAssignedIndependentAuthorityAndIsolation(t *testing.T) {
	for _, profile := range []string{"alex", "blair"} {
		t.Run(profile, func(t *testing.T) {
			f := newReviewFixture(t, profile)
			assignedCapability(t, f, f.member, "enquiries.read", false)
			requireCode(t, assignedGet(f.http, f.org, f.member, f.id), 404, "enquiry_unavailable")
			f.grant = grantReview(t, f, f.member)
			key := uniqueKey(t)
			ack := reviewAck(t, f.call(key, false), f, f.member)
			checkReviewRows(t, f, key, f.member, f.grant, ack.Acknowledgement)
			// Successful review and its eligible grant confer no assigned-read authority.
			requireCode(t, assignedGet(f.http, f.org, f.member, f.id), 404, "enquiry_unavailable")
			assignedCapability(t, f, f.member, "enquiries.read", true)
			restoreReview := assignedCapability(t, f, f.member, "enquiries.review", false)
			restoreCreate := assignedCapability(t, f, f.member, "enquiries.create", false)
			restoreIntake := assignedCapability(t, f, f.member, "enquiries.intake.read", false)
			before := businessDigest(t, f.admin)
			for range 2 {
				assignedProjection(t, assignedGet(f.http, f.org, f.member, f.id), f.id, "Under review", 2, true)
			}
			requireCode(t, f.http.get("organization_id="+f.org+"&membership_id="+f.member), 403, "intake_unavailable")
			requireCode(t, f.call(key, true), 403, "review_denied")
			requireCode(t, assignedGet(f.http, f.org, f.member, "absent-enquiry"), 404, "enquiry_unavailable")
			if profile == "alex" {
				assignedCapability(t, f, "alex-create", "enquiries.read", true)
				requireCode(t, assignedGet(f.http, f.org, "alex-create", f.id), 404, "enquiry_unavailable") // Same actor, wrong membership.
				requireCode(t, assignedGet(f.http, "meridian", "alex-meridian", f.id), 404, "enquiry_unavailable")
			}
			other := "alex"
			if profile == "alex" {
				other = "blair"
			}
			foreign := integrationHTTP(t, other)
			requireCode(t, assignedGet(foreign, f.org, f.member, f.id), 404, "enquiry_unavailable")
			foreignOrg, foreignMember := "capture", "alex-both"
			if other == "blair" {
				foreignOrg, foreignMember = "capture-other", "blair-create"
			}
			requireCode(t, assignedGet(foreign, foreignOrg, foreignMember, f.id), 404, "enquiry_unavailable")
			if businessDigest(t, f.admin) != before || originalCreationFacts(t, f) != f.creationFacts {
				t.Fatal("reads/denials modified business records")
			}
			restoreReview()
			restoreCreate()
			restoreIntake()
			if recovered := reviewAck(t, f.call(key, true), f, f.member); recovered.Acknowledgement != ack.Acknowledgement {
				t.Fatal("summary access changed historical acknowledgement")
			}
		})
	}
}

func TestIntegrationDemoAssignedCurrentAuthority(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	reviewAck(t, f.call(uniqueKey(t), false), f, f.member)
	assignedCapability(t, f, f.member, "enquiries.read", true)
	assignedProjection(t, assignedGet(f.http, f.org, f.member, f.id), f.id, "Under review", 2, true)
	before := businessDigest(t, f.admin)
	restoreRead := assignedCapability(t, f, f.member, "enquiries.read", false)
	requireCode(t, assignedGet(f.http, f.org, f.member, f.id), 404, "enquiry_unavailable")
	restoreRead()
	for _, change := range []string{"active=false", "revoked=true", "valid_until='2001-01-01+00'", "valid_from='9998-01-01+00'"} {
		t.Run(change, func(t *testing.T) {
			var active, revoked bool
			var from, until time.Time
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := f.admin.QueryRow(ctx, `SELECT active,revoked,valid_from,valid_until FROM softteros_access.memberships WHERE organization_id=$1 AND membership_id=$2`, f.org, f.member).Scan(&active, &revoked, &from, &until); err != nil {
				t.Fatal("membership observation failed")
			}
			t.Cleanup(func() {
				reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(c, `UPDATE softteros_access.memberships SET active=$3,revoked=$4,valid_from=$5,valid_until=$6 WHERE organization_id=$1 AND membership_id=$2`, f.org, f.member, active, revoked, from, until)
					return err
				})
			})
			reviewAuthorityWrite(t, f, func(c context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(c, `UPDATE softteros_access.memberships SET `+change+` WHERE organization_id=$1 AND membership_id=$2`, f.org, f.member)
				return err
			})
			requireCode(t, assignedGet(f.http, f.org, f.member, f.id), 404, "enquiry_unavailable")
		})
	}
	assignedProjection(t, assignedGet(f.http, f.org, f.member, f.id), f.id, "Under review", 2, true)
	if businessDigest(t, f.admin) != before {
		t.Fatal("authority denial changed business records")
	}
}

func TestIntegrationDemoAssignedQualifiedAndAbsentDates(t *testing.T) {
	h := integrationHTTP(t, "alex")
	f := &reviewFixture{http: h, admin: adminConnection(t, h.config), org: "capture", member: "alex-both", actor: "demo-alex"}
	body := strings.ReplaceAll(strings.ReplaceAll(demoCommand(t, f.org, f.member, uniqueKey(t)), `"0001-01-01"`, `""`), `"2025-06-01"`, `""`)
	f.id = createdResponse(t, request(h.handler, "POST", "/api/enquiries", body, h.token, h.csrf), 201, f.org).Acknowledgement.EnquiryID
	f.creationFacts = originalCreationFacts(t, f)
	f.grant = grantReview(t, f, f.member)
	reviewAck(t, f.call(uniqueKey(t), false), f, f.member)
	assignedCapability(t, f, f.member, "enquiries.read", true)
	assignedProjection(t, assignedGet(h, f.org, f.member, f.id), f.id, "Under review", 2, false)
	// Offline synthetic Qualified fixture, with every existing integrity trigger
	// enabled. This is not a qualification application operation or permission.
	grant, event, key := uniqueKey(t), uniqueKey(t), uniqueKey(t)
	reviewAuthorityWrite(t, f, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO softteros_access.enquiry_transition_grants VALUES($1,$2,$3,$4,$5,'enquiries.qualify',true,false,'2000-01-01+00','9999-01-01+00')`, f.org, grant, f.actor, f.member, f.id); err != nil {
			return err
		}
		var at time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO softteros_enquiries.enquiry_command_receipts(organization_id,membership_id,request_key,actor_id,command,expected_version,fingerprint_version,fingerprint,enquiry_id,event_id,resulting_version,completed,completed_at) VALUES($1,$2,$3,$4,'enquiry.qualified',2,1,decode(repeat('00',32),'hex'),$5,$6,3,true,$7)`, f.org, f.member, key, f.actor, f.id, event, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE softteros_enquiries.enquiries SET state='Qualified',version=3,last_changed_at=$3 WHERE organization_id=$1 AND enquiry_id=$2`, f.org, f.id, at); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO softteros_enquiries.enquiry_events(organization_id,event_id,enquiry_id,request_key,active_organization_id,actor_id,membership_id,grant_id,action,capability,outcome,actor_authority_revision,organization_authority_revision,previous_state,new_state,previous_assignee_membership_id,assignee_membership_id,previous_version,resulting_version,at) SELECT $1::text,$2::text,$3::text,$4::text,$1::text,$5::text,$6::text,$7::text,'enquiry.qualified','enquiries.qualify','success',a.revision,o.revision,'Under review','Qualified',$6::text,$6::text,2,3,$8::timestamptz FROM softteros_access.actor_authority_fences a,softteros_access.organization_authority_fences o WHERE a.actor_id=$5::text AND o.organization_id=$1::text`, f.org, event, f.id, key, f.actor, f.member, grant, at)
		return err
	})
	before := businessDigest(t, f.admin)
	assignedProjection(t, assignedGet(h, f.org, f.member, f.id), f.id, "Qualified", 3, false)
	if businessDigest(t, f.admin) != before || originalCreationFacts(t, f) != f.creationFacts {
		t.Fatal("Qualified read changed records")
	}
}

func TestIntegrationDemoAssignedCancellationAndStorageFailure(t *testing.T) {
	f := newReviewFixture(t, "alex")
	f.grant = grantReview(t, f, f.member)
	reviewAck(t, f.call(uniqueKey(t), false), f, f.member)
	assignedCapability(t, f, f.member, "enquiries.read", true)
	before := businessDigest(t, f.admin)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := assignedTestRequest(f.http.token, f.http.csrf).WithContext(ctx)
	r.URL.RawQuery = url.Values{"organization_id": {f.org}, "membership_id": {f.member}, "enquiry_id": {f.id}}.Encode()
	w := httptest.NewRecorder()
	f.http.handler.ServeHTTP(w, r)
	requireCode(t, w, 503, "enquiry_read_failed")
	assignedProjection(t, assignedGet(f.http, f.org, f.member, f.id), f.id, "Under review", 2, true)
	closeCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := f.http.db.Close(closeCtx); err != nil {
		t.Fatal("runtime close failed")
	}
	requireCode(t, assignedGet(f.http, f.org, f.member, f.id), 503, "enquiry_read_failed")
	if businessDigest(t, f.admin) != before {
		t.Fatal("failure changed business records")
	}
}
