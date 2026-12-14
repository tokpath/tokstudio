-- Refund decisions and transfers are separate. Only actual outgoing
-- observations can contribute cash amounts to a historic statement.
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,status,amount,currency,quantity,
 occurred_at,created_at,staff_ref,evidence_ref,details)
 SELECT 'case',r.id,r.operator_id,r.customer_id,r.order_id,r.state,r.amount_money,o.currency,r.credit_atg,
 r.completed_at,r.created_at,r.requested_by,r.evidence,jsonb_strip_nulls(jsonb_build_object(
 'kind',r.kind,'reason',r.reason,'grant',r.grant_id,'balance',r.internal_money,'commission',r.commission_money))
 FROM remediation_cases r LEFT JOIN history_orders o ON o.id=r.order_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,parent_ref,status,created_at,staff_ref,evidence_ref)
 SELECT 'review',r.case_id::text||'/'||r.reviewer_id,c.operator_id,c.customer_id,c.order_id,c.id,r.decision,r.created_at,
 r.reviewer_id,r.evidence FROM remediation_reviews r JOIN remediation_cases c ON c.id=r.case_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,status,amount,currency,
 occurred_at,created_at,reference,details)
 SELECT 'refund_leg',l.id,l.operator_id,c.customer_id,c.order_id,l.receipt_id,c.id,l.state,l.amount_money,o.currency,
 l.completed_at,l.created_at,l.execution_reference,jsonb_strip_nulls(jsonb_build_object('settled',l.settled_money,
 'source_operator_id',l.source_operator_id,'excess',l.excess_money,'misdirected',l.misdirected_money,
 'mode',l.execution_mode,'refund_id',l.payment_refund_id,'wallet_allocation',w.allocation_id))
 FROM remediation_refund_legs l JOIN remediation_cases c ON c.id=l.case_id
 LEFT JOIN history_orders o ON o.id=c.order_id LEFT JOIN remediation_wallet_links w ON w.leg_id=l.id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,status,amount,currency,
 occurred_at,created_at,reference,evidence_ref,details)
 SELECT 'refund_payment',p.id,l.operator_id,c.customer_id,c.order_id,l.receipt_id,l.id,p.fee_status,p.amount::numeric,
 p.currency,p.occurred_at,p.created_at,coalesce(x.transaction_hash,b.fact_id),p.evidence,
 jsonb_strip_nulls(jsonb_build_object('book_amount',p.actual_money,'fee_book',p.fee_money,'network',x.network,
 'verified_by',x.verified_by,'verification',x.verification_method,'fact_id',b.fact_id,'authorization',x.authorization_id))
 FROM remediation_payment_observations p JOIN remediation_refund_legs l ON l.id=p.leg_id
 JOIN remediation_cases c ON c.id=l.case_id LEFT JOIN remediation_external_refund_observations x ON x.observation_id=p.id
 LEFT JOIN remediation_payment_fact_bindings b ON b.observation_id=p.id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,amount,currency,
 occurred_at,created_at,reference,evidence_ref,staff_ref,details)
 SELECT 'refund_fee',p.id,p.operator_id,c.customer_id,c.order_id,l.receipt_id,p.observation_id,p.fee_money,o.currency,
 p.occurred_at,p.created_at,p.reference,p.evidence,p.actor_id,jsonb_build_object('journal',p.journal_id)
 FROM remediation_refund_fee_confirmations p JOIN remediation_refund_legs l ON l.id=p.leg_id
 JOIN remediation_cases c ON c.id=l.case_id LEFT JOIN history_orders o ON o.id=c.order_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,status,amount,
 created_at,reference,evidence_ref,staff_ref,details)
 SELECT 'refund_route',d.id::text,d.operator_id,d.customer_id,c.order_id,d.receipt_id,d.leg_id::text,'verified',d.amount_money,d.created_at,
 d.payer_authorization_reference,d.verification_evidence,d.verified_by::text,
 jsonb_build_object('network',d.network,'asset',d.asset,'proposal',d.proposal_id,'version',d.route_version)
 FROM remediation_refund_destination_authorizations d JOIN remediation_refund_legs l ON l.id=d.leg_id JOIN remediation_cases c ON c.id=l.case_id
 UNION ALL SELECT 'refund_failure',d.id::text,d.operator_id,c.customer_id,c.order_id,l.receipt_id,d.leg_id::text,d.result,NULL,d.created_at,
 d.external_reference,d.evidence,d.verified_by::text,jsonb_build_object('verified_at',d.verified_at,'closed_ref',d.no_further_payment_reference)
 FROM remediation_manual_refund_failures d JOIN remediation_refund_legs l ON l.id=d.leg_id JOIN remediation_cases c ON c.id=l.case_id
 UNION ALL SELECT 'refund_closure',d.id::text,d.operator_id,c.customer_id,c.order_id,l.receipt_id,d.leg_id::text,'closed',d.settled_money,d.created_at,
 d.no_further_payment_reference,d.evidence,d.actor_id::text,jsonb_build_object('reason',d.reason,'remaining',d.remaining_money,'payment_id',d.payment_refund_id)
 FROM remediation_refund_execution_closures d JOIN remediation_refund_legs l ON l.id=d.leg_id JOIN remediation_cases c ON c.id=l.case_id;
