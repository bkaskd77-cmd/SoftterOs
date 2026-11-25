package postgres

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type intakeFixture struct {
	*persistentFixture
	request application.ReadRequest
}

func newIntakeFixture(t *testing.T, name string) *intakeFixture {
	t.Helper()
	f := &intakeFixture{persistentFixture: persistent(t, "intake-"+name)}
	f.request = application.ReadRequest{ActorID: f.r.ActorID, OrganizationID: f.r.OrganizationID, MembershipID: f.r.MembershipID, RequestID: "list-" + name}
	f.entitle(t, f.request)
	return f
}
func (f *intakeFixture) entitle(t *testing.T, r application.ReadRequest) {
	t.Helper()
	tx := f.writer(t, f.admin, false)
	execAuthority(t, tx, "INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.intake.read')", r.OrganizationID, r.MembershipID)
	commitAuthority(t, tx)
}
func (f *intakeFixture) reader(t *testing.T, r application.ReadRequest, wrap func(pg.Executor) pg.Executor) *IntakeReader {
	t.Helper()
	identity := readIdentityFunc(func(ctx context.Context, q ReadIdentityRequest) (ReadAttestation, error) {
		if err := ctx.Err(); err != nil {
			return ReadAttestation{}, err
		}
		if q != (ReadIdentityRequest{ActorID: r.ActorID, RequestID: r.RequestID}) {
			return ReadAttestation{}, errors.New("fixture identity/request mismatch")
		}
		return validReadAttestation(r), nil
	})
	reader, err := NewIntakeReader(f.db, identity)
	if err != nil {
		t.Fatal(err)
	}
	reader.db = creationFixtureBoundary{db: f.db, role: f.role, wrap: wrap}
	return reader
}
func (f *intakeFixture) seed(t *testing.T, id string, version int64, destination string) {
	t.Helper()
	r, events := namedFixture(version, "intake-"+id, f.request.OrganizationID)
	r.ID, r.Input.Destination = id, destination
	for i := range events {
		events[i].EnquiryID = id
	}
	seed(t, f.admin, r, events)
}
func intakeIDs(page application.IntakePage) []string {
	ids := make([]string, len(page.Items))
	for i, item := range page.Items {
		ids[i] = item.EnquiryID
	}
	return ids
}

// All hooks, privileged seeding and effective-role switching are test plumbing.
// The rows wrapper pauses the real driver's stream without changing SQL/results.
type observedIntake struct {
	pg.Executor
	before     readQueryHook
	afterScan  func(context.Context, int, pg.Executor) error
	afterClose func()
}

func (o observedIntake) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("intake performed an Exec")
}
func (o observedIntake) Query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	if q != intakePageSQL {
		panic("intake issued another page query")
	}
	if o.before != nil {
		if err := o.before(ctx, q, o.Executor); err != nil {
			return nil, err
		}
	}
	rows, err := o.Executor.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return &observedIntakeRows{Rows: rows, ctx: ctx, executor: o.Executor, after: o.afterScan, closed: o.afterClose}, nil
}

type observedIntakeRows struct {
	pgx.Rows
	ctx      context.Context
	executor pg.Executor
	after    func(context.Context, int, pg.Executor) error
	closed   func()
	n        int
	didClose bool
}

func (r *observedIntakeRows) Scan(dest ...any) error {
	if err := r.Rows.Scan(dest...); err != nil {
		return err
	}
	r.n++
	if r.after != nil {
		return r.after(r.ctx, r.n, r.executor)
	}
	return nil
}
func (r *observedIntakeRows) Close() {
	r.Rows.Close()
	if !r.didClose {
		r.didClose = true
		if r.closed != nil {
			r.closed()
		}
	}
}

