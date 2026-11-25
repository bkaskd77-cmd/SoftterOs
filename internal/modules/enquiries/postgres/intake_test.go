package postgres

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

var intakeRequest = application.ReadRequest{ActorID: "actor-17", OrganizationID: "org-29", MembershipID: "member-31", RequestID: "intake-attempt"}

type intakeRecord struct {
	owner, id, state, destination string
	version                       int64
	count                         int32
	start, end                    pgtype.Date
}

func intakeRecords() []intakeRecord {
	return []intakeRecord{
		{owner: "org-29", id: "A-first", state: "New", version: 1, destination: "Historical destination", count: 7,
			start: pgtype.Date{Time: time.Date(2020, 2, 29, 0, 0, 0, 0, time.UTC), Valid: true}, end: pgtype.Date{Time: time.Date(2020, 3, 2, 0, 0, 0, 0, time.UTC), Valid: true}},
		{owner: "org-29", id: "z-last", state: "New", version: 1, destination: "Other destination", count: 2},
	}
}

type intakeScript struct {
	*creationScript
	records                              []intakeRecord
	queryErr, rowErr, scanErr, finishErr error
	args                                 []any
	closed                               bool
	queries, calls                       int
}

func (s *intakeScript) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("intake attempted a write")
}
func (s *intakeScript) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	if q != creationFactsSQL {
		return s.creationScript.QueryRow(ctx, q, args...)
	}
	if !reflect.DeepEqual(args, []any{"actor-17", "org-29", "member-31", "enquiries.intake.read"}) {
		panic("wrong intake membership/capability binding")
	}
	return creationRow(func(dest ...any) error {
		s.order = append(s.order, "facts")
		values := []any{s.actor, s.org, s.member, s.memberActor, s.memberOrg, s.active, s.revoked, s.from, s.until, s.capability}
		for i, v := range values {
			reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(v))
		}
		return nil
	})
}
func (s *intakeScript) Query(_ context.Context, q string, args ...any) (pgx.Rows, error) {
	if q != intakePageSQL {
		panic("unexpected intake query")
	}
	s.order = append(s.order, "page")
	s.args, s.queries = args, s.queries+1
	if s.queryErr != nil {
		return nil, s.queryErr
	}
	return &intakeRows{script: s}, nil
}

type intakeRows struct {
	pgx.Rows
	script *intakeScript
	n      int
}

