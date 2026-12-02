ALTER TABLE payments_intents ADD COLUMN IF NOT EXISTS kvoucher_terminal_status text;
ALTER TABLE payments_intents ADD COLUMN IF NOT EXISTS kvoucher_terminal_checked_at timestamptz;
