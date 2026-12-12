ALTER TABLE payments_intents ADD COLUMN kvoucher_order_no text;
CREATE UNIQUE INDEX payments_kvoucher_order_no ON payments_intents(merchant_id, kvoucher_order_no)
    WHERE kvoucher_order_no IS NOT NULL;
