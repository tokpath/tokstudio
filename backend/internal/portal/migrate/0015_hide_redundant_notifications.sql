-- Keep the original notices, delivery facts and business events for audit.
UPDATE operations_notifications n SET hidden_at=statement_timestamp()
FROM commerce_events e
WHERE n.hidden_at IS NULL AND n.business_key='commerce:' || e.id::text
AND (e.kind IN ('order.created','order.receipt_allocated','renewal.authorized','renewal.reconfirmed')
 OR e.kind='renewal.cancelled' AND coalesce(btrim(e.payload->>'evidence'),'')='');

UPDATE operations_notifications n SET hidden_at=statement_timestamp()
FROM incentives_events e
WHERE n.hidden_at IS NULL AND n.business_key='incentive:' || e.id::text
AND e.kind IN ('withdrawal.requested','withdrawal.approved','withdrawal.policy_changed',
 'registration.reward_promised','registration.reward_delivery_pending','policy.changed','campaign.version_published');

UPDATE operations_notifications n SET hidden_at=statement_timestamp()
FROM remediation_events e
WHERE n.hidden_at IS NULL AND n.business_key='remediation:' || e.id::text
AND (e.action IN ('refund.approved','refund.manual_execution_started','refund.provider_execution_started',
 'refund.destination_proposed','refund.destination_authorized')
 OR e.action='refund.requested' AND EXISTS(SELECT 1 FROM organization_customers c WHERE c.id=n.recipient_id));

UPDATE operations_notifications n SET hidden_at=statement_timestamp()
WHERE n.hidden_at IS NULL AND n.business_key LIKE 'replenishment:%:created:prepared';

-- The publishing operator already has the retail plan in its pricing history.
UPDATE operations_notifications n SET hidden_at=statement_timestamp()
FROM tokenhub_catalog_changes c, portal_staff staff
WHERE n.hidden_at IS NULL AND c.kind='price' AND c.payload->'scope'->>'kind'='retail'
AND n.business_key='catalog:' || c.id AND n.operator_id::text=c.operator_id
AND n.recipient_id=staff.id;

-- The successful first-listing command or an applied version-zero enable
-- establishes when the model first became available at this operator.
WITH first_listings AS (
 SELECT split_part(scope, ':', 2) AS operator_id, response->>'id' AS model_id, created_at AS listed_at
 FROM portal_commands
 WHERE scope LIKE 'operator:%:pricing:%' AND response->>'status'='configured'
 AND response->>'message'='本经营方已上架此模型。'
 UNION ALL
 SELECT operator_id, resource_id, applied_at
 FROM tokenhub_catalog_changes
 WHERE kind='listing' AND state='applied' AND expected_version=0 AND payload->>'enabled'='true'
)
UPDATE operations_notifications n SET hidden_at=statement_timestamp()
FROM tokenhub_catalog_changes c
JOIN tokenhub_catalog_change_notices delivered ON delivered.change_id=c.id
WHERE n.hidden_at IS NULL AND c.kind='price' AND c.resource_id<>'*'
AND n.business_key='catalog:' || c.id
AND n.operator_id::text=delivered.operator_id AND n.recipient_id::text=delivered.recipient_id
AND EXISTS(SELECT 1 FROM organization_customers customer WHERE customer.id=n.recipient_id)
AND (EXISTS(
 SELECT 1 FROM first_listings first
 WHERE first.operator_id=delivered.operator_id AND first.model_id=c.resource_id AND first.listed_at>c.created_at
) OR EXISTS(
 SELECT 1 FROM tokenhub_catalog_changes prior
 WHERE prior.kind='listing' AND prior.state='applied' AND prior.payload->>'enabled'='false'
 AND prior.operator_id=delivered.operator_id AND prior.resource_id=c.resource_id AND prior.applied_at<=c.created_at
 AND (EXISTS(
  SELECT 1 FROM tokenhub_catalog_changes next
  WHERE next.kind='listing' AND next.state='applied' AND next.operator_id=prior.operator_id
  AND next.resource_id=prior.resource_id AND next.expected_version=prior.expected_version+1 AND next.applied_at>c.created_at
 ) OR EXISTS(
  SELECT 1 FROM tokenhub_model_listings current
  WHERE current.operator_id=prior.operator_id AND current.public_model_id=prior.resource_id
  AND current.version=prior.expected_version+1 AND NOT current.enabled
 ))
));
