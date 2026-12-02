package demo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
	"github.com/jackc/pgx/v5"
)

type httpFixture struct {
	handler     *HTTPHandler
	sessions    *Sessions
	db          *pg.DB
	config      Config
	token, csrf string
}

func integrationHTTP(t *testing.T, profile string) *httpFixture {
	t.Helper()
	path := os.Getenv("SOFTTEROS_DEMO_CONFIG")
	if path == "" {
		t.Skip("isolated demo harness required")
	}
	c, err := ReadConfig(path)
	if err != nil {
		t.Fatal("private demo fixture configuration unavailable")
	}
	config, err := c.DatabaseConfig()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := pg.Open(ctx, config)
	if err != nil {
		t.Fatal("restricted runtime login failed")
	}
	t.Cleanup(func() {
		if db.Close(context.Background()) != nil {
			t.Error("runtime cleanup failed")
		}
	})
	if err = VerifyRuntime(ctx, db, c); err != nil {
		t.Fatal("actual runtime identity/privilege check failed")
	}
	c.Origin = "http://127.0.0.1:8080" // The httptest recorder has no listening socket.
	key, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	c.Bootstraps = []Bootstrap{{key, profile, time.Now().Add(time.Minute)}}
	s, err := NewSessions(c)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := enquirypg.NewIntakeReader(db, s)
	if err != nil {
		t.Fatal(err)
	}
	creationKey, err := ReadCreationKey(c.CreationKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	creator, err := enquirypg.NewFirstCreator(db, s, creationKey, NewCreationID)
	clear(creationKey)
	if err != nil {
		t.Fatal(err)
	}
	reviewKey, err := ReadCreationKey(c.ReviewKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := enquirypg.NewReviewStarter(db, s, reviewKey, NewCreationID)
	clear(reviewKey)
	if err != nil {
		t.Fatal(err)
	}
	assigned, err := enquirypg.NewAssignedReader(db, s)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHTTPHandler(s, reader, creator, reviewer, assigned, staticFixture(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	token, v, err := s.exchange(key)
	if err != nil {
		t.Fatal(err)
	}
	return &httpFixture{h, s, db, c, token, v.csrf}
}

func (f *httpFixture) get(query string) *httptest.ResponseRecorder {
	return request(f.handler, "GET", "/api/enquiries/intake?"+query, "", f.token, f.csrf)
}
func requireEmptyError(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	var value map[string]json.RawMessage
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &value) != nil || len(value) != 2 || value["error"] == nil || value["request_id"] == nil {
		t.Fatalf("expected empty error %d, received status %d", status, w.Code)
	}
}

func TestIntegrationDemoActualRuntimeAndPages(t *testing.T) {
	f := integrationHTTP(t, "alex")
	first := f.get("organization_id=meridian&membership_id=alex-meridian")
	var page pageView
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &page) != nil || len(page.Items) != 25 || page.Items[0].EnquiryID != "ENQ-10001" || page.Items[24].EnquiryID != "ENQ-10025" || page.Next == nil || *page.Next != "ENQ-10025" {
		t.Fatal("default real page/continuation incorrect")
	}
	item := page.Items[0]
	if item.State != "New" || item.Version != 1 || item.Destination != "Bergen" || item.TravellerCount != 2 || item.TravelStart == nil || *item.TravelStart != "2025-06-01" || item.TravelEnd == nil || *item.TravelEnd != "2025-06-08" {
		t.Fatal("independent seeded summary mismatch")
	}
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(first.Body.Bytes(), &raw)
	for _, v := range raw.Items {
		if len(v) != 7 {
			t.Fatal("projection contains unexpected fields")
		}
	}
	next := f.get("organization_id=meridian&membership_id=alex-meridian&limit=100&after_enquiry_id=ENQ-10025")
	if next.Code != 200 || json.Unmarshal(next.Body.Bytes(), &page) != nil || len(page.Items) != 32 || page.Items[0].EnquiryID != "ENQ-10026" || page.Next != nil {
		t.Fatal("exclusive continuation incorrect")
	}
	empty := f.get("organization_id=empty&membership_id=alex-empty")
	if empty.Code != 200 || empty.Body.String() != `{"items":[],"next_after_enquiry_id":null}` {
		t.Fatal("authorized empty queue incorrect")
	}
	// Actual runtime role, no test SET ROLE. Even an omitted tenant predicate is scoped.
	err := f.db.WithTx(context.Background(), pg.Scope{ActorID: "demo-alex", OrganizationID: "meridian"}, func(ctx context.Context, tx pg.Executor) error {
		var count, foreign int
		if err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE organization_id<>'meridian') FROM softteros_enquiries.enquiries`).Scan(&count, &foreign); err != nil {
			return err
		}
		if count != 57 || foreign != 0 {
			t.Fatal("runtime RLS isolation failed")
		}
		return nil
	})
	if err != nil {
		t.Fatal("runtime RLS query failed")
	}
}

func TestIntegrationDemoActorsSelectorsAndAuthority(t *testing.T) {
	f := integrationHTTP(t, "alex")
	for _, query := range []string{
		"organization_id=meridian&membership_id=alex-denied",
		"organization_id=meridian&membership_id=alex-expired",
		"organization_id=northline&membership_id=alex-meridian",
		"organization_id=northline&membership_id=blair-northline",
		"organization_id=unknown&membership_id=unknown",
	} {
		requireEmptyError(t, f.get(query), 403)
	}
	requireEmptyError(t, f.get("organization_id=meridian&membership_id=alex-meridian&actor_id=demo-blair"), 400)
	for _, profile := range []string{"alex", "blair"} {
		other := integrationHTTP(t, profile)
		member := profile + "-northline"
		w := other.get("organization_id=northline&membership_id=" + member + "&limit=100")
		var page pageView
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 6 || page.Next != nil {
			t.Fatal("second tenant/actor page incorrect")
		}
	}
}

// Administrative access exists only in this test fixture, for coordinated
// revocation and independent no-write evidence. Application login is unchanged.
func adminConnection(t *testing.T, c Config) *pgx.Conn {
	t.Helper()
	config, err := pgx.ParseConfig("host=localhost dbname=postgres user=bkask passfile=/dev/null sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.Host, config.Port, config.Database, config.User = c.Socket, c.Port, c.Database, "bkask"
	config.Password = ""
	config.Fallbacks = nil
	config.TLSConfig = nil
	config.ConnectTimeout = 3 * time.Second
	config.RuntimeParams = map[string]string{"application_name": "softteros-demo-tests", "statement_timeout": "10000", "lock_timeout": "500", "idle_in_transaction_session_timeout": "10000", "transaction_timeout": "20000"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal("test-only admin connection failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if conn.Close(ctx) != nil {
			t.Error("test admin cleanup failed")
		}
	})
	return conn
}

func entitlement(t *testing.T, conn *pgx.Conn, present bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal("fixture authority transaction")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	}()
	for _, q := range []string{
		`SELECT revision FROM softteros_access.actor_authority_fences WHERE actor_id='demo-alex' FOR UPDATE`,
		`SELECT revision FROM softteros_access.organization_authority_fences WHERE organization_id='meridian' FOR UPDATE`,
	} {
		if _, err = tx.Exec(ctx, q); err != nil {
			t.Fatal("fixture fence failed")
		}
	}
	q := `DELETE FROM softteros_access.membership_enquiry_capabilities WHERE organization_id='meridian' AND membership_id='alex-meridian' AND capability='enquiries.intake.read'`
	if present {
		q = `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES('meridian','alex-meridian','enquiries.intake.read')`
	}
	if _, err = tx.Exec(ctx, q); err != nil {
		t.Fatal("fixture entitlement write failed")
	}
	if _, err = tx.Exec(ctx, `UPDATE softteros_access.organization_authority_fences SET revision=revision+1 WHERE organization_id='meridian'`); err != nil {
		t.Fatal("fixture revision failed")
	}
	if tx.Commit(ctx) != nil {
		t.Fatal("fixture authority commit failed")
	}
}

func TestIntegrationDemoCurrentRevocation(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	query := "organization_id=meridian&membership_id=alex-meridian"
	if f.get(query).Code != 200 {
		t.Fatal("positive authority control")
	}
	entitlement(t, admin, false)
	t.Cleanup(func() { entitlement(t, admin, true) })
	requireEmptyError(t, f.get(query), 403)
}

func businessDigest(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var digest string
	err := conn.QueryRow(ctx, `SELECT md5(concat(
 (SELECT jsonb_agg(to_jsonb(e) ORDER BY organization_id,enquiry_id)::text FROM softteros_enquiries.enquiries e),
 (SELECT jsonb_agg(to_jsonb(e) ORDER BY organization_id,event_id)::text FROM softteros_enquiries.enquiry_events e),
 (SELECT jsonb_agg(to_jsonb(e) ORDER BY organization_id,membership_id,request_key)::text FROM softteros_enquiries.enquiry_command_receipts e)))`).Scan(&digest)
	if err != nil {
		t.Fatal("independent persistence digest failed")
	}
	return digest
}

func TestIntegrationDemoCancellationAndNoWrites(t *testing.T) {
	f := integrationHTTP(t, "alex")
	admin := adminConnection(t, f.config)
	before := businessDigest(t, admin)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/enquiries/intake?organization_id=meridian&membership_id=alex-meridian", nil).WithContext(ctx)
	r.Header.Set("Origin", f.sessions.origin)
	r.Header.Set("X-SoftterOs-Demo", "1")
	r.Header.Set("X-SoftterOs-CSRF", f.csrf)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: f.token})
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	requireEmptyError(t, w, 503)
	if f.get("organization_id=meridian&membership_id=alex-meridian").Code != 200 {
		t.Fatal("subsequent healthy access failed")
	}
	if before != businessDigest(t, admin) {
		t.Fatal("read operation changed business records")
	}
	var open int
	check, cancelCheck := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelCheck()
	if admin.QueryRow(check, `SELECT count(*) FROM pg_stat_activity WHERE usename=$1 AND xact_start IS NOT NULL`, f.config.RuntimeUser).Scan(&open) != nil || open != 0 {
		t.Fatal("runtime transaction left open")
	}
}

func TestIntegrationDemoGenuineStorageFailure(t *testing.T) {
	f := integrationHTTP(t, "alex")
	if f.db.Close(context.Background()) != nil {
		t.Fatal("closing exact test pool failed")
	}
	requireEmptyError(t, f.get("organization_id=meridian&membership_id=alex-meridian"), 503)
}