func TestIntegrationIntakeScopeAndProjection(t *testing.T) {
	f := newIntakeFixture(t, "scope")
	foreign := newIntakeFixture(t, "foreign")
	f.seed(t, "A-common", 1, "Owned historical trip")
	f.seed(t, "B-review", 2, "Excluded reviewed trip")
	f.seed(t, "C-qualified", 3, "Excluded qualified trip")
	foreign.seed(t, "A-common", 1, "Foreign trip")
	foreign.seed(t, "X-foreign-only", 1, "Foreign only")
	before, foreignBefore := recoverySnapshot(t, f.persistentFixture), recoverySnapshot(t, foreign.persistentFixture)
	r := f.reader(t, f.request, nil)
	page, err := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	want := application.IntakePage{Items: []application.IntakeSummary{{EnquiryID: "A-common", State: enquiries.StateNew, Version: 1, Destination: "Owned historical trip", TravellerCount: 3, TravelStart: "2020-02-29", TravelEnd: "2020-03-02"}}}
	if err != nil || !reflect.DeepEqual(page, want) {
		t.Fatal("wrong tenant/state/projection", err)
	}
	fr := foreign.reader(t, foreign.request, nil)
	other, err := fr.ListIntake(context.Background(), foreign.request, application.IntakePageRequest{})
	if err != nil || len(other.Items) != 2 || other.Items[0].Destination != "Foreign trip" {
		t.Fatal("distinct actor/tenant positive control failed", err)
	}
	// Another current member of the same actor has independent entitlement.
	second := f.request
	second.MembershipID = "intake-second-membership"
	tx := f.writer(t, f.admin, false)
	execAuthority(t, tx, "INSERT INTO softteros_access.memberships VALUES($1,$2,$3,true,false,'2000-01-01+00','9999-01-01+00')", second.OrganizationID, second.MembershipID, second.ActorID)
	commitAuthority(t, tx)
	secondReader := f.reader(t, second, nil)
	p, e := secondReader.ListIntake(context.Background(), second, application.IntakePageRequest{})
	emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
	f.entitle(t, second)
	p, e = secondReader.ListIntake(context.Background(), second, application.IntakePageRequest{})
	if e != nil || !reflect.DeepEqual(p, want) {
		t.Fatal("second independently entitled membership denied", e)
	}
	wrongActor, wrongOrg := f.request, f.request
	wrongActor.ActorID = foreign.request.ActorID
	wrongOrg.OrganizationID = foreign.request.OrganizationID
	for _, request := range []application.ReadRequest{wrongActor, wrongOrg, {ActorID: f.request.ActorID, OrganizationID: f.request.OrganizationID, MembershipID: "missing-member", RequestID: "missing-member-request"}} {
		p, e := f.reader(t, request, nil).ListIntake(context.Background(), request, application.IntakePageRequest{})
		emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
	}
	// The actual restricted query exposes only its narrow projection, even though
	// those historical enquiries contain populated contacts and audit records.
	err = f.db.WithTx(context.Background(), pg.Scope{ActorID: f.request.ActorID, OrganizationID: f.request.OrganizationID}, func(ctx context.Context, e pg.Executor) error {
		if err := restricted(ctx, e, f.role); err != nil {
			return err
		}
		rows, err := e.Query(ctx, intakePageSQL, f.request.OrganizationID, "New", "", 2)
		if err != nil {
			return err
		}
		defer rows.Close()
		var fields []string
		for _, field := range rows.FieldDescriptions() {
			fields = append(fields, field.Name)
		}
		if !reflect.DeepEqual(fields, []string{"organization_id", "enquiry_id", "state", "version", "destination", "traveller_count", "travel_start", "travel_end"}) || !rows.Next() {
			return errors.New("intake query projection changed")
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if recoverySnapshot(t, f.persistentFixture) != before || recoverySnapshot(t, foreign.persistentFixture) != foreignBefore {
		t.Fatal("intake modified business records")
	}
}

func TestIntegrationIntakePagination(t *testing.T) {
	f := newIntakeFixture(t, "pages")
	r := f.reader(t, f.request, nil)
	p, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	if e != nil || len(p.Items) != 0 || p.NextAfterEnquiryID != "" {
		t.Fatal("authorized empty queue failed", e)
	}
	for _, id := range []string{"z-last", "a-lower", "A-upper", "0-digit", "Z-upper"} {
		f.seed(t, id, 1, "Page "+id)
	}
	first, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{Limit: 2})
	if e != nil || !reflect.DeepEqual(intakeIDs(first), []string{"0-digit", "A-upper"}) || first.NextAfterEnquiryID != "A-upper" {
		t.Fatal("C ordering or lookahead boundary wrong", e)
	}
	second, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{Limit: 2, AfterEnquiryID: first.NextAfterEnquiryID})
	if e != nil || !reflect.DeepEqual(intakeIDs(second), []string{"Z-upper", "a-lower"}) || second.NextAfterEnquiryID != "a-lower" {
		t.Fatal("page skipped lookahead or repeated boundary", e)
	}
	last, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{Limit: 1, AfterEnquiryID: second.NextAfterEnquiryID})
	if e != nil || !reflect.DeepEqual(intakeIDs(last), []string{"z-last"}) || last.NextAfterEnquiryID != "" {
		t.Fatal("exact final page produced cursor", e)
	}
	foreign := newIntakeFixture(t, "cursor-foreign")
	foreign.seed(t, "B-foreign", 1, "Never visible")
	for _, cursor := range []string{"B-foreign", "B-nonexistent"} {
		p, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{Limit: 100, AfterEnquiryID: cursor})
		if e != nil || !reflect.DeepEqual(intakeIDs(p), []string{"Z-upper", "a-lower", "z-last"}) || p.NextAfterEnquiryID != "" {
			t.Fatal("cursor became a resource lookup or crossed tenant", e)
		}
	}
	f.seed(t, "1-inserted-behind", 1, "Refresh required")
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{AfterEnquiryID: first.NextAfterEnquiryID})
	if e != nil || !reflect.DeepEqual(intakeIDs(p), []string{"Z-upper", "a-lower", "z-last"}) {
		t.Fatal("fresh page did not preserve exclusive boundary", e)
	}
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	if e != nil || len(p.Items) != 6 || p.Items[1].EnquiryID != "1-inserted-behind" {
		t.Fatal("refresh missed behind-cursor insertion", e)
	}
	for i := 0; i < 96; i++ {
		f.seed(t, fmt.Sprintf("M-%03d", i), 1, "Bounded page")
	}
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	if e != nil || len(p.Items) != 25 || p.NextAfterEnquiryID != p.Items[24].EnquiryID {
		t.Fatal("default page size wrong", e)
	}
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{Limit: 100})
	if e != nil || len(p.Items) != 100 || p.NextAfterEnquiryID != p.Items[99].EnquiryID {
		t.Fatal("maximum page size wrong", e)
	}
}

