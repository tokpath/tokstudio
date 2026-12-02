DROP INDEX payments_intents_kvoucher_due;
CREATE INDEX payments_intents_kvoucher_due
 ON payments_intents(COALESCE(kvoucher_next_check_at,updated_at),merchant_id,order_id)
 WHERE state IN ('created','outcome_unknown') AND COALESCE(provider_id,'')<>'' AND kvoucher_terminal_checked_at IS NULL;

CREATE INDEX payments_intents_kvoucher_terminal_review
 ON payments_intents(operator_id,kvoucher_terminal_checked_at DESC,order_id DESC,merchant_id DESC)
 WHERE state IN ('created','outcome_unknown') AND kvoucher_terminal_checked_at IS NOT NULL;
