package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{
		ID: "030_fiscal",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
CREATE TABLE IF NOT EXISTS vetapp_private.registers (
    zip text PRIMARY KEY CHECK (zip <> ''),
    token_hash text NOT NULL UNIQUE CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    serial text NOT NULL UNIQUE CHECK (serial <> ''),
    inn text NOT NULL CHECK (inn ~ '^[0-9]{10}([0-9]{2})?$'),
    tax_system int NOT NULL CHECK (tax_system IN (0,1,2,4,5)),
    vat int NOT NULL CHECK (vat IN (-1,0,5,7,10,22)),
    last_seen timestamptz, shift int NOT NULL DEFAULT 0, fn text NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS vetapp_private.cashiers (
    zip text REFERENCES vetapp_private.registers, user_id bigint NOT NULL,
    name text NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 64),
    inn text NOT NULL CHECK (inn ~ '^[0-9]{12}$'),
    PRIMARY KEY (zip,user_id)
);
CREATE TABLE IF NOT EXISTS vetapp_private.fiscal_services (
    zip text REFERENCES vetapp_private.registers, tp int NOT NULL,
    name text NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 64),
    PRIMARY KEY (zip,tp)
);
CREATE TABLE IF NOT EXISTS vetapp_private.fiscal_shifts (
    id text PRIMARY KEY, zip text NOT NULL REFERENCES vetapp_private.registers,
    user_id bigint NOT NULL, action text NOT NULL CHECK (action IN ('OpenShift','CloseShift')),
    created_at timestamptz NOT NULL DEFAULT now(), sent_at timestamptz, finished_at timestamptz,
    confirmed boolean NOT NULL DEFAULT false
);
CREATE UNIQUE INDEX IF NOT EXISTS fiscal_one_shift ON vetapp_private.fiscal_shifts(zip) WHERE finished_at IS NULL;
ALTER TABLE vetapp_private.fiscal_shifts ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON vetapp_private.fiscal_shifts FROM PUBLIC;
CREATE TABLE IF NOT EXISTS vetapp_private.fiscal_sales (
    id text PRIMARY KEY, zip text NOT NULL REFERENCES vetapp_private.registers,
    pet text NOT NULL, cashier_id bigint NOT NULL, request_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    cash bigint NOT NULL CHECK (cash >= 0), card bigint NOT NULL CHECK (card >= 0),
    CHECK (cash + card > 0), discount int NOT NULL CHECK (discount BETWEEN 0 AND 99),
    procedure_ids jsonb NOT NULL, payload jsonb NOT NULL, fn text NOT NULL,
    state text NOT NULL CHECK (state IN ('queued','checking','review','issued')),
    document text, signature text, issued_at timestamptz,
    UNIQUE (zip,request_key), UNIQUE (fn,document)
);
CREATE INDEX IF NOT EXISTS fiscal_sales_pet ON vetapp_private.fiscal_sales(zip,pet,created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS fiscal_one_pending ON vetapp_private.fiscal_sales(zip) WHERE state <> 'issued';
ALTER TABLE vetapp_private.registers ENABLE ROW LEVEL SECURITY;
ALTER TABLE vetapp_private.cashiers ENABLE ROW LEVEL SECURITY;
ALTER TABLE vetapp_private.fiscal_services ENABLE ROW LEVEL SECURITY;
ALTER TABLE vetapp_private.fiscal_sales ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON vetapp_private.registers, vetapp_private.cashiers, vetapp_private.fiscal_services, vetapp_private.fiscal_sales FROM PUBLIC;
`).Error
		},
	})
}