const removeIntakeEntitlement = `DELETE FROM softteros_access.membership_enquiry_capabilities WHERE organization_id=$1 AND membership_id=$2 AND capability='enquiries.intake.read'`

func TestIntegrationIntakeCurrentAuthority(t *testing.T) {
	f := newIntakeFixture(t, "authority")
	f.seed(t, "New-owned", 1, "Authorized trip")
	r := f.reader(t, f.request, nil)
	good := r.identity
	for _, tc := range []struct {
		name string
		edit func(*ReadAttestation)
	}{
		{"disabled", func(a *ReadAttestation) { a.Actor.Authenticated = false }}, {"nonhuman", func(a *ReadAttestation) { a.Actor.Human = false }},
		{"wrong actor", func(a *ReadAttestation) { a.Actor.ID = "another-actor" }}, {"wrong request", func(a *ReadAttestation) { a.RequestID = "stale-request" }},
		{"missing", func(a *ReadAttestation) { *a = ReadAttestation{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.identity = readIdentityFunc(func(context.Context, ReadIdentityRequest) (ReadAttestation, error) {
				a := validReadAttestation(f.request)
				tc.edit(&a)
				return a, nil
			})
			p, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
			emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
		})
	}
	r.identity = readIdentityFunc(func(context.Context, ReadIdentityRequest) (ReadAttestation, error) {
		return ReadAttestation{}, errors.New("private provider details")
	})
	p, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	emptyIntake(t, p, e, application.ErrEnquiryReadFailed)
	if strings.Contains(e.Error(), "private") {
		t.Fatal("identity diagnostics leaked")
	}
	r.identity = good
	tx := f.writer(t, f.admin, false)
	execAuthority(t, tx, removeIntakeEntitlement, f.request.OrganizationID, f.request.MembershipID)
	execAuthority(t, tx, "INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.review'),($1,$2,'enquiries.qualify'),($1,$2,'enquiries.read')", f.request.OrganizationID, f.request.MembershipID)
	commitAuthority(t, tx)
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
	admin := f.reader(t, f.request, nil)
	admin.db = f.db
	p, e = admin.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
	f.entitle(t, f.request)
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	if e != nil || len(p.Items) != 1 {
		t.Fatal("restored intake positive control failed", e)
	}
	for _, tc := range []struct{ name, fields string }{{"inactive", "active=false"}, {"revoked", "revoked=true"}, {"expired", "valid_until=clock_timestamp()"}, {"premature", "valid_from=clock_timestamp()+interval '1 hour'"}} {
		t.Run(tc.name, func(t *testing.T) {
			tx := f.writer(t, f.admin, false)
			execAuthority(t, tx, "UPDATE softteros_access.memberships SET active=true,revoked=false,valid_from='2000-01-01+00',valid_until='9999-01-01+00' WHERE organization_id=$1 AND membership_id=$2", f.request.OrganizationID, f.request.MembershipID)
			execAuthority(t, tx, "UPDATE softteros_access.memberships SET "+tc.fields+" WHERE organization_id=$1 AND membership_id=$2", f.request.OrganizationID, f.request.MembershipID)
			commitAuthority(t, tx)
			p, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
			emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
		})
	}
}

type intakeCompletion struct {
	page application.IntakePage
	err  error
}

func completedIntake(t *testing.T, done <-chan intakeCompletion) intakeCompletion {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(6 * time.Second):
		t.Fatal("intake worker exceeded deadline")
		return intakeCompletion{}
	}
}

