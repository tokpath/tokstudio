CREATE INDEX cooperation_procurement_positive_fifo
 ON cooperation_procurement_lots(buyer_id,delivered_at,id) WHERE remaining>0;
