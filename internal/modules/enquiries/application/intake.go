package application

import (
	"errors"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
)

var ErrInvalidIntakePage = errors.New("invalid enquiry intake page")

// IntakePageRequest is untrusted pagination input, not authority or a resource
// lookup. Zero Limit means 25; other accepted values are 1 through 100.
type IntakePageRequest struct {
	Limit          int
	AfterEnquiryID string
}

// IntakeSummary contains only the approved intake fields. Travel dates are both
// empty or YYYY-MM-DD calendar values, never converted through a timezone.
type IntakeSummary struct {
	EnquiryID      string
	State          enquiries.State
	Version        uint64
	Destination    string
	TravellerCount int
	TravelStart    string
	TravelEnd      string
}

// IntakePage is a statement snapshot, not a frozen queue. NextAfterEnquiryID is
// the last included ID only when another row existed in that snapshot. Every
// failed operation returns the zero value, including an empty continuation.
type IntakePage struct {
	Items              []IntakeSummary
	NextAfterEnquiryID string
}