func TestIntegrationIntakeRevocationOrdering(t *testing.T) {
	for _, mode := range []string{"revocation-first", "expiry-while-waiting", "read-first"} {
		t.Run(mode, func(t *testing.T) {
			f := newIntakeFixture(t, mode)
			f.seed(t, "New-queue", 1, "Fenced queue")
			peer := assignedReadPeer(t, &assignedReadFixture{persistentFixture: f.persistentFixture})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pid := make(chan uint32, 1)
			if mode != "read-first" {
				writer := f.writer(t, peer, false)
				if mode == "revocation-first" {
					execAuthority(t, writer, removeIntakeEntitlement, f.request.OrganizationID, f.request.MembershipID)
				}
				r := f.reader(t, f.request, observeAssignedRead(assignedReadPID(creationFenceSQL, pid), nil))
				original := r.identity
				var calls atomic.Int32
				r.identity = readIdentityFunc(func(ctx context.Context, q ReadIdentityRequest) (ReadAttestation, error) {
					calls.Add(1)
					return original.CurrentEnquiryRead(ctx, q)
				})
				done := startAssignedReadWork(t, func() intakeCompletion {
					p, e := r.ListIntake(ctx, f.request, application.IntakePageRequest{})
					return intakeCompletion{p, e}
				})
				waitAssignedBlocked(t, f.admin, authorityPID(t, pid), peer.PgConn().PID())
				if calls.Load() != 0 {
					t.Fatal("intake attested before fence acquisition")
				}
				if mode == "expiry-while-waiting" {
					execAuthority(t, writer, "UPDATE softteros_access.memberships SET valid_until=clock_timestamp() WHERE organization_id=$1 AND membership_id=$2", f.request.OrganizationID, f.request.MembershipID)
				}
				commitAuthority(t, writer)
				result := completedIntake(t, done)
				emptyIntake(t, result.page, result.err, application.ErrEnquiryUnavailable)
			} else {
				paused, release, resume := pauseWriter(t)
				defer resume()
				r := f.reader(t, f.request, func(e pg.Executor) pg.Executor {
					return observedIntake{Executor: e, before: assignedReadPID(intakePageSQL, pid), afterScan: func(ctx context.Context, n int, _ pg.Executor) error {
						if n == 1 {
							return pauseAt(ctx, paused, release)
						}
						return nil
					}}
				})
				done := startAssignedReadWork(t, func() intakeCompletion {
					p, e := r.ListIntake(ctx, f.request, application.IntakePageRequest{})
					return intakeCompletion{p, e}
				})
				reachedWrite(t, paused)
				writerDone := startAssignedReadWork(t, func() error {
					return revokeAfterFences(ctx, peer, f.persistentFixture, authz.CapabilityReadEnquiryIntake)
				})
				waitAssignedBlocked(t, f.admin, peer.PgConn().PID(), authorityPID(t, pid))
				resume()
				result := completedIntake(t, done)
				if result.err != nil || !reflect.DeepEqual(intakeIDs(result.page), []string{"New-queue"}) {
					t.Fatal("read ordered first failed", result.err)
				}
				if err := authorityResult(t, writerDone); err != nil {
					t.Fatal("revocation did not follow completion", err)
				}
				p, e := f.reader(t, f.request, nil).ListIntake(ctx, f.request, application.IntakePageRequest{})
				emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
			}
		})
	}
}

