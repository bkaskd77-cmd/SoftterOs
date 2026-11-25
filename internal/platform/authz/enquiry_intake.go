package authz

import "time"

const CapabilityReadEnquiryIntake Capability = "enquiries.intake.read"

// CanReadEnquiryIntake permits only the owning organization's New, unassigned
// intake summaries. The storage operation must enforce that explicit resource
// scope. This grants neither assigned reads nor any workflow transition.
func (c Context) CanReadEnquiryIntake(ownerID string, at time.Time) bool {
	return c.actor.Human && c.validMembership(at) && ownerID == c.activeOrganizationID &&
		c.hasCapability(CapabilityReadEnquiryIntake)
}
