package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries"
	"github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/application"
	"github.com/bkasdk77-cmd/SoftterOs/internal/platform/authz"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type IntakeReader struct {
	db       scopedTransactions
	identity ReadIdentity
}

func NewIntakeReader(db *pg.DB, identity ReadIdentity) (*IntakeReader, error) {
	if db == nil || identity == nil {
		return nil, application.ErrEnquiryReadFailed
	}
	return &IntakeReader{db: db, identity: identity}, nil
}

// ListIntake returns only a committed, freshly authorized page. Trusted entry
// code binds ReadRequest's actor/request; the selected membership and organization
// are still verified. No enquiry locks, writes, grants or retries are performed.
func (r *IntakeReader) ListIntake(ctx context.Context, request application.ReadRequest, page application.IntakePageRequest) (application.IntakePage, error) {
	if r == nil || r.db == nil || r.identity == nil {
		return application.IntakePage{}, application.ErrEnquiryReadFailed
	}
	if page.Limit < 0 || page.Limit > 100 || (page.AfterEnquiryID != "" && !identifier(page.AfterEnquiryID)) {
		return application.IntakePage{}, application.ErrInvalidIntakePage
	}
	if page.Limit == 0 {
		page.Limit = 25
	}
	if !identifier(request.ActorID) || !identifier(request.OrganizationID) ||
		!identifier(request.MembershipID) || !identifier(request.RequestID) {
		return application.IntakePage{}, application.ErrEnquiryUnavailable
	}
	var candidate application.IntakePage
	err := r.db.WithTx(ctx, pg.Scope{ActorID: request.ActorID, OrganizationID: request.OrganizationID}, func(ctx context.Context, tx pg.Executor) error {
		policy, err := r.currentPolicy(ctx, tx, request)
		if err != nil {
			return err
		}
		at, err := authorityTime(ctx, tx, time.Time{})
		if err != nil {
			return err
		}
		if !policy.CanReadEnquiryIntake(request.OrganizationID, at) {
			return application.ErrEnquiryUnavailable
		}
		candidate, err = intakePage(ctx, tx, request.OrganizationID, page)
		if err != nil {
			return err
		}
		at, err = authorityTime(ctx, tx, at)
		if err != nil {
			return err
		}
		if !policy.CanReadEnquiryIntake(request.OrganizationID, at) {
			return application.ErrEnquiryUnavailable
		}
		return nil
	})
	if err != nil {
		return application.IntakePage{}, safeReadError(ctx, err)
	}
	return candidate, nil
}

func (r *IntakeReader) currentPolicy(ctx context.Context, tx pg.Executor, request application.ReadRequest) (authz.Context, error) {
	actorRevision, organizationRevision, err := lockAuthority(ctx, tx, request.ActorID, request.OrganizationID)
	if err != nil {
		var server *pgconn.PgError
		if errors.As(err, &server) && server.Code == "42501" && server.Message == "authority context unavailable" {
			return authz.Context{}, application.ErrEnquiryUnavailable
		}
		return authz.Context{}, errors.Join(ErrStorage, ctx.Err())
	}
	if actorRevision <= 0 || organizationRevision <= 0 {
		return authz.Context{}, ErrStored
	}
	identity, err := r.identity.CurrentEnquiryRead(ctx, ReadIdentityRequest{ActorID: request.ActorID, RequestID: request.RequestID})
	if err != nil {
		return authz.Context{}, errors.Join(application.ErrEnquiryReadFailed, ctx.Err())
	}
	if identity.RequestID != request.RequestID || identity.Actor.ID != request.ActorID ||
		!identity.Actor.Authenticated || !identity.Actor.Human {
		return authz.Context{}, application.ErrEnquiryUnavailable
	}
	member, err := currentMembership(ctx, tx, request.ActorID, request.OrganizationID, request.MembershipID, authz.CapabilityReadEnquiryIntake)
	if err == authz.ErrUnauthorized {
		return authz.Context{}, application.ErrEnquiryUnavailable
	}
	if err != nil {
		return authz.Context{}, err
	}
	return authz.NewContext(authz.ContextInput{Actor: identity.Actor, ActiveOrganizationID: request.OrganizationID, Membership: member}), nil
}

func intakePage(ctx context.Context, tx pg.Executor, organizationID string, page application.IntakePageRequest) (application.IntakePage, error) {
	rows, err := tx.Query(ctx, intakePageSQL, organizationID, string(enquiries.StateNew), page.AfterEnquiryID, page.Limit+1)
	if err != nil {
		return application.IntakePage{}, errors.Join(ErrStorage, ctx.Err())
	}
	defer rows.Close()
	items := make([]application.IntakeSummary, 0, page.Limit+1)
	previous := page.AfterEnquiryID
	for rows.Next() {
		var owner, state string
		var version int64
		var count int32
		var start, end pgtype.Date
		var item application.IntakeSummary
		if err := rows.Scan(&owner, &item.EnquiryID, &state, &version, &item.Destination, &count, &start, &end); err != nil {
			return application.IntakePage{}, errors.Join(ErrStorage, ctx.Err())
		}
		if owner != organizationID || !identifier(item.EnquiryID) || item.EnquiryID <= previous ||
			state != string(enquiries.StateNew) || version != 1 || len(items) >= page.Limit+1 {
			return application.IntakePage{}, ErrStored
		}
		item.State, item.Version, item.TravellerCount = enquiries.StateNew, 1, int(count)
		startDate, validStart := calendar(start)
		endDate, validEnd := calendar(end)
		if !validStart || !validEnd || enquiries.ValidateTravelDetails(item.Destination, item.TravellerCount, startDate, endDate) != nil {
			return application.IntakePage{}, ErrStored
		}
		item.TravelStart, item.TravelEnd = startDate, endDate
		items = append(items, item)
		previous = item.EnquiryID
	}
	if err := rows.Err(); err != nil {
		return application.IntakePage{}, errors.Join(ErrStorage, ctx.Err())
	}
	result := application.IntakePage{Items: items}
	if len(items) > page.Limit {
		result.NextAfterEnquiryID = items[page.Limit-1].EnquiryID
		result.Items = items[:page.Limit:page.Limit]
	}
	return result, nil
}

// One READ COMMITTED statement snapshot, with no enquiry row locks. The cursor
// is only a sorting boundary; it is never looked up or treated as authority.
const intakePageSQL = `SELECT e.organization_id::text,e.enquiry_id::text,e.state,e.version,
 e.destination,e.traveller_count,e.travel_start,e.travel_end
FROM softteros_enquiries.enquiries e
WHERE e.organization_id=$1 AND e.state=$2 AND e.assignee_membership_id IS NULL
 AND ($3::text='' OR e.enquiry_id COLLATE "C">$3::text COLLATE "C")
 AND softteros_access.context_organization()=$1
ORDER BY e.enquiry_id COLLATE "C" ASC LIMIT $4`
