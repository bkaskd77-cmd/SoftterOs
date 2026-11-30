// Package demo is an opt-in synthetic entry adapter, never production identity.
package demo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

var (
	ErrConfiguration = errors.New("synthetic demo configuration unavailable")
	ErrSession       = errors.New("synthetic session unavailable")
)

const CookieName = "softteros_demo_session"

type Choice struct {
	OrganizationID string `json:"organization_id"`
	MembershipID   string `json:"membership_id"`
	Label          string `json:"label"`
}

// Profiles are private, immutable synthetic fixtures, not browser claims.
type Profile struct {
	Name    string   `json:"name"`
	ActorID string   `json:"actor_id"`
	Scopes  []Choice `json:"scopes"`
}

type Bootstrap struct {
	Token     string    `json:"token"`
	Profile   string    `json:"profile"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Config is a private run file. Never serialize it to HTTP or diagnostics.
type Config struct {
	Synthetic       bool        `json:"synthetic"`
	RunID           string      `json:"run_id"`
	Origin          string      `json:"origin"`
	Socket          string      `json:"socket"`
	Port            uint16      `json:"port"`
	Database        string      `json:"database"`
	RuntimeUser     string      `json:"runtime_user"`
	StaticDir       string      `json:"static_dir"`
	CreationKeyFile string      `json:"creation_key_file"`
	ReviewKeyFile   string      `json:"review_key_file"`
	Profiles        []Profile   `json:"profiles"`
	Bootstraps      []Bootstrap `json:"bootstraps"`
}

// ReadCreationKey reads the explicitly provisioned run key; there is no fallback.
func ReadCreationKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != 32 {
		return nil, ErrConfiguration
	}
	key, err := os.ReadFile(path)
	if err != nil || len(key) != 32 {
		return nil, ErrConfiguration
	}
	return key, nil
}

// NewCreationID is a local, concurrency-safe synthetic ID source, not a key source.
func NewCreationID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", ErrConfiguration
	}
	return "demo_" + hex.EncodeToString(id[:]), nil
}

func ReadConfig(path string) (Config, error) {
	var c Config
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 65536 {
		return c, ErrConfiguration
	}
	f, err := os.Open(path)
	if err != nil {
		return c, ErrConfiguration
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 65537))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return Config{}, ErrConfiguration
	}
	return c, nil
}

func (c Config) DatabaseConfig() (pg.Config, error) {
	if !c.Synthetic || len(c.RunID) != 32 {
		return pg.Config{}, ErrConfiguration
	}
	if _, err := hex.DecodeString(c.RunID); err != nil {
		return pg.Config{}, ErrConfiguration
	}
	prefix := "demo_" + c.RunID
	if c.Database != prefix+"_db" || c.RuntimeUser != prefix+"_runtime" || c.Port == 0 || !filepath.IsAbs(c.Socket) {
		return pg.Config{}, ErrConfiguration
	}
	return pg.DefaultConfig(c.Socket, c.Port, c.Database, c.RuntimeUser), nil
}

// VerifyRuntime is startup verification, not business authorization. The real
// login must be the restricted runtime role, never an administrative connection
// with SET ROLE. The provisioning tool alone has separate privileged access.
func VerifyRuntime(ctx context.Context, db *pg.DB, c Config) error {
	if len(c.Profiles) == 0 || len(c.Profiles[0].Scopes) == 0 {
		return ErrConfiguration
	}
	p := c.Profiles[0]
	return db.WithTx(ctx, pg.Scope{ActorID: p.ActorID, OrganizationID: p.Scopes[0].OrganizationID}, func(ctx context.Context, tx pg.Executor) error {
		var valid bool
		err := tx.QueryRow(ctx, `SELECT current_user=$1 AND session_user=$1 AND current_database()=$2
 AND NOT r.rolsuper AND NOT r.rolbypassrls AND NOT r.rolcreatedb AND NOT r.rolcreaterole AND NOT r.rolreplication
 AND NOT EXISTS(SELECT 1 FROM pg_auth_members WHERE member=r.oid)
 AND shobj_description(d.oid,'pg_database')=$3
 FROM pg_roles r CROSS JOIN pg_database d WHERE r.rolname=current_user AND d.datname=current_database()`,
			c.RuntimeUser, c.Database, "SoftterOs intake demo "+c.RunID).Scan(&valid)
		if err != nil || !valid {
			return ErrConfiguration
		}
		return nil
	})
}

func validID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i, b := range []byte(s) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || i > 0 && (b == '_' || b == '-') {
			continue
		}
		return false
	}
	return true
}

func originHost(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", ErrConfiguration
	}
	return u.Host, nil
}

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrSession
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func tokenHash(token string) ([32]byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	return sha256.Sum256([]byte(token)), err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == token
}

type session struct {
	profile string
	csrf    string
	expires time.Time
}
type requestBinding struct {
	owner            *Sessions
	hash             [32]byte
	actor, requestID string
	finished         atomic.Bool
}
type bindingKey struct{}

type Sessions struct {
	mu              sync.Mutex
	profiles        map[string]Profile
	bootstrap       map[[32]byte]Bootstrap
	active          map[[32]byte]session
	operationOwners map[string]string
	now             func() time.Time
	origin, host    string
}

func NewSessions(c Config) (*Sessions, error) {
	host, err := originHost(c.Origin)
	if err != nil || !c.Synthetic || len(c.Profiles) < 1 || len(c.Profiles) > 8 || len(c.Bootstraps) < 1 || len(c.Bootstraps) > 8 {
		return nil, ErrConfiguration
	}
	s := &Sessions{profiles: map[string]Profile{}, bootstrap: map[[32]byte]Bootstrap{}, active: map[[32]byte]session{}, now: time.Now, origin: c.Origin, host: host}
	if run, err := hex.DecodeString(c.RunID); err != nil || len(run) != 16 {
		return nil, ErrConfiguration
	}
	s.operationOwners = map[string]string{}
	for _, p := range c.Profiles {
		if !validID(p.Name) || !validID(p.ActorID) || len(p.Scopes) < 1 || len(p.Scopes) > 8 {
			return nil, ErrConfiguration
		}
		if _, ok := s.profiles[p.Name]; ok {
			return nil, ErrConfiguration
		}
		seen := map[string]bool{}
		for _, v := range p.Scopes {
			k := v.OrganizationID + "/" + v.MembershipID
			if !validID(v.OrganizationID) || !validID(v.MembershipID) || strings.TrimSpace(v.Label) == "" || len(v.Label) > 120 || seen[k] {
				return nil, ErrConfiguration
			}
			seen[k] = true
		}
		p.Scopes = append([]Choice(nil), p.Scopes...)
		s.profiles[p.Name] = p
		// Public journal partition, not a credential or permission. Stable across
		// sessions for this run/actor, never an input to business authorization.
		sum := sha256.Sum256([]byte("softteros.demo.operation-owner.v1/" + c.RunID + "/" + p.ActorID))
		s.operationOwners[p.Name] = hex.EncodeToString(sum[:])
	}
	now := s.now()
	for _, b := range c.Bootstraps {
		h, ok := tokenHash(b.Token)
		if !ok || !b.ExpiresAt.After(now) || b.ExpiresAt.After(now.Add(5*time.Minute)) {
			return nil, ErrConfiguration
		}
		if _, ok := s.profiles[b.Profile]; !ok {
			return nil, ErrConfiguration
		}
		if _, ok := s.bootstrap[h]; ok {
			return nil, ErrConfiguration
		}
		b.Token = "" // Keep only the hash; never retain the bootstrap credential.
		s.bootstrap[h] = b
	}
	return s, nil
}

func (s *Sessions) exchange(token string) (string, session, error) {
	h, ok := tokenHash(token)
	if !ok {
		return "", session{}, ErrSession
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.bootstrap[h]
	if !ok || !s.now().Before(b.ExpiresAt) {
		return "", session{}, ErrSession
	}
	value, err := newToken()
	if err != nil {
		return "", session{}, err
	}
	csrf, err := newToken()
	if err != nil {
		return "", session{}, err
	}
	delete(s.bootstrap, h)
	for key, v := range s.active {
		if !s.now().Before(v.expires) {
			delete(s.active, key)
		}
	}
	v := session{profile: b.Profile, csrf: csrf, expires: s.now().Add(30 * time.Minute)}
	key, _ := tokenHash(value)
	s.active[key] = v
	return value, v, nil
}

func (s *Sessions) lookup(token string) (session, bool) {
	h, ok := tokenHash(token)
	if !ok {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.active[h]
	return v, ok && s.now().Before(v.expires)
}

func (s *Sessions) bind(ctx context.Context, token, csrf, org, member string) (context.Context, func(), string, error) {
	v, ok := s.lookup(token)
	if !ok || subtle.ConstantTimeCompare([]byte(csrf), []byte(v.csrf)) != 1 {
		return nil, nil, "", ErrSession
	}
	p := s.profiles[v.profile]
	allowed := false
	for _, pair := range p.Scopes {
		if pair.OrganizationID == org && pair.MembershipID == member {
			allowed = true
		}
	}
	if !allowed {
		return nil, nil, "", ErrSession
	}
	// Hex is inside the existing request identifier grammar; browser values are never reused.
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, nil, "", ErrSession
	}
	h, _ := tokenHash(token)
	b := &requestBinding{owner: s, hash: h, actor: p.ActorID, requestID: "req_" + hex.EncodeToString(id[:])}
	deadline := s.now().Add(20 * time.Second)
	if v.expires.Before(deadline) {
		deadline = v.expires
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	return context.WithValue(bounded, bindingKey{}, b), func() { b.finished.Store(true); cancel() }, b.requestID, nil
}

// Called by ListIntake only after its actor/organization fences are held. The
// profile is an immutable synthetic fixture; the live session and THIS request
// are rechecked, without network I/O, stale attestation, or caller permission claims.
func (s *Sessions) CurrentEnquiryRead(ctx context.Context, request enquirypg.ReadIdentityRequest) (enquirypg.ReadAttestation, error) {
	if err := ctx.Err(); err != nil {
		return enquirypg.ReadAttestation{}, err
	}
	b, ok := ctx.Value(bindingKey{}).(*requestBinding)
	if !ok || b.owner != s || b.finished.Load() || request.ActorID != b.actor || request.RequestID != b.requestID {
		return enquirypg.ReadAttestation{}, ErrSession
	}
	s.mu.Lock()
	v, ok := s.active[b.hash]
	s.mu.Unlock()
	if !ok || !s.now().Before(v.expires) || s.profiles[v.profile].ActorID != request.ActorID {
		return enquirypg.ReadAttestation{}, ErrSession
	}
	return enquirypg.ReadAttestation{Actor: authz.Actor{ID: request.ActorID, Authenticated: true, Human: true}, RequestID: request.RequestID}, nil
}

// FirstCreator calls this after fencing. Share only the request/session identity
// check; current enquiries.create authority remains inside its transaction.
func (s *Sessions) CurrentCreation(ctx context.Context, request enquirypg.CreationIdentityRequest) (enquirypg.CreationAttestation, error) {
	attestation, err := s.CurrentEnquiryRead(ctx, enquirypg.ReadIdentityRequest{ActorID: request.ActorID, RequestID: request.RequestID})
	if err != nil {
		return enquirypg.CreationAttestation{}, err
	}
	return enquirypg.CreationAttestation{Actor: attestation.Actor, RequestID: attestation.RequestID}, nil
}

// ReviewStarter calls this under its fences. Identity does not confer review
// entitlement or a grant; both are checked by the existing review transaction.
func (s *Sessions) CurrentEnquiryReview(ctx context.Context, request enquirypg.ReviewIdentityRequest) (enquirypg.ReviewAttestation, error) {
	attestation, err := s.CurrentEnquiryRead(ctx, enquirypg.ReadIdentityRequest{ActorID: request.ActorID, RequestID: request.RequestID})
	if err != nil {
		return enquirypg.ReviewAttestation{}, err
	}
	return enquirypg.ReviewAttestation{Actor: attestation.Actor, RequestID: attestation.RequestID}, nil
}
