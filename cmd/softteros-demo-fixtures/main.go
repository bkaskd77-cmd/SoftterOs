// Separate, offline fixture provisioning. Never linked to a provisioning route.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/demo"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
	"github.com/jackc/pgx/v5"
)

type seedConfig struct {
	RunID, Socket, Database, RuntimeUser, AdminUser string
	Port                                            uint16
}
type seedIdentity struct {
	actor, request string
	active         bool
}

// A call-specific offline fixture attestation, not an always-allow application
// identity adapter. This process holds no HTTP listener and runs before serving.
func (i *seedIdentity) CurrentCreation(ctx context.Context, r enquirypg.CreationIdentityRequest) (enquirypg.CreationAttestation, error) {
	if ctx.Err() != nil || !i.active || r.ActorID != i.actor || r.RequestID != i.request {
		return enquirypg.CreationAttestation{}, errors.New("fixture identity unavailable")
	}
	return enquirypg.CreationAttestation{Actor: authz.Actor{ID: i.actor, Authenticated: true, Human: true}, RequestID: i.request}, nil
}

func run() error {
	path := flag.String("config", "", "private seed-only configuration")
	optin := flag.Bool("synthetic-demo", false, "synthetic fixture opt-in")
	flag.Parse()
	fail := errors.New("synthetic provisioning failed; inspect sanitized stage evidence")
	if !*optin || *path == "" || os.Getuid() == 0 || flag.NArg() != 0 || os.Getenv("PGSERVICE") != "" {
		return fail
	}
	info, err := os.Lstat(*path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fail
	}
	f, err := os.Open(*path)
	if err != nil {
		return fail
	}
	defer f.Close()
	var c seedConfig
	d := json.NewDecoder(io.LimitReader(f, 8192))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF || c.AdminUser != "bkask" {
		return fail
	}
	config, err := (demo.Config{Synthetic: true, RunID: c.RunID, Socket: c.Socket, Port: c.Port, Database: c.Database, RuntimeUser: c.RuntimeUser}).DatabaseConfig()
	if err != nil {
		return fail
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	adminConfig, err := pgx.ParseConfig("host=localhost user=postgres dbname=postgres passfile=/dev/null sslmode=disable")
	if err != nil {
		return fail
	}
	adminConfig.Host, adminConfig.Port, adminConfig.User, adminConfig.Database = c.Socket, c.Port, c.AdminUser, c.Database
	adminConfig.Password = ""
	adminConfig.Fallbacks = nil
	adminConfig.TLSConfig = nil
	adminConfig.ConnectTimeout = 5 * time.Second
	adminConfig.RuntimeParams = map[string]string{"application_name": "softteros-demo-provision", "statement_timeout": "10000", "lock_timeout": "500", "idle_in_transaction_session_timeout": "10000", "transaction_timeout": "20000", "timezone": "UTC"}
	admin, err := pgx.ConnectConfig(ctx, adminConfig)
	if err != nil {
		return fail
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = admin.Close(cleanup)
	}()
	var safe bool
	err = admin.QueryRow(ctx, `SELECT shobj_description(d.oid,'pg_database')=$1
 AND NOT EXISTS(SELECT 1 FROM softteros_access.actors)
 AND NOT EXISTS(SELECT 1 FROM softteros_enquiries.enquiries)
 AND NOT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid())
 FROM pg_database d WHERE d.datname=current_database()`, "SoftterOs intake demo "+c.RunID).Scan(&safe)
	if err != nil || !safe {
		return fail
	}
	tx, err := admin.Begin(ctx)
	if err != nil {
		return fail
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	_, err = tx.Exec(ctx, `INSERT INTO softteros_access.actors VALUES('demo-alex'),('demo-blair'),('demo-seeder');
 INSERT INTO softteros_access.organizations VALUES('meridian'),('northline'),('empty'),('capture'),('capture-other');
 INSERT INTO softteros_access.actor_authority_fences SELECT actor_id,1 FROM softteros_access.actors;
 INSERT INTO softteros_access.organization_authority_fences SELECT organization_id,1 FROM softteros_access.organizations;`)
	if err != nil {
		return fail
	}
	// All structural anchors are new and uncommitted. Subsequent authority writes
	// still acquire actor then organization fences; no runtime server is running.
	for _, a := range []string{"demo-alex", "demo-blair", "demo-seeder"} {
		if _, err = tx.Exec(ctx, `SELECT revision FROM softteros_access.actor_authority_fences WHERE actor_id=$1 FOR UPDATE`, a); err != nil {
			return fail
		}
	}
	for _, org := range []string{"meridian", "northline", "empty", "capture", "capture-other"} {
		if _, err = tx.Exec(ctx, `SELECT revision FROM softteros_access.organization_authority_fences WHERE organization_id=$1 FOR UPDATE`, org); err != nil {
			return fail
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO softteros_access.memberships VALUES
 ('capture','alex-create','demo-alex',true,false,'2000-01-01+00','9999-01-01+00'),
 ('capture','alex-both','demo-alex',true,false,'2000-01-01+00','9999-01-01+00'),
 ('capture','alex-create-expired','demo-alex',true,false,'2000-01-01+00','2001-01-01+00'),
 ('capture-other','blair-create','demo-blair',true,false,'2000-01-01+00','9999-01-01+00'),
 ('meridian','alex-meridian','demo-alex',true,false,'2000-01-01+00','9999-01-01+00'),
 ('northline','alex-northline','demo-alex',true,false,'2000-01-01+00','9999-01-01+00'),
 ('empty','alex-empty','demo-alex',true,false,'2000-01-01+00','9999-01-01+00'),
 ('meridian','alex-denied','demo-alex',true,false,'2000-01-01+00','9999-01-01+00'),
 ('meridian','alex-expired','demo-alex',true,false,'2000-01-01+00','2001-01-01+00'),
 ('northline','blair-northline','demo-blair',true,false,'2000-01-01+00','9999-01-01+00'),
 ('meridian','seed-meridian','demo-seeder',true,false,'2000-01-01+00','9999-01-01+00'),
 ('northline','seed-northline','demo-seeder',true,false,'2000-01-01+00','9999-01-01+00');
 INSERT INTO softteros_access.membership_enquiry_capabilities VALUES
 ('capture','alex-create','enquiries.create'),('capture','alex-both','enquiries.create'),
 ('capture','alex-both','enquiries.intake.read'),('capture','alex-create-expired','enquiries.create'),
 ('capture-other','blair-create','enquiries.create'),
 ('meridian','alex-meridian','enquiries.intake.read'),('northline','alex-northline','enquiries.intake.read'),
 ('empty','alex-empty','enquiries.intake.read'),('meridian','alex-expired','enquiries.intake.read'),
 ('northline','blair-northline','enquiries.intake.read'),
 ('meridian','alex-denied','enquiries.create'),('meridian','alex-denied','enquiries.review'),('meridian','alex-denied','enquiries.read'),
 ('meridian','seed-meridian','enquiries.create'),('northline','seed-northline','enquiries.create');
 UPDATE softteros_access.organization_authority_fences SET revision=revision+1;`)
	if err != nil {
		return fail
	}
	if tx.Commit(ctx) != nil {
		return fail
	}
	if admin.Close(ctx) != nil {
		return fail
	}
	db, err := pg.Open(ctx, config)
	if err != nil {
		return fail
	}
	defer db.Close(context.Background()) // Independent of the fixture work deadline.
	var key [32]byte
	if _, err = rand.Read(key[:]); err != nil {
		return fail
	}
	identity := &seedIdentity{actor: "demo-seeder"}
	for _, fixture := range []struct {
		org   string
		count int
	}{{"meridian", 57}, {"northline", 6}} {
		sequence := 0
		creator, err := enquirypg.NewFirstCreator(db, identity, key[:], func() (string, error) {
			sequence++
			if sequence%2 == 1 {
				return fmt.Sprintf("ENQ-%05d", 10000+(sequence+1)/2), nil
			}
			return fmt.Sprintf("EVT-%05d", 10000+sequence/2), nil
		})
		if err != nil {
			return fail
		}
		for n := 1; n <= fixture.count; n++ {
			request := fmt.Sprintf("seed-request-%d", n)
			identity.request = request
			identity.active = true
			input := enquiries.Input{ContactName: "Synthetic traveller", ContactEmail: "synthetic@example.test", Destination: []string{"Bergen", "Kyoto", "Lisbon", "Pokhara", "Tromsø"}[(n-1)%5], TravellerCount: 1 + n%7}
			if n%3 == 1 {
				input.TravelStart = "2025-06-01"
				input.TravelEnd = "2025-06-08"
			}
			_, err = creator.Create(ctx, enquirypg.CreationRequest{ActorID: identity.actor, OrganizationID: fixture.org, MembershipID: "seed-" + fixture.org, RequestID: request}, fmt.Sprintf("seed-key-%d", n), input)
			identity.active = false
			if err != nil {
				return fail
			}
		}
	}
	if db.Close(context.Background()) != nil {
		return fail
	}
	// Explicit offline grants for these seeded targets only. Never run from an
	// HTTP request, creation callback or intake listing; new enquiries get none.
	admin, err = pgx.ConnectConfig(ctx, adminConfig)
	if err != nil {
		return fail
	}
	if err = admin.QueryRow(ctx, `SELECT shobj_description(oid,'pg_database')=$1
 AND NOT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid())
 FROM pg_database WHERE datname=current_database()`, "SoftterOs intake demo "+c.RunID).Scan(&safe); err != nil || !safe {
		return fail
	}
	reviewTx, err := admin.Begin(ctx)
	if err != nil {
		return fail
	}
	defer func() {
		cleanup, release := context.WithTimeout(context.Background(), 3*time.Second)
		defer release()
		_ = reviewTx.Rollback(cleanup)
	}()
	for _, actor := range []string{"demo-alex", "demo-blair"} {
		if _, err = reviewTx.Exec(ctx, `SELECT revision FROM softteros_access.actor_authority_fences WHERE actor_id=$1 FOR UPDATE`, actor); err != nil {
			return fail
		}
	}
	for _, org := range []string{"meridian", "northline"} {
		if _, err = reviewTx.Exec(ctx, `SELECT revision FROM softteros_access.organization_authority_fences WHERE organization_id=$1 FOR UPDATE`, org); err != nil {
			return fail
		}
	}
	_, err = reviewTx.Exec(ctx, `INSERT INTO softteros_access.membership_enquiry_capabilities VALUES
 ('meridian','alex-meridian','enquiries.review'),('northline','blair-northline','enquiries.review'),
 ('meridian','alex-meridian','enquiries.read');
 INSERT INTO softteros_access.enquiry_transition_grants VALUES
 ('meridian','demo-review-55','demo-alex','alex-meridian','ENQ-10055','enquiries.review',true,false,'2000-01-01+00','9999-01-01+00'),
 ('meridian','demo-review-56','demo-alex','alex-meridian','ENQ-10056','enquiries.review',true,false,'2000-01-01+00','9999-01-01+00'),
 ('meridian','demo-review-57','demo-alex','alex-meridian','ENQ-10057','enquiries.review',true,false,'2000-01-01+00','9999-01-01+00'),
 ('northline','demo-review-6','demo-blair','blair-northline','ENQ-10006','enquiries.review',true,false,'2000-01-01+00','9999-01-01+00');
 UPDATE softteros_access.organization_authority_fences SET revision=revision+1 WHERE organization_id IN ('meridian','northline')`)
	if err != nil || reviewTx.Commit(ctx) != nil {
		return fail
	}
	if admin.Close(ctx) != nil {
		return fail
	}
	fmt.Println("Synthetic fixtures created: 63 enquiries; four explicit seeded review grants")
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
