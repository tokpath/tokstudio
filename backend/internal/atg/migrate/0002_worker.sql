-- No polling per payment. One shared wake signal is coalesced per transaction.
CREATE FUNCTION atg_worker_wake() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM pg_notify('tokenhub_worker_'||md5(TG_TABLE_SCHEMA),TG_ARGV[0]);
 RETURN NEW;
END $$;
CREATE TRIGGER atg_order_deadline AFTER INSERT ON atg_orders
 FOR EACH ROW WHEN (NEW.status='pending') EXECUTE FUNCTION atg_worker_wake('atg_orders');
CREATE TRIGGER atg_inventory_changed AFTER UPDATE OF balance,held ON ledger_accounts
 FOR EACH ROW WHEN (NEW.purpose='procurement:atg' AND (OLD.balance-OLD.held)<>(NEW.balance-NEW.held))
 EXECUTE FUNCTION atg_worker_wake('stock');
