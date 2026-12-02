DROP INDEX payments_intents_kvoucher_due;
CREATE INDEX payments_intents_kvoucher_due
 ON payments_intents(created_at,merchant_id,order_id)
 WHERE state IN ('created','outcome_unknown','executing') AND COALESCE(provider_id,'')<>'' AND kvoucher_terminal_checked_at IS NULL;

CREATE INDEX commerce_orders_due_payment_reservation ON commerce_orders(created_at,id)
 WHERE status='pending' AND external_allocated_money=0 AND internal_status<>'captured';

CREATE TRIGGER payments_intents_unpaid_orders_wakeup
 AFTER UPDATE OF state,kvoucher_terminal_status ON payments_intents FOR EACH ROW
 WHEN ((NEW.state='closed' AND OLD.state IS DISTINCT FROM NEW.state) OR
  (NEW.kvoucher_terminal_status IN ('expired','rejected') AND OLD.kvoucher_terminal_status IS DISTINCT FROM NEW.kvoucher_terminal_status))
 EXECUTE FUNCTION notify_portal_worker('unpaid_orders');
