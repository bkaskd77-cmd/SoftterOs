\set ON_ERROR_STOP on

-- This disposable database has migrations 001 through 004, including the
-- independent assigned-read entitlement. No fixture grants are runtime policy.
INSERT INTO softteros_access.actors VALUES ('intake-upgrade-actor');
INSERT INTO softteros_access.organizations VALUES ('intake-upgrade-org');
INSERT INTO softteros_access.memberships VALUES
    ('intake-upgrade-org','intake-upgrade-member','intake-upgrade-actor',true,false,'2000-01-01+00','9999-01-01+00');
INSERT INTO softteros_access.membership_enquiry_capabilities
    SELECT 'intake-upgrade-org','intake-upgrade-member',cap
    FROM unnest(ARRAY['enquiries.create','enquiries.review','enquiries.qualify','enquiries.read']) cap;

DO $$
DECLARE failed_constraint text;
BEGIN
    BEGIN
        INSERT INTO softteros_access.membership_enquiry_capabilities
            VALUES ('intake-upgrade-org','intake-upgrade-member','enquiries.intake.read');
    EXCEPTION WHEN check_violation THEN
        GET STACKED DIAGNOSTICS failed_constraint = CONSTRAINT_NAME;
    END;
    IF failed_constraint IS DISTINCT FROM 'membership_enquiry_capabilities_capability_check' THEN
        RAISE EXCEPTION 'expected baseline allowlist to reject enquiries.intake.read';
    END IF;
END $$;

CREATE TEMP TABLE intake_upgrade_entitlements AS
    TABLE softteros_access.membership_enquiry_capabilities;
CREATE TEMP VIEW intake_upgrade_security AS
SELECT jsonb_build_object('acl',c.relacl,'rls',c.relrowsecurity,'forced',c.relforcerowsecurity,
    'policies',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.policyname)
        FROM pg_catalog.pg_policies p
        WHERE p.schemaname='softteros_access' AND p.tablename='membership_enquiry_capabilities')) AS facts
FROM pg_catalog.pg_class c
WHERE c.oid='softteros_access.membership_enquiry_capabilities'::regclass;
CREATE TEMP TABLE intake_upgrade_security_before AS TABLE intake_upgrade_security;

\ir ../migrations/005_enquiry_intake_read.sql

DO $$
BEGIN
    IF EXISTS (
        (TABLE softteros_access.membership_enquiry_capabilities EXCEPT TABLE intake_upgrade_entitlements)
        UNION ALL
        (TABLE intake_upgrade_entitlements EXCEPT TABLE softteros_access.membership_enquiry_capabilities)
    ) THEN
        RAISE EXCEPTION 'intake upgrade changed entitlements or granted permission automatically';
    END IF;
    IF (SELECT facts FROM intake_upgrade_security) IS DISTINCT FROM
        (SELECT facts FROM intake_upgrade_security_before) THEN
        RAISE EXCEPTION 'intake upgrade changed privileges or row security';
    END IF;
END $$;

-- Positive new-capability control and an exact negative outcome. Both roll back.
BEGIN;
INSERT INTO softteros_access.membership_enquiry_capabilities
    VALUES ('intake-upgrade-org','intake-upgrade-member','enquiries.intake.read');
DO $$
DECLARE failed_constraint text;
BEGIN
    BEGIN
        INSERT INTO softteros_access.membership_enquiry_capabilities
            VALUES ('intake-upgrade-org','intake-upgrade-member','enquiries.unsupported');
    EXCEPTION WHEN check_violation THEN
        GET STACKED DIAGNOSTICS failed_constraint = CONSTRAINT_NAME;
    END;
    IF failed_constraint IS DISTINCT FROM 'membership_enquiry_capabilities_capability_check' THEN
        RAISE EXCEPTION 'intake upgrade accepted an unsupported capability';
    END IF;
END $$;
ROLLBACK;
