package authz_test

import (
	"testing"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
)

func TestEnquiryIntakePolicy(t *testing.T) {
	start := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	base := authz.ContextInput{
		Actor: authz.Actor{ID: "actor-intake", Authenticated: true, Human: true}, ActiveOrganizationID: "org-intake",
		Membership: authz.Membership{ID: "member-intake", ActorID: "actor-intake", OrganizationID: "org-intake", Active: true,
			ValidFrom: start, ValidUntil: end, Capabilities: []authz.Capability{"enquiries.intake.read"}},
	}
	for _, ids := range [][3]string{{"actor-intake", "member-intake", "org-intake"}, {"actor-other", "member-other", "org-other"}} {
		in := base
		in.Actor.ID, in.Membership.ActorID, in.Membership.ID = ids[0], ids[0], ids[1]
		in.ActiveOrganizationID, in.Membership.OrganizationID = ids[2], ids[2]
		for _, at := range []time.Time{start, end.Add(-time.Nanosecond)} {
			if !authz.NewContext(in).CanReadEnquiryIntake(ids[2], at) {
				t.Fatal("independent valid intake membership denied")
			}
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*authz.ContextInput)
	}{
		{"unauthenticated", func(in *authz.ContextInput) { in.Actor.Authenticated = false }},
		{"nonhuman", func(in *authz.ContextInput) { in.Actor.Human = false }},
		{"missing actor", func(in *authz.ContextInput) { in.Actor.ID = "" }},
		{"missing active org", func(in *authz.ContextInput) { in.ActiveOrganizationID = "" }},
		{"wrong active org", func(in *authz.ContextInput) { in.ActiveOrganizationID = "org-other" }},
		{"wrong member actor", func(in *authz.ContextInput) { in.Membership.ActorID = "actor-other" }},
		{"wrong member org", func(in *authz.ContextInput) { in.Membership.OrganizationID = "org-other" }},
		{"malformed member", func(in *authz.ContextInput) { in.Membership.ID = "bad id" }},
		{"inactive", func(in *authz.ContextInput) { in.Membership.Active = false }},
		{"revoked", func(in *authz.ContextInput) { in.Membership.Revoked = true }},
		{"missing capability", func(in *authz.ContextInput) { in.Membership.Capabilities = nil }},
		{"other capabilities and admin", func(in *authz.ContextInput) {
			in.Membership.Capabilities = []authz.Capability{authz.CapabilityCreateEnquiry, authz.CapabilityReviewEnquiry, authz.CapabilityQualifyEnquiry, authz.CapabilityReadEnquiry, "admin", "*"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.edit(&in)
			if authz.NewContext(in).CanReadEnquiryIntake("org-intake", start) {
				t.Fatal("invalid or unrelated authority allowed intake")
			}
		})
	}
	policy := authz.NewContext(base)
	for _, at := range []time.Time{time.Time{}, start.Add(-time.Nanosecond), end} {
		if policy.CanReadEnquiryIntake("org-intake", at) {
			t.Fatal("membership validity boundary ignored")
		}
	}
	if policy.CanReadEnquiryIntake("org-other", start) || (authz.Context{}).CanReadEnquiryIntake("org-intake", start) {
		t.Fatal("owner or zero-context boundary ignored")
	}
	if policy.CanReadAssignedEnquiries(start) {
		t.Fatal("intake implied assigned-read permission")
	}
	if _, err := policy.AuthorizeEnquiryCreation(start); err != authz.ErrUnauthorized {
		t.Fatal("intake implied creation")
	}
	// A valid scoped grant still cannot substitute for the missing workflow entitlement.
	for _, capability := range []authz.Capability{authz.CapabilityReviewEnquiry, authz.CapabilityQualifyEnquiry} {
		in := base
		in.TransitionGrant = authz.EnquiryTransitionGrant{ID: "grant-intake", ActorID: in.Actor.ID, MembershipID: in.Membership.ID,
			OrganizationID: in.ActiveOrganizationID, EnquiryID: "enquiry-intake", Capability: capability, Active: true, ValidFrom: start, ValidUntil: end}
		if _, err := authz.NewContext(in).AuthorizeEnquiryTransition("enquiry-intake", "org-intake", capability, start); err != authz.ErrTransitionUnauthorized {
			t.Fatal("intake implied workflow authority")
		}
	}
}