func TestIntegrationIntakeFinalExpiry(t *testing.T) {
	f := newIntakeFixture(t, "final-expiry")
	f.seed(t, "New-expiring", 1, "Expiring queue")
	tx := f.writer(t, f.admin, false)
	var expires time.Time
	if err := tx.QueryRow(context.Background(), "UPDATE softteros_access.memberships SET valid_until=clock_timestamp()+interval '2 seconds' WHERE organization_id=$1 AND membership_id=$2 RETURNING valid_until::timestamptz", f.request.OrganizationID, f.request.MembershipID).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	commitAuthority(t, tx)
	paused, release, resume := pauseWriter(t)
	defer resume()
	r := f.reader(t, f.request, func(e pg.Executor) pg.Executor {
		return observedIntake{Executor: e, afterScan: func(ctx context.Context, n int, _ pg.Executor) error {
			if n == 1 {
				return pauseAt(ctx, paused, release)
			}
			return nil
		}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := startAssignedReadWork(t, func() intakeCompletion {
		p, e := r.ListIntake(ctx, f.request, application.IntakePageRequest{})
		return intakeCompletion{p, e}
	})
	reachedWrite(t, paused)
	waitReviewClock(t, f.admin, expires)
	resume()
	result := completedIntake(t, done)
	emptyIntake(t, result.page, result.err, application.ErrEnquiryUnavailable)
}

func TestIntegrationIntakeConcurrentClaimSnapshot(t *testing.T) {
	review := newReviewFixture(t, "intake-snapshot")
	second := review.capture(t, "second-creation")
	f := &intakeFixture{persistentFixture: review.persistentFixture, request: application.ReadRequest{ActorID: review.r.ActorID, OrganizationID: review.r.OrganizationID, MembershipID: review.r.MembershipID, RequestID: "snapshot-list"}}
	f.entitle(t, f.request)
	review.grant(t, review.request, "snapshot-review-grant", second.Enquiry.ID())
	peer, _, _ := database(t)
	paused, release, resume := pauseWriter(t)
	r := f.reader(t, f.request, func(e pg.Executor) pg.Executor {
		return observedIntake{Executor: e, afterScan: func(ctx context.Context, n int, _ pg.Executor) error {
			if n == 1 {
				return pauseAt(ctx, paused, release)
			}
			return nil
		}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer func() {
		// Release on every exit before the worker helper joins during fixture cleanup.
		resume()
		cancel()
	}()
	done := startAssignedReadWork(t, func() intakeCompletion {
		p, e := r.ListIntake(ctx, f.request, application.IntakePageRequest{})
		return intakeCompletion{p, e}
	})
	reachedWrite(t, paused)
	// The second row changes and commits while the first real row is still being
	// decoded. A row-locking queue would block this; a second snapshot would omit it.
	starter := review.starter(t, peer, review.request, nil)
	ack, err := starter.StartReview(ctx, review.request, second.Enquiry.ID(), 1, "snapshot-claim")
	if err != nil {
		t.Fatal("claim blocked behind intake or failed", err)
	}
	claimed := &reviewFixture{
		persistentFixture: review.persistentFixture,
		initial:           second,
		secret:            review.secret,
	}
	resume()
	result := completedIntake(t, done)
	claimed.assertCommitted(t, review.request, "snapshot-review-grant", "snapshot-claim", ack)
	if result.err != nil || !reflect.DeepEqual(intakeIDs(result.page), []string{review.initial.Enquiry.ID(), second.Enquiry.ID()}) {
		t.Fatal("page combined statement snapshots", result.err)
	}
	for _, item := range result.page.Items {
		if item.State != enquiries.StateNew || item.Version != 1 {
			t.Fatal("mixed row versions in intake snapshot")
		}
	}
	page, err := f.reader(t, f.request, nil).ListIntake(ctx, f.request, application.IntakePageRequest{})
	if err != nil || !reflect.DeepEqual(intakeIDs(page), []string{review.initial.Enquiry.ID()}) {
		t.Fatal("fresh page did not observe committed claim", err)
	}
}

func TestIntegrationIntakeFailures(t *testing.T) {
	for _, mode := range []string{"query", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := newIntakeFixture(t, "failure-"+mode)
			f.seed(t, "New-failure", 1, "Failure queue")
			before := recoverySnapshot(t, f.persistentFixture)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var firstPID, nextPID uint32
			var state string
			closed := false
			r := f.reader(t, f.request, func(e pg.Executor) pg.Executor {
				return observedIntake{Executor: e, before: func(ctx context.Context, _ string, e pg.Executor) error {
					if err := e.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&firstPID); err != nil {
						return err
					}
					if mode == "query" {
						_, err := e.Exec(ctx, "SELECT 1/0")
						var server *pgconn.PgError
						if errors.As(err, &server) {
							state = server.Code
						}
						return err
					}
					return nil
				}, afterClose: func() {
					closed = true
					if mode == "cancel" {
						cancel()
					}
				}}
			})
			p, e := r.ListIntake(ctx, f.request, application.IntakePageRequest{})
			if mode == "query" {
				emptyIntake(t, p, e, ErrStorage)
				if state != "22012" {
					t.Fatal("unrelated SQL error", state)
				}
			} else {
				emptyIntake(t, p, e, context.Canceled)
				if !closed {
					t.Fatal("rows not closed before cancellation")
				}
			}
			if errors.Is(e, pg.ErrCleanup) || recoverySnapshot(t, f.persistentFixture) != before {
				t.Fatal("failure did not cleanly preserve records", e)
			}
			err := f.db.WithTx(context.Background(), pg.Scope{ActorID: f.request.ActorID, OrganizationID: f.request.OrganizationID}, func(ctx context.Context, e pg.Executor) error {
				return e.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&nextPID)
			})
			if err != nil || firstPID == 0 || firstPID != nextPID {
				t.Fatal("healthy backend not cleanly reused", err)
			}
		})
	}
}

func TestIntegrationIntakeCreationReviewAssignedRead(t *testing.T) {
	review := newReviewFixture(t, "intake-flow")
	f := &intakeFixture{persistentFixture: review.persistentFixture, request: application.ReadRequest{ActorID: review.r.ActorID, OrganizationID: review.r.OrganizationID, MembershipID: review.r.MembershipID, RequestID: "flow-intake"}}
	id := review.initial.Enquiry.ID()
	f.entitle(t, f.request)
	r := f.reader(t, f.request, nil)
	before := recoverySnapshot(t, f.persistentFixture)
	p, e := r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	if e != nil || !reflect.DeepEqual(intakeIDs(p), []string{id}) {
		t.Fatal("created enquiry missing from intake", e)
	}
	if recoverySnapshot(t, f.persistentFixture) != before {
		t.Fatal("listing wrote records")
	}
	starter := review.starter(t, review.db, review.request, nil)
	ack, err := starter.StartReview(context.Background(), review.request, id, 1, "flow-review")
	noStartedReview(t, ack, err, authz.ErrTransitionUnauthorized)
	// Provision the entitlement alone: intake has not manufactured a scoped grant.
	tx := f.writer(t, f.admin, false)
	execAuthority(t, tx, "INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.review')", f.request.OrganizationID, f.request.MembershipID)
	commitAuthority(t, tx)
	ack, err = starter.StartReview(context.Background(), review.request, id, 1, "flow-review")
	noStartedReview(t, ack, err, authz.ErrTransitionUnauthorized)
	review.grant(t, review.request, "flow-review-grant", id)
	ack, err = starter.StartReview(context.Background(), review.request, id, 1, "flow-review")
	if err != nil {
		t.Fatal(err)
	}
	review.assertCommitted(t, review.request, "flow-review-grant", "flow-review", ack)
	p, e = r.ListIntake(context.Background(), f.request, application.IntakePageRequest{})
	if e != nil || len(p.Items) != 0 {
		t.Fatal("claimed enquiry remained in fresh intake", e)
	}
	assigned := (&assignedReadFixture{persistentFixture: f.persistentFixture}).reader(t, f.request, nil)
	view, err := assigned.GetEnquiry(context.Background(), f.request, id)
	requireUnavailableRead(t, view, err)
	tx = f.writer(t, f.admin, false)
	execAuthority(t, tx, "INSERT INTO softteros_access.membership_enquiry_capabilities VALUES($1,$2,'enquiries.read')", f.request.OrganizationID, f.request.MembershipID)
	commitAuthority(t, tx)
	view, err = assigned.GetEnquiry(context.Background(), f.request, id)
	if err != nil || view.EnquiryID != id || view.State != enquiries.StateUnderReview || view.Version != 2 {
		t.Fatal("independent assigned read failed", err)
	}
	creationCounts(t, f.persistentFixture, [3]int{1, 2, 2})
}