func (r *intakeRows) Next() bool {
	if r.n >= len(r.script.records) {
		return false
	}
	r.n++
	return true
}
func (r *intakeRows) Close() {
	if !r.script.closed {
		r.script.order = append(r.script.order, "close")
	}
	r.script.closed = true
}
func (r *intakeRows) Err() error { return r.script.rowErr }
func (r *intakeRows) Scan(dest ...any) error {
	if r.script.scanErr != nil {
		return r.script.scanErr
	}
	v := r.script.records[r.n-1]
	values := []any{v.owner, v.id, v.state, v.version, v.destination, v.count, v.start, v.end}
	for i, value := range values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

func simulatedIntake(t *testing.T) (*IntakeReader, *intakeScript) {
	t.Helper()
	s := &intakeScript{creationScript: script(), records: intakeRecords()}
	r := &IntakeReader{identity: readIdentityFunc(func(_ context.Context, q ReadIdentityRequest) (ReadAttestation, error) {
		if q != (ReadIdentityRequest{ActorID: "actor-17", RequestID: "intake-attempt"}) || !reflect.DeepEqual(s.order, []string{"fences"}) {
			t.Fatal("identity not bound after fences")
		}
		s.order = append(s.order, "identity")
		return validReadAttestation(intakeRequest), nil
	})}
	r.db = readBoundaryFunc(func(ctx context.Context, scope pg.Scope, fn func(context.Context, pg.Executor) error) error {
		s.calls++
		if scope != (pg.Scope{ActorID: "actor-17", OrganizationID: "org-29"}) {
			t.Fatal("wrong intake scope")
		}
		if err := fn(ctx, s); err != nil {
			return err
		}
		return s.finishErr // Completion classification simulation, not a transport fault.
	})
	return r, s
}

func emptyIntake(t *testing.T, page application.IntakePage, err, want error) {
	t.Helper()
	if page.Items != nil || page.NextAfterEnquiryID != "" || !errors.Is(err, want) || err == nil {
		t.Fatal("expected empty intake failure", err, "want", want)
	}
}

func TestIntakePageOrderingAndProjection(t *testing.T) {
	r, s := simulatedIntake(t)
	page, err := r.ListIntake(context.Background(), intakeRequest, application.IntakePageRequest{})
	want := application.IntakePage{Items: []application.IntakeSummary{
		{EnquiryID: "A-first", State: enquiries.StateNew, Version: 1, Destination: "Historical destination", TravellerCount: 7, TravelStart: "2020-02-29", TravelEnd: "2020-03-02"},
		{EnquiryID: "z-last", State: enquiries.StateNew, Version: 1, Destination: "Other destination", TravellerCount: 2},
	}}
	if err != nil || !reflect.DeepEqual(page, want) || s.calls != 1 || s.queries != 1 {
		t.Fatal("wrong complete intake page", err)
	}
	if !reflect.DeepEqual(s.args, []any{"org-29", "New", "", 26}) || !reflect.DeepEqual(s.order, []string{"fences", "identity", "facts", "clock", "page", "close", "clock"}) {
		t.Fatal("wrong intake scope/limit/authority ordering", s.order)
	}
	var fields []string
	for _, f := range reflect.VisibleFields(reflect.TypeOf(application.IntakeSummary{})) {
		fields = append(fields, f.Name)
	}
	if !reflect.DeepEqual(fields, []string{"EnquiryID", "State", "Version", "Destination", "TravellerCount", "TravelStart", "TravelEnd"}) {
		t.Fatal("intake field allowlist changed")
	}
	page.Items[0].Destination = "changed caller copy"
	if s.records[0].destination != "Historical destination" {
		t.Fatal("mutable returned storage state")
	}
}

func TestIntakePagination(t *testing.T) {
	for _, tc := range []struct {
		name         string
		limit, count int
		cursor, next string
	}{
		{"lookahead", 1, 2, "", "A-first"}, {"exact page", 2, 2, "", ""}, {"maximum", 100, 2, "", ""},
		{"empty", 1, 0, "", ""}, {"nonexistent boundary", 1, 0, "missing-Z", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := simulatedIntake(t)
			s.records = s.records[:tc.count]
			page, err := r.ListIntake(context.Background(), intakeRequest, application.IntakePageRequest{Limit: tc.limit, AfterEnquiryID: tc.cursor})
			count := min(tc.limit, tc.count)
			if err != nil || len(page.Items) != count || page.NextAfterEnquiryID != tc.next || !s.closed || s.args[2] != tc.cursor || s.args[3] != tc.limit+1 {
				t.Fatal("wrong pagination boundary", err)
			}
		})
	}
}

