-- Delivery companies (package companies). They are nobody's tenant: one
-- company serves many shops. Money is in hundredths.
CREATE TABLE IF NOT EXISTS delivery_companies (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT NOT NULL,
    phone TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'suspended')),
    created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS delivery_companies_email_idx ON delivery_companies (lower(email));

CREATE TABLE IF NOT EXISTS delivery_company_members (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    company_id BIGINT NOT NULL REFERENCES delivery_companies (id),
    name TEXT NOT NULL,
    login TEXT NOT NULL,
    phone TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('manager', 'driver')),
    active BOOLEAN NOT NULL DEFAULT TRUE,
    on_duty BOOLEAN NOT NULL DEFAULT TRUE,
    -- raised to sign the member out everywhere
    token_version BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS delivery_company_members_login_idx ON delivery_company_members (lower(login));
CREATE INDEX IF NOT EXISTS delivery_company_members_company_idx ON delivery_company_members (company_id);

-- a shop and a company that work together, or were asked to
CREATE TABLE IF NOT EXISTS delivery_links (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    company_id BIGINT NOT NULL REFERENCES delivery_companies (id),
    shop_id TEXT NOT NULL,
    shop_name TEXT NOT NULL,
    currency TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'invited' CHECK (status IN ('invited', 'active', 'ended')),
    -- {"": default price, "area": price}; proposed ones wait for the company
    prices JSONB NOT NULL DEFAULT '{}',
    proposed JSONB,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS delivery_links_open_idx ON delivery_links (company_id, shop_id) WHERE status <> 'ended';
CREATE INDEX IF NOT EXISTS delivery_links_shop_idx ON delivery_links (shop_id);

CREATE TABLE IF NOT EXISTS delivery_statements (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    link_id BIGINT NOT NULL REFERENCES delivery_links (id),
    jobs BIGINT NOT NULL,
    collected BIGINT NOT NULL,
    charges BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    settled_at TIMESTAMPTZ,
    reference TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS delivery_statements_link_idx ON delivery_statements (link_id);

CREATE SEQUENCE IF NOT EXISTS delivery_jobs_seq;
CREATE TABLE IF NOT EXISTS delivery_jobs (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    link_id BIGINT NOT NULL REFERENCES delivery_links (id),
    company_id BIGINT NOT NULL REFERENCES delivery_companies (id),
    shop_id TEXT NOT NULL,
    -- the shop's own id of the order
    ref TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('offered', 'ready', 'assigned', 'out', 'delivered', 'failed', 'declined', 'cancelled')),
    driver_id BIGINT REFERENCES delivery_company_members (id),
    collect BIGINT NOT NULL DEFAULT 0 CHECK (collect >= 0),
    fee BIGINT NOT NULL DEFAULT 0 CHECK (fee >= 0),
    proof TEXT NOT NULL DEFAULT '',
    proof_path TEXT NOT NULL DEFAULT '',
    receiver TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    due_at TIMESTAMPTZ,
    -- number, customer, phone, address, items... as the shop sent them
    body JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    out_at TIMESTAMPTZ,
    done_at TIMESTAMPTZ,
    statement_id BIGINT REFERENCES delivery_statements (id),
    -- every change takes the next number; the shop has seen up to seen
    change BIGINT NOT NULL,
    seen BIGINT NOT NULL DEFAULT 0
);
-- an order is with one company at a time
CREATE UNIQUE INDEX IF NOT EXISTS delivery_jobs_open_idx ON delivery_jobs (shop_id, ref)
    WHERE status IN ('offered', 'ready', 'assigned', 'out');
CREATE INDEX IF NOT EXISTS delivery_jobs_company_idx ON delivery_jobs (company_id, status);
CREATE INDEX IF NOT EXISTS delivery_jobs_driver_idx ON delivery_jobs (driver_id, status);
CREATE INDEX IF NOT EXISTS delivery_jobs_owed_idx ON delivery_jobs (link_id) WHERE status = 'delivered' AND statement_id IS NULL;
CREATE INDEX IF NOT EXISTS delivery_jobs_unseen_idx ON delivery_jobs (change) WHERE seen < change;

-- outside couriers: a company with a courier has no people, it is an account
-- with a courier service. owner_shop is whose account it is ('': the
-- platform's, for every shop); settings are encrypted; hook is the secret
-- part of the address the courier reports to
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS courier TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS owner_shop TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS settings TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS hook TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS delivery_companies_courier_idx ON delivery_companies (courier, owner_shop) WHERE courier <> '';
CREATE UNIQUE INDEX IF NOT EXISTS delivery_companies_hook_idx ON delivery_companies (hook) WHERE hook <> '';
-- the courier's number of the parcel, its own name of where the parcel is,
-- and when it was last asked
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS number TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS progress TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS checked_at TIMESTAMPTZ;
CREATE UNIQUE INDEX IF NOT EXISTS delivery_jobs_number_idx ON delivery_jobs (company_id, number) WHERE number <> '';

-- the network: companies shops find by themselves. network is that it takes
-- jobs from shops nearby, at network_prices ({"": default, "area": price})
-- in currency; a base is where its drivers wait and how far they go to
-- collect
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS network BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_companies ADD COLUMN IF NOT EXISTS network_prices JSONB NOT NULL DEFAULT '{}';
CREATE TABLE IF NOT EXISTS delivery_bases (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    company_id BIGINT NOT NULL REFERENCES delivery_companies (id),
    name TEXT NOT NULL,
    latitude DOUBLE PRECISION NOT NULL CHECK (latitude BETWEEN -90 AND 90),
    longitude DOUBLE PRECISION NOT NULL CHECK (longitude BETWEEN -180 AND 180),
    radius_km DOUBLE PRECISION NOT NULL CHECK (radius_km > 0),
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS delivery_bases_company_idx ON delivery_bases (company_id);
-- a link the network made, not an agreement
ALTER TABLE delivery_links ADD COLUMN IF NOT EXISTS network BOOLEAN NOT NULL DEFAULT FALSE;
-- a job sent through the network: when the search for a company began, and
-- until when this one may answer
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS search_at TIMESTAMPTZ;
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS answer_by TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS delivery_jobs_answer_idx ON delivery_jobs (answer_by) WHERE status = 'offered' AND answer_by IS NOT NULL;
-- what the platform takes of a delivery the network brought a company:
-- amount and a percentage of the company's price, by currency. A job keeps
-- the fee it was offered with; platform_paid_at is when the company paid it
CREATE TABLE IF NOT EXISTS delivery_network_fees (
    currency TEXT PRIMARY KEY,
    amount BIGINT NOT NULL CHECK (amount >= 0),
    percent DOUBLE PRECISION NOT NULL CHECK (percent BETWEEN 0 AND 100)
);
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS platform_fee BIGINT NOT NULL DEFAULT 0;
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS platform_paid_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS delivery_jobs_platform_fee_idx ON delivery_jobs (company_id)
    WHERE status = 'delivered' AND platform_fee > 0 AND platform_paid_at IS NULL;