INSERT INTO history_events(kind,source_key,operator_id,receipt_id,status,amount,created_at,reference,details)
 SELECT 'refund_match',r.receipt_id::text||'/'||r.fact_id,r.operator_id,r.receipt_id,NULL,r.actual_money,r.created_at,r.reference,
 jsonb_build_object('fact',r.fact_id,'settled',r.settled_money,'remaining',r.remaining_money,'excess',r.excess_money)
 FROM remediation_receipt_refund_observations r;
INSERT INTO history_events(kind,source_key,operator_id,receipt_id,status,amount,created_at,occurred_at,reference,evidence_ref,details)
 SELECT 'chargeback',id,operator_id,receipt_id,state,amount_money,created_at,resolved_at,provider_case_id,evidence,
 jsonb_build_object('reason',reason,'recovered',recovered_money,'provider',provider) FROM remediation_chargebacks;
INSERT INTO history_events(kind,source_key,operator_id,receipt_id,parent_ref,amount,created_at,evidence_ref)
 SELECT 'recovery',r.id,c.operator_id,c.receipt_id,c.id,r.amount_money,r.created_at,r.evidence
 FROM remediation_chargeback_recoveries r JOIN remediation_chargebacks c ON c.id=r.chargeback_id;
INSERT INTO history_events(kind,source_key,operator_id,receipt_id,order_id,parent_ref,amount,status,created_at,details)
 SELECT 'chargeback_claim',r.chargeback_id::text||'/'||r.order_id,c.operator_id,r.receipt_id,r.order_id,r.chargeback_id,
 r.amount_money,r.state,c.created_at,'{}'::jsonb FROM remediation_chargeback_order_claims r JOIN remediation_chargebacks c ON c.id=r.chargeback_id
 UNION ALL SELECT 'chargeback_event',r.chargeback_id::text||'/'||r.source_event_id,r.operator_id,c.receipt_id,NULL,r.chargeback_id,
 r.amount_money,r.state,c.created_at,jsonb_build_object('event',r.source_event_id) FROM remediation_chargeback_events r JOIN remediation_chargebacks c ON c.id=r.chargeback_id
 UNION ALL SELECT 'chargeback_hold',r.id::text,r.operator_id,c.receipt_id,r.order_id,r.chargeback_id,
 r.amount,r.state,r.created_at,jsonb_build_object('hold_id',r.hold_id,'kind',r.kind,'grant',r.grant_id)
 FROM remediation_chargeback_holds r JOIN remediation_chargebacks c ON c.id=r.chargeback_id;

-- Non-cash transfers, wallet consumption and grants retain both their
-- historical source and destination, without recreating spending power.
INSERT INTO history_events(kind,source_key,operator_id,customer_id,quantity,occurred_at,created_at,staff_ref,evidence_ref,details)
 SELECT 'gift',id,original_operator_id,customer_id,amount_atg,effective_at,created_at,actor_id,evidence,
 jsonb_strip_nulls(jsonb_build_object('grant',grant_id,'reason',reason,'expired_at',expires_at,'responsible_id',operator_id))
 FROM commerce_manual_gifts;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,status,created_at,reference,evidence_ref,details)
 SELECT 'subscription',id,original_operator_id,customer_id,source_order_id,status,created_at,authorized_quote_id,authorization_evidence,
 jsonb_build_object('product_id',package_id,'notice',notice_evidence,'notice_at',notice_delivered_at,'next_due',next_due_at)
 FROM commerce_subscriptions;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,amount,currency,created_at,details)
 SELECT 'wallet_source',l.id,l.source_operator_id,l.customer_id,l.top_up_order_id,l.receipt_id,l.receipt_allocation_id,
 l.amount_money,o.currency,l.created_at,jsonb_build_object('spent',l.spent_money,'responsible_id',l.operator_id)
 FROM commerce_wallet_funding_lots l JOIN history_orders o ON o.id=l.top_up_order_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,amount,currency,status,created_at,reference,details)
 SELECT 'wallet_use',a.id,l.source_operator_id,l.customer_id,c.source_order_id,l.receipt_id,l.id,
 a.amount_money,o.currency,a.status,c.created_at,c.reference_id,jsonb_strip_nulls(jsonb_build_object(
 'action',c.kind,'command',a.command_id,'refunded',a.refunded_money,'restored',a.restored_money,'original',a.original_allocation_id))
 FROM commerce_wallet_funding_allocations a JOIN commerce_wallet_funding_lots l ON l.id=a.lot_id
 JOIN commerce_wallet_funding_commands c ON c.id=a.command_id JOIN history_orders o ON o.id=l.top_up_order_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,receipt_id,parent_ref,amount,currency,created_at,reference)
 SELECT 'wallet_refund',r.allocation_id::text||'/'||r.fact_id,a.operator_id,a.customer_id,a.order_id,a.receipt_id,a.source_key,
 r.amount_money,a.currency,r.created_at,r.fact_id FROM commerce_wallet_refund_observations r
 JOIN history_events a ON a.kind='wallet_use' AND a.source_key=r.allocation_id::text;