func TestIntakeFailuresDiscardWholePage(t *testing.T) {
	private := errors.New("private storage diagnostics")
	for _, tc := range []struct {
		name string
		edit func(*intakeScript)
		want error
	}{
		{"query", func(s *intakeScript) { s.queryErr = private }, ErrStorage},
		{"iteration before rows", func(s *intakeScript) { s.records = nil; s.rowErr = private }, ErrStorage},
		{"iteration after valid rows", func(s *intakeScript) { s.rowErr = private }, ErrStorage},
		{"scan", func(s *intakeScript) { s.scanErr = private }, ErrStorage},
		{"membership expired after decoding", func(s *intakeScript) { s.until = s.final }, application.ErrEnquiryUnavailable},
		{"exact membership expiry", func(s *intakeScript) { s.until = s.action }, application.ErrEnquiryUnavailable},
		{"not yet valid", func(s *intakeScript) { s.from = s.final }, application.ErrEnquiryUnavailable},
		{"missing entitlement", func(s *intakeScript) { s.capability = false }, application.ErrEnquiryUnavailable},
		{"rollback completion", func(s *intakeScript) { s.finishErr = pg.ErrCommitRejected }, pg.ErrCommitRejected},
		{"uncertain completion", func(s *intakeScript) { s.finishErr = pg.ErrCommitUnknown }, pg.ErrCommitUnknown},
		{"cleanup", func(s *intakeScript) { s.finishErr = errors.Join(pg.ErrCleanup, private) }, pg.ErrCleanup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := simulatedIntake(t)
			tc.edit(s)
			page, err := r.ListIntake(context.Background(), intakeRequest, application.IntakePageRequest{})
			emptyIntake(t, page, err, tc.want)
			if strings.Contains(err.Error(), private.Error()) || (s.queries > 0 && s.queryErr == nil && !s.closed) {
				t.Fatal("unsafe error or unclosed rows")
			}
			if (tc.name == "missing entitlement" || tc.name == "exact membership expiry" || tc.name == "not yet valid") && s.queries != 0 {
				t.Fatal("page queried before authorization")
			}
		})
	}
	r, s := simulatedIntake(t)
	s.from = s.action
	if _, err := r.ListIntake(context.Background(), intakeRequest, application.IntakePageRequest{}); err != nil {
		t.Fatal("inclusive start denied", err)
	}
}

func TestIntakeRejectsInvalidStoredRows(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*intakeRecord)
	}{
		{"foreign owner", func(v *intakeRecord) { v.owner = "org-other" }}, {"invalid ID", func(v *intakeRecord) { v.id = "bad id" }},
		{"out of order", func(v *intakeRecord) { v.id = "0-first" }}, {"wrong state", func(v *intakeRecord) { v.state = "Under review" }},
		{"bad version", func(v *intakeRecord) { v.version = -1 }}, {"wrong version", func(v *intakeRecord) { v.version = 2 }},
		{"bad destination", func(v *intakeRecord) { v.destination = "" }}, {"bad count", func(v *intakeRecord) { v.count = 100 }},
		{"partial dates", func(v *intakeRecord) { v.start = intakeRecords()[0].start }},
		{"infinite date", func(v *intakeRecord) { v.start = pgtype.Date{Valid: true, InfinityModifier: pgtype.Infinity} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := simulatedIntake(t)
			tc.edit(&s.records[1])
			p, e := r.ListIntake(context.Background(), intakeRequest, application.IntakePageRequest{})
			emptyIntake(t, p, e, ErrStored)
			if !s.closed {
				t.Fatal("invalid rows not closed")
			}
		})
	}
}

func TestIntakeInvalidConfigurationAndPage(t *testing.T) {
	if r, err := NewIntakeReader(nil, nil); r != nil || err != application.ErrEnquiryReadFailed {
		t.Fatal("invalid configuration accepted")
	}
	var zero *IntakeReader
	p, e := zero.ListIntake(context.Background(), intakeRequest, application.IntakePageRequest{})
	emptyIntake(t, p, e, application.ErrEnquiryReadFailed)
	for _, page := range []application.IntakePageRequest{{Limit: -1}, {Limit: 101}, {AfterEnquiryID: "bad id"}, {AfterEnquiryID: strings.Repeat("a", 129)}} {
		r, s := simulatedIntake(t)
		p, e := r.ListIntake(context.Background(), intakeRequest, page)
		emptyIntake(t, p, e, application.ErrInvalidIntakePage)
		if s.calls != 0 {
			t.Fatal("invalid page reached transaction")
		}
	}
	r, s := simulatedIntake(t)
	p, e = r.ListIntake(context.Background(), application.ReadRequest{}, application.IntakePageRequest{})
	emptyIntake(t, p, e, application.ErrEnquiryUnavailable)
	if s.calls != 0 {
		t.Fatal("missing scope reached transaction")
	}
}
