-- Previous quotes were daily references. Do not invent an intraday time.
ALTER TABLE atg_payouts ADD COLUMN rate_source text NOT NULL DEFAULT '',
 ADD COLUMN quoted_at timestamptz,ADD COLUMN fetched_at timestamptz;