-- These are recorded purchase and supply costs, not active procurement.
INSERT INTO history_events(kind,source_key,operator_id,order_id,amount,currency,quantity,occurred_at,created_at,reference,details)
 SELECT 'stock_delivery',l.id,l.buyer_id,o.id,l.paid_money,o.currency,l.paid_atg+l.gift_atg,l.delivered_at,l.delivered_at,l.receipt_reference,
 jsonb_build_object('order_ref',l.order_id,'paid_atg',l.paid_atg,'gift_atg',l.gift_atg,'remaining',l.remaining,
 'paid_consumed',l.paid_consumed,'gift_consumed',l.gift_consumed,'paid_removed',l.paid_removed,'gift_removed',l.gift_removed,'exit_terms',l.exit_terms)
 FROM cooperation_procurement_lots l LEFT JOIN history_orders o ON o.id::text=l.order_id;
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,amount,quantity,occurred_at,created_at,reference,staff_ref,evidence_ref,details)
 SELECT 'usage_cost',p.buyer_id::text||'/'||p.request_id,p.buyer_id,p.request_id,p.cost_money,p.deducted,p.created_at,p.created_at,
 p.supplier_id::text,NULL,NULL,jsonb_strip_nulls(jsonb_build_object('actual',p.actual,'shortfall',p.shortfall,
 'responsible_id',p.shortfall_operator_id,'allocations',p.source_allocations)) FROM cooperation_procurement_settlements p
 UNION ALL SELECT 'stock_reversal',r.id::text,r.buyer_id,r.request_id,r.cost_money,r.quantity,r.created_at,r.created_at,
 r.journal_id::text,r.actor_id,r.evidence,jsonb_build_object('sources',r.sources) FROM cooperation_procurement_reversals r
 UNION ALL SELECT 'stock_removal',r.id::text,r.buyer_id,NULL,r.book_cost_money,r.quantity,r.created_at,r.created_at,
 r.journal_id::text,r.actor_id,r.evidence,jsonb_build_object('reason',r.reason,'mode',r.mode,'sources',r.sources)
 FROM cooperation_procurement_removals r;
INSERT INTO history_events(kind,source_key,operator_id,order_id,amount,currency,status,created_at,reference,details)
 SELECT 'replenishment',r.id,r.buyer_id,r.purchase_order_id,r.amount_money,o.currency,r.state,r.created_at,r.provider_id,
 jsonb_build_object('updated_at',r.updated_at,'error_code',r.error_code,'approval',r.authorization_id)
 FROM cooperation_replenishment_attempts r LEFT JOIN history_orders o ON o.id=r.purchase_order_id;
INSERT INTO history_events(kind,source_key,operator_id,created_at,occurred_at,status,reference,details)
 SELECT 'responsibility',takeover_id,from_operator_id,created_at,created_at,'moved',to_operator_id,
 jsonb_build_object('actor',actor_id,'evidence',evidence) FROM commerce_responsibility_transfers;
INSERT INTO history_events(kind,source_key,operator_id,created_at,occurred_at,status,reference,details)
 SELECT 'reconciliation',d.id,d.operator_id,r.created_at,d.resolved_at,d.state,d.reference,
 jsonb_build_object('subject',d.domain,'kind',d.kind,'unit',d.unit,'expected',d.expected,'actual',d.actual,
 'journal_id',d.adjustment_reference,'reason',d.resolution_reason,'staff',d.resolved_by)
 FROM operations_discrepancies d JOIN operations_reconciliations r ON r.id=d.run_id;

-- A contract once made available to the buyer remains readable.
INSERT INTO history_events(kind,source_key,operator_id,reference,parent_ref,created_at,staff_ref,details)
 SELECT 'purchase_contract',id,supplier_id,contract_attachment_id,buyer_id,created_at,created_by,
 jsonb_build_object('name',name,'terms',terms_summary,'terms_ref',terms_reference,'version',version)
 FROM cooperation_purchase_quotes WHERE coalesce(contract_attachment_id,'')<>'';
CREATE INDEX history_contract_access ON history_events(operator_id,parent_ref,reference) WHERE kind='purchase_contract';
