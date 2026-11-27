package demo

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	key, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	return Config{Synthetic: true, RunID: strings.Repeat("a", 32), Origin: "http://127.0.0.1:8080", Profiles: []Profile{
		{Name: "alex", ActorID: "actor-alex", Scopes: []Choice{{"org-a", "member-a", "Organization A"}, {"org-b", "member-b", "Organization B"}}},
		{Name: "blair", ActorID: "actor-blair", Scopes: []Choice{{"org-b", "member-blair", "Organization B"}}},
	}, Bootstraps: []Bootstrap{{Token: key, Profile: "alex", ExpiresAt: time.Now().Add(4 * time.Minute)}}}
}

func TestDemoConfigurationFailsClosed(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"not opt-in":            func(c *Config) { c.Synthetic = false },
		"public bind":           func(c *Config) { c.Origin = "http://0.0.0.0:8080" },
		"hostname":              func(c *Config) { c.Origin = "http://localhost:8080" },
		"origin path":           func(c *Config) { c.Origin += "/" },
		"no credential":         func(c *Config) { c.Bootstraps = nil },
		"short credential":      func(c *Config) { c.Bootstraps[0].Token = "public" },
		"old credential":        func(c *Config) { c.Bootstraps[0].ExpiresAt = time.Now().Add(-time.Second) },
		"long lived credential": func(c *Config) { c.Bootstraps[0].ExpiresAt = time.Now().Add(time.Hour) },
		"unknown profile":       func(c *Config) { c.Bootstraps[0].Profile = "other" },
		"malformed actor":       func(c *Config) { c.Profiles[0].ActorID = "actor/claim" },
		"duplicate scope":       func(c *Config) { c.Profiles[0].Scopes = append(c.Profiles[0].Scopes, c.Profiles[0].Scopes[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			c := testConfig(t)
			change(&c)
			if s, err := NewSessions(c); err == nil || s != nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	file := filepath.Join(t.TempDir(), "private.json")
	data, _ := json.Marshal(testConfig(t))
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(file); err != nil {
		t.Fatal("valid private config rejected")
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(file); err == nil {
		t.Fatal("public credential file accepted")
	}
}

func TestDemoRequestBoundIdentity(t *testing.T) {
	c := testConfig(t)
	s, err := NewSessions(c)
	if err != nil {
		t.Fatal(err)
	}
	// Mutation of the caller's fixture cannot rebind this immutable registry.
	c.Profiles[0].Scopes[0].MembershipID = "forged"
	token, v, err := s.exchange(c.Bootstraps[0].Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.exchange(c.Bootstraps[0].Token); err == nil {
		t.Fatal("bootstrap replay accepted")
	}
	ctx, finish, id, err := s.bind(context.Background(), token, v.csrf, "org-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	request := enquirypg.ReadIdentityRequest{ActorID: "actor-alex", RequestID: id}
	got, err := s.CurrentEnquiryRead(ctx, request)
	if err != nil || got.Actor.ID != "actor-alex" || !got.Actor.Authenticated || !got.Actor.Human || got.RequestID != id {
		t.Fatal("expected request-bound synthetic actor")
	}
	for name, r := range map[string]enquirypg.ReadIdentityRequest{"actor": {ActorID: "actor-blair", RequestID: id}, "request": {ActorID: "actor-alex", RequestID: "client-id"}} {
		t.Run(name, func(t *testing.T) {
			if got, err := s.CurrentEnquiryRead(ctx, r); err == nil || got != (enquirypg.ReadAttestation{}) {
				t.Fatal("mismatched attestation accepted")
			}
		})
	}
	if _, err = s.CurrentEnquiryRead(context.Background(), request); err == nil {
		t.Fatal("unbound context accepted")
	}
	other, _ := NewSessions(testConfig(t))
	if _, err = other.CurrentEnquiryRead(ctx, request); err == nil {
		t.Fatal("foreign registry accepted")
	}
	finish()
	if _, err = s.CurrentEnquiryRead(ctx, request); err == nil {
		t.Fatal("completed request reused")
	}
	for _, scope := range [][2]string{{"org-a", "member-b"}, {"org-b", "member-a"}, {"org-b", "member-blair"}} {
		if _, _, _, err = s.bind(context.Background(), token, v.csrf, scope[0], scope[1]); err == nil {
			t.Fatal("selector became authority")
		}
	}
	if _, _, _, err = s.bind(context.Background(), token, "wrong", "org-a", "member-a"); err == nil {
		t.Fatal("CSRF check bypassed")
	}
}

func TestDemoDistinctActorAndExactExpiry(t *testing.T) {
	c := testConfig(t)
	key, _ := newToken()
	c.Bootstraps = append(c.Bootstraps, Bootstrap{key, "blair", time.Now().Add(time.Minute)})
	s, _ := NewSessions(c)
	token, v, err := s.exchange(key)
	if err != nil {
		t.Fatal(err)
	}
	ctx, finish, id, err := s.bind(context.Background(), token, v.csrf, "org-b", "member-blair")
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	got, err := s.CurrentEnquiryRead(ctx, enquirypg.ReadIdentityRequest{ActorID: "actor-blair", RequestID: id})
	if err != nil || got.Actor.ID != "actor-blair" || got.RequestID != id {
		t.Fatal("second actor was not preserved")
	}
	s.now = func() time.Time { return v.expires }
	if _, ok := s.lookup(token); ok {
		t.Fatal("exact session expiry accepted")
	}
	if _, err = s.CurrentEnquiryRead(ctx, enquirypg.ReadIdentityRequest{ActorID: "actor-blair", RequestID: id}); err == nil {
		t.Fatal("expired attestation accepted")
	}
}

func TestDemoDatabaseConfiguration(t *testing.T) {
	id := strings.Repeat("a", 32)
	c := Config{Synthetic: true, RunID: id, Socket: "/private/socket", Port: 5432, Database: "demo_" + id + "_db", RuntimeUser: "demo_" + id + "_runtime"}
	if _, err := c.DatabaseConfig(); err != nil {
		t.Fatal(err)
	}
	c.RuntimeUser = "bkask"
	if _, err := c.DatabaseConfig(); err == nil {
		t.Fatal("administrator config accepted")
	}
}

func TestDemoCreationKeyAndJournalOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creation.key")
	for _, size := range []int{0, 31, 33} {
		if err := os.WriteFile(path, make([]byte, size), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadCreationKey(path); err == nil {
			t.Fatal("invalid key accepted")
		}
	}
	key := []byte(strings.Repeat("k", 32)) // Public unit-test key only.
	if os.WriteFile(path, key, 0600) != nil {
		t.Fatal("fixture")
	}
	got, err := ReadCreationKey(path)
	if err != nil || string(got) != string(key) {
		t.Fatal("explicit key not preserved")
	}
	if os.Chmod(path, 0644) != nil {
		t.Fatal("fixture")
	}
	if _, err = ReadCreationKey(path); err == nil {
		t.Fatal("public key file")
	}
	c := testConfig(t)
	s, _ := NewSessions(c)
	again, _ := NewSessions(c)
	if s.operationOwners["alex"] != again.operationOwners["alex"] || s.operationOwners["alex"] == s.operationOwners["blair"] {
		t.Fatal("owner stability/isolation")
	}
	c.RunID = strings.Repeat("b", 32)
	other, _ := NewSessions(c)
	if s.operationOwners["alex"] == other.operationOwners["alex"] {
		t.Fatal("owner reused in new run")
	}
	for _, run := range []string{"", "invalid"} {
		c.RunID = run
		if _, err = NewSessions(c); err == nil {
			t.Fatal("invalid run accepted")
		}
	}
}
