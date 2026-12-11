const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { execFileSync } = require('node:child_process');

const root = path.resolve(__dirname, '../..');
const document = JSON.parse(fs.readFileSync(path.join(__dirname, 'tokenhub.json'), 'utf8'));
const metadata = JSON.parse(fs.readFileSync(path.join(__dirname, 'operator-operations.json'), 'utf8'));
const resolve = value => value.$ref ? document.components.schemas[value.$ref.split('/').at(-1)] : value;
const operation = (resource, method = 'post') => document.paths[`/v1/operators/{operatorId}/${resource}`][method];
const body = resource => resolve(operation(resource).requestBody.content['application/json'].schema);

test('playground submits with the selected API key and looks up the original admitted request', () => {
  const submit = document.paths['/v1/me/playground'].post;
  const lookup = document.paths['/v1/me/playground/request'].get;
  const payloads = submit.requestBody.content;
  for (const type of ['application/json', 'multipart/form-data']) {
    const schema = resolve(payloads[type].schema);
    assert.ok(schema.required.includes('key_id'));
    assert.equal(schema.properties.key_id.format, 'uuid');
  }
  assert.ok(submit.parameters.some(p => p.$ref === '#/components/parameters/IdempotencyKey'));
  for (const op of [submit, lookup]) {
    assert.deepEqual(op.security, [{ BrowserSession: [] }]);
    assert.equal(op.responses['200'].content['application/json'].schema.$ref, '#/components/schemas/PlaygroundResult');
    assert.equal(op.responses['200'].headers['X-TokenHub-Request-ID'].schema.format, 'uuid');
  }
  assert.equal(submit.responses['202'].content['application/json'].schema.$ref, '#/components/schemas/PlaygroundResult');
  assert.deepEqual(lookup.parameters.map(p => [p.name, p.in, p.required, p.schema.format]), [
    ['key_id', 'query', true, 'uuid'],
    ['idempotency_key', 'query', true, 'uuid'],
  ]);
  assert.equal(lookup.requestBody, undefined);
  assert.equal(lookup.responses['404'].content['application/json'].schema.$ref, '#/components/schemas/APIError');
  assert.deepEqual(document.components.schemas.Request.properties.source.enum, ['api', 'playground']);
});

test('owned temporary result offers an optional playground preview alongside the original result', () => {
  const result = document.paths['/v1/me/requests/{id}/result'].get;
  assert.deepEqual(result.security, [{ BrowserSession: [] }]);
  const view = result.parameters.find(parameter => parameter.name === 'view');
  assert.equal(view.in, 'query');
  assert.equal(view.required, false);
  assert.deepEqual(view.schema.enum, ['preview', 'image']);
  const index = result.parameters.find(parameter => parameter.name === 'index');
  assert.equal(index.in, 'query');
  assert.deepEqual(index.schema, { type: 'integer', minimum: 0, maximum: 3 });
  const content = result.responses['200'].content;
  assert.deepEqual(content['application/json'].schema.anyOf, [{ $ref: '#/components/schemas/PlaygroundResult' }, {}]);
  for (const mediaType of ['application/octet-stream', 'audio/*', 'video/*', 'image/png', 'image/jpeg', 'image/webp', 'image/gif']) {
    assert.equal(content[mediaType].schema.contentEncoding, 'binary');
  }
  assert.equal(result.responses['200'].headers['X-TokenHub-Request-ID'].schema.format, 'uuid');
  assert.equal(result.responses['410'].content['application/json'].schema.$ref, '#/components/schemas/APIError');
  const fields = document.components.schemas.PlaygroundResult.properties;
  assert.equal(fields.images.maxItems, 4);
  const summary = fields.vector_summary;
  assert.deepEqual(summary.required, ['count']);
  assert.deepEqual(summary.properties.count, { type: 'integer', minimum: 0 });
  assert.deepEqual(summary.properties.dimensions, { type: 'integer', minimum: 1 });
});

test('brand mail contracts cover platform SMTP and OEM inheritance with brand-scoped authority', () => {
  const op = operation('mail');
  assert.equal(op['x-required-permission'], 'branding.manage');
  assert.equal(operation('mail/test')['x-required-permission'], 'branding.manage');
  assert.deepEqual(body('mail/test').properties, {});
  assert.deepEqual(resolve(document.paths['/v1/auth/language'].post.requestBody.content['application/json'].schema).properties.language.enum, ['zh','en','ja','ru','hi','ms','th']);
  assert.match(op.description, /Channels.*cannot configure SMTP/);
  const alternatives = op.requestBody.content['application/json'].schema.oneOf.map(resolve);
  assert.equal(alternatives.length, 2);
  const platform = alternatives.find(schema => !schema.properties.mode);
  const oem = alternatives.find(schema => schema.properties.mode);
  assert.deepEqual(platform.required, ['enabled', 'host', 'port', 'from', 'security']);
  assert.deepEqual(oem.required, ['mode']);
  assert.deepEqual(oem.properties.mode.enum, ['platform', 'custom']);
  const conditionalFields = oem.allOf.flatMap(rule => {
    assert.deepEqual(rule.if.properties.mode.enum, ['custom']);
    return rule.then.required;
  });
  assert.deepEqual(conditionalFields, platform.required);
  for (const schema of alternatives) {
    assert.equal(schema.properties.password.writeOnly, true);
    assert.equal(schema.required.includes('password'), false);
    assert.equal(schema.properties.from_name.type, 'string');
    assert.equal(schema.required.includes('from_name'), false);
  }
});

test('user and channel invite responses share the six-character uppercase format',()=>{
 const schemas=document.components.schemas;
 assert.equal(schemas.InviteCode.pattern,'^[0-9A-Z]{6}$');
 for(const name of ['Referral','ChannelInvitation']) assert.equal(resolve(schemas[name].properties.invite_code).pattern,'^[0-9A-Z]{6}$');
});

test('registration and password recovery expose code expiry and explicit resend operations', () => {
  const { paths, components: { schemas } } = document;
  const code = schemas.EmailVerificationCode;
  assert.equal(code.pattern, '^[0-9A-Z]{8}$');
  assert.equal(code.writeOnly, true);
  for (const [path, id] of [['registrations', 'registration_id'], ['password-resets', 'id']]) {
    const initial = paths['/v1/auth/' + path].post;
    const resend = paths['/v1/auth/' + path + '/resend'].post;
    assert.deepEqual(resend.requestBody.content['application/json'].schema.required, [id]);
    for (const operation of [initial, resend]) {
      const delivery = resolve(operation.responses['200'].content['application/json'].schema);
      for (const key of [id, 'expires_at', 'server_time', 'message']) assert.ok(delivery.required.includes(key));
    }
    assert.equal(resend.responses['429'].headers['Retry-After'].schema.type, 'integer');
  }
  for (const path of ['verify', 'password-resets/complete']) {
    const alternatives = paths['/v1/auth/' + path].post.requestBody.content['application/json'].schema.oneOf;
    assert.equal(alternatives.find(option => option.properties.code).properties.code.$ref, '#/components/schemas/EmailVerificationCode');
    assert.equal(alternatives.find(option => option.properties.token).properties.token.writeOnly, true);
  }
});

test('channel invitations require exact channel customer access and expose a typed brand link',()=>{
 const invitation=document.paths['/v1/operators/{operatorId}/customer-invitation'].get;
 assert.equal(invitation['x-required-permission'],'customers.read');
 const schema=resolve(invitation.responses['200'].content['application/json'].schema);
 for(const field of ['invite_code','invite_url','brand_name','enabled','registration_open']) assert.ok(schema.required.includes(field));
});

test('supplier cost drill-downs expose the exact scoped filters and statement detail', () => {
  const requests = operation('requests', 'get');
  const statements = operation('supplier-costs', 'get');
  for (const op of [requests, statements]) {
    assert.equal(op['x-required-permission'], 'platform.manage');
    assert.equal(op.responses['200'].content['application/json'].schema.$ref, '#/components/schemas/ResourcePage');
    const parameters = Object.fromEntries(op.parameters.filter(parameter => parameter.in === 'query').map(parameter => [parameter.name, parameter]));
    for (const key of ['cursor', 'supplier', 'currency', 'view', 'record', 'basis', 'from', 'to']) assert.ok(parameters[key], key);
    assert.equal(parameters.currency.schema.pattern, '^[A-Z]{2,12}$');
    assert.equal(parameters.record.schema.format, 'uuid');
    assert.equal(parameters.from.schema.format, 'date-time');
    assert.equal(parameters.to.schema.format, 'date-time');
  }

  const queryOf = (op, name) => op.parameters.find(parameter => parameter.in === 'query' && parameter.name === name);
  assert.deepEqual(queryOf(requests, 'view').schema.enum, ['requests', 'supplier-costs']);
  assert.deepEqual(queryOf(requests, 'basis').schema.enum, ['recorded']);
  assert.match(queryOf(requests, 'basis').description, /accepted_month.*reported.*has_reference/);
  assert.match('2026-12', new RegExp(queryOf(requests, 'accepted_month').schema.pattern));
  assert.doesNotMatch('2026-13', new RegExp(queryOf(requests, 'accepted_month').schema.pattern));
  for (const status of ['awaiting_usage', 'missing_evidence', 'reported', 'has_reference', 'reference_only']) {
    assert.ok(queryOf(requests, 'status').schema.enum.includes(status), status);
  }
  assert.match(requests.description, /own calls.*Charge correction additionally requires refunds.manage/);
  assert.match(requests.description, /attempts across operating scopes/);

  assert.deepEqual(queryOf(statements, 'view').schema.enum, ['all', 'api-billed', 'subscription-billed']);
  assert.deepEqual(queryOf(statements, 'basis').schema.enum, ['service']);
  assert.equal(queryOf(statements, 'q'), undefined);
  assert.equal(queryOf(statements, 'status'), undefined);
  assert.match(statements.description, /exact metered statement lookup.*supplier-reported costs grouped by original currency/);
});

test('receipt inputs record gross cash without routine merchant-fee entry',()=>{
 const receipt=body('payments');
 assert.equal(receipt.properties.net_money,undefined);
 assert.match(receipt.properties.settlement_amount.description,/含支付手续费/);
 assert.equal(receipt.properties.original_fee_amount,undefined);
 assert.equal(receipt.properties.fee_money,undefined);
 assert.equal(document.paths['/v1/operators/{operatorId}/payments/{id}/accounting'],undefined);
 const feePath='payments/{id}/confirm_receipt_fee';
 const confirm=body(feePath);
 assert.equal(operation(feePath)['x-required-permission'],'payments.manage');
 assert.deepEqual(confirm.required,['original_fee_amount','evidence']);
 assert.match('0',new RegExp(resolve(confirm.properties.original_fee_amount).pattern));
 assert.doesNotMatch('-1',new RegExp(resolve(confirm.properties.original_fee_amount).pattern));
 const progress=operation('payments','get').parameters.find(p=>p.name==='status').schema.enum;
 assert.ok(progress.includes('allocated') && progress.includes('unallocated'));
 assert.ok(!progress.includes('pending') && !progress.includes('confirmed'));
});

test('reports export only content and dates and download a private CSV', () => {
  const input = body('exports');
  assert.deepEqual(Object.keys(input.properties).sort(), ['from','kind','to']);
  assert.deepEqual(input.properties.kind.enum, ['financial','orders','payments','requests','procurement','ledger']);
  assert.ok(document.paths['/v1/operators/{operatorId}/exports/{id}/download'].get.responses['200'].content['text/csv']);
  const report = document.components.schemas.FinancialReport;
  for (const field of ['sales','procurement','usage']) assert.ok(report.required.includes(field));
});

test('settings remove unused workspaces and avoid duplicate human evidence inputs', () => {
  for (const resource of ['risk', 'retention']) {
    assert.equal(document.paths[`/v1/operators/{operatorId}/${resource}`], undefined);
    assert.equal(metadata.some(entry => entry.resource === resource), false);
  }
  const business = document.components.schemas.Operator_business_status_set;
  assert.equal(business.properties.evidence_reference, undefined);
  assert.ok(business.properties.expected_version);
  const notice = metadata.find(entry => entry.resource === 'notifications' && entry.name === 'announce');
  assert.ok(notice.fields.find(field => field.name === 'recipient_id').lookup_url);
  assert.notEqual(notice.fields.find(field => field.name === 'reference').required, true);
  const restriction = metadata.find(entry => entry.resource === 'restrictions' && entry.name === 'freeze');
  assert.equal(restriction.fields.find(field => field.name === 'scope_kind').kind, 'hidden');
  assert.equal(restriction.fields.some(field => field.name === 'evidence'), false);
  assert.ok(restriction.fields.find(field => field.name === 'scope_id').lookup_url);
});

test('marketing uses named offers and usage limits while KOL only concedes commission', () => {
  const merchant = document.components.schemas.Operator_marketing_publish;
  assert.ok(merchant.properties.name);
  assert.ok(merchant.properties.total_use_limit);
  assert.equal(merchant.properties.gift_budget_atg, undefined);
  assert.equal(merchant.properties.discount_budget_money, undefined);
  const kol = resolve(document.paths['/v1/me/activities'].post.requestBody.content['application/json'].schema);
  assert.ok(kol.properties.concession_rate);
  assert.equal(kol.properties.final_price_money, undefined);
  assert.equal(kol.properties.gift_atg, undefined);
  const policy = document.components.schemas.Operator_commissions_policy;
  assert.ok(policy.properties.direct_percent);
  assert.equal(policy.properties.direct_rate, undefined);
});

test('manual KOL qualification requires staff marketing authority and a reason for the exact customer', () => {
  const path = 'marketing/customers/{id}/kol-qualification';
  const grant = operation(path);
  const input = body(path);
  assert.equal(grant['x-required-permission'], 'marketing.manage');
  assert.deepEqual(grant.security, [{ BrowserSession: [] }]);
  assert.deepEqual(grant.parameters.filter(p => p.in === 'path').map(p => [p.name, p.schema.format]), [['operatorId', 'uuid'], ['id', 'uuid']]);
  assert.ok(grant.parameters.some(p => p.$ref === '#/components/parameters/IdempotencyKey'));
  assert.ok(grant.parameters.some(p => p.$ref === '#/components/parameters/CSRF'));
  assert.deepEqual(input.required, ['evidence']);
  assert.deepEqual(Object.keys(input.properties), ['evidence']);
  assert.doesNotMatch('  ', new RegExp(input.properties.evidence.pattern));
  assert.equal(document.paths['/v1/me/' + path], undefined);
  const section = document.components.schemas.OperatorContext.properties.sections.items;
  assert.equal(section.properties.manual_kol_granted_at.format, 'date-time');
  assert.ok(!section.required.includes('manual_kol_granted_at'));
});

test('workflow target templates become query parameters without inventing path parameters', () => {
  for (const resource of ['coverage']) {
    const action = operation(resource);
    const target = action.parameters.find(parameter => parameter.name === 'target_operator_id');
    assert.equal(target.in, 'query');
    assert.equal(target.schema.format, 'uuid');
    assert.deepEqual(action.parameters.filter(parameter => parameter.in === 'path').map(parameter => parameter.name), ['operatorId']);
  }
  for (const [url, methods] of Object.entries(document.paths)) {
    assert.doesNotMatch(url, /[?#]/);
    const expected = [...url.matchAll(/\{([^}]+)\}/g)].map(match => match[1]).sort();
    for (const action of Object.values(methods)) assert.deepEqual(action.parameters.filter(parameter => parameter.in === 'path').map(parameter => parameter.name).sort(), expected);
  }
});

test('theme inheritance accepts null, preserves version and keeps logo uploads multipart', () => {
  for (const resource of ['branding', 'channel-themes']) {
    const theme = body(resource);
    assert.ok(theme.required.includes('expected_version'));
    const values = theme.properties.values.properties;
    assert.equal(values.support_url, undefined);
    for (const key of ['primary_color', 'background_color', 'text_color', 'logo_url']) assert.deepEqual(values[key].type, ['string', 'null']);
    assert.equal(values.primary_color.pattern, '^#[0-9a-fA-F]{6}$');
    assert.equal(theme.properties.target_operator_id, undefined);
  }
  const upload = operation('branding/logo').requestBody.content;
  assert.equal(upload['application/json'], undefined);
  assert.equal(resolve(upload['multipart/form-data'].schema).properties.file.format, 'binary');
  assert.ok(document.paths['/v1/branding/assets/{id}/content'].get.responses['200'].content['image/png']);
});

test('domain selection uses a body target and explicit DNS/TLS row actions', () => {
  const domain = body('domains');
  assert.deepEqual(domain.required, ['hostname']);
  assert.equal(domain.properties.target_operator_id, undefined);
  for(const r of ['branding','channel-themes','branding/logo']) assert.equal(operation(r).parameters.some(p=>p.name==='target_operator_id'),false);
  assert.equal(operation('domains').parameters.some(parameter => parameter.name === 'target_operator_id'), false);
  for (const action of ['verify', 'enable', 'disable']) assert.ok(body(`domains/{id}/${action}`).required.includes('version'));
  assert.equal(metadata.some(item => ['branding', 'channel-themes'].includes(item.resource) && item.name === 'domain'), false);
});

test('permissions retain mutation authority for staff and organization creation', () => {
  assert.equal(operation('staff')['x-required-permission'], 'staff.manage');
  assert.equal(operation('staff/{id}/membership')['x-required-permission'], 'staff.manage');
  assert.equal(operation('operators')['x-required-permission'], 'organization.create');
  assert.equal(operation('coverage')['x-required-permission'], 'cooperation.manage');
  assert.equal(operation('branding')['x-required-permission'], 'branding.manage');
  assert.ok(metadata.every(item => item.permission));
});

test('model selectors document revisions, direct-buyer scope and billing effective-time requirements', () => {
  const models = operation('references/models', 'get');
  assert.equal(models.parameters.find(parameter => parameter.name === 'buyer_id').in, 'query');
  assert.equal(models.parameters.find(parameter => parameter.name === 'buyer_id').schema.items.format, 'uuid');
  assert.equal(models.parameters.find(parameter => parameter.name === 'buyer_id').explode, true);
  assert.equal(models.parameters.find(parameter => parameter.name === 'model_id').schema.items.type, 'string');
  const defaults = document.components.schemas.ModelReferenceDefaults;
  assert.ok(defaults.required.includes('listing_version'));
  assert.equal(defaults.properties.authorization_version.type, 'integer');
  assert.equal(defaults.required.includes('authorization_version'), false);
  assert.deepEqual(defaults.properties.authorizations.additionalProperties.required, ['version', 'enabled']);
  assert.equal(defaults.properties.routing_version.type, 'integer');
  assert.deepEqual(models.parameters.find(parameter => parameter.name === 'purpose').schema.enum, ['routing', 'listing', 'billing']);
  for (const property of ['model_enabled', 'can_enable', 'listing_enabled', 'authorization_enabled', 'pending_enabled', 'billing_effective_at_required']) {
    assert.equal(defaults.properties[property].type, 'boolean');
  }
  assert.equal(defaults.required.includes('billing_effective_at_required'), false);
  const billing = resolve(body('pricing')).oneOf.find(schema => schema.properties.action.const === 'billing');
  assert.equal(billing.properties.effective_at.format, 'date-time');
  assert.equal(billing.required.includes('effective_at'), false);
  assert.ok(operation('references/branding-brands', 'get').description.includes('channels are excluded'));
});

test('a model publication accepts a multi-capability profile and multiple price books with a shared effective time', () => {
  const publication = resolve(body('pricing')).oneOf.find(schema => schema.properties.action.const === 'model_pricing');
  assert.deepEqual(publication.required, ['action', 'model_id', 'expected_version']);
  assert.deepEqual(publication.anyOf, [{required:['billing']}, {required:['price']}, {required:['prices']}]);
  assert.deepEqual(publication.not, {required:['price','prices']});
  assert.deepEqual(publication.dependentRequired, {billing:['operations'], operations:['billing']});
  assert.equal(publication.properties.operations.uniqueItems, true);
  assert.deepEqual(publication.properties.operations.items.enum, document.components.schemas.PublicCapability.properties.operation.enum);
  assert.equal(publication.properties.effective_at.format, 'date-time');
  assert.equal(publication.properties.price.properties.rule.$ref, '#/components/schemas/PriceRule');
  assert.equal(publication.properties.prices.minItems, 1);
  assert.deepEqual(publication.properties.prices.items, publication.properties.price);
});

test('bulk listing and authorization keep a revision for every selected scope', () => {
  const writes = resolve(body('pricing')).oneOf;
  const listings = writes.find(schema => schema.properties.action.const === 'listing_batch');
  const grants = writes.find(schema => schema.properties.action.const === 'authorization_batch');
  const poolGrants = writes.find(schema => schema.properties.action.const === 'pool_authorization_batch');
  assert.deepEqual(poolGrants.properties.targets.items.required, ['pool_id', 'buyer_id', 'expected_version']);
  for (const batch of [listings, grants, poolGrants]) {
    assert.deepEqual(batch.required, ['action', 'enabled', 'targets']);
    assert.equal(batch.properties.targets.minItems, 1);
    assert.equal(batch.properties.targets.maxItems, 200);
    assert.equal(batch.properties.effective_at.format, 'date-time');
    assert.equal(batch.properties.targets.items.properties.expected_version.type, 'integer');
  }
  assert.deepEqual(listings.properties.targets.items.required, ['model_id', 'expected_version']);
  assert.deepEqual(grants.properties.targets.items.required, ['model_id', 'expected_version', 'buyer_id']);
  assert.equal(grants.properties.targets.items.properties.buyer_id.format, 'uuid');
});

test('pool pricing exposes scoped summaries with precise amounts and units', () => {
  const query = operation('pricing', 'get').parameters;
  assert.equal(query.find(p => p.name === 'price_summary').schema.type, 'boolean');
  assert.equal(query.find(p => p.name === 'buyer_id').schema.format, 'uuid');
  const summary = document.components.schemas.PoolModelPriceSummary.properties;
  assert.deepEqual(summary.status.enum, ['inherited', 'override', 'promotion', 'missing']);
  assert.equal(summary.components.maxItems, 3);
  for (const field of ['amount_atg', 'per', 'unit']) {
    assert.equal(summary.components.items.properties[field].type, 'string');
  }
  assert.equal(document.components.schemas.PricingPool.properties.has_current_inherited_price.type, 'boolean');
});

test('technical capability names match actual runtime operations and output DTOs retain operator context', () => {
  const operations = document.components.schemas.SupplierCapability.properties.operation.enum;
  assert.ok(operations.includes('image_generation'));
  assert.ok(operations.includes('video_generation'));
  assert.equal(operations.includes('image'), false);
  const supplier= document.components.schemas.SupplierModelWrite.properties.supplier_model;
  assert.ok(supplier.properties.base_url);
  assert.equal(supplier.properties.endpoints, undefined);
  assert.equal(supplier.properties.prices, undefined);
  assert.equal(document.components.schemas.SupplierCapability.properties.usage_rules, undefined);
  assert.ok(document.components.schemas.BillingProfile.properties.input);
  assert.ok(document.components.schemas.BillingProfile.properties.output);
  assert.equal(document.components.schemas.RouteLimits, undefined);
  const binding = document.components.schemas.RouteBindingInput.properties;
  assert.equal(binding.routing, undefined);
  assert.equal(binding.priority, undefined);
  assert.ok(binding.supplier_model_id);
  assert.ok(document.components.schemas.OperatorContext.properties.subject_operations);
  const customerContext = document.paths['/v1/operators/{operatorId}/customer-context/{id}'].get;
  const orderContext = document.paths['/v1/operators/{operatorId}/order-context/{id}'].get;
  assert.deepEqual(customerContext.parameters.filter(p => p.in === 'query').map(p => p.name), ['section', 'cursor', 'q', 'status', 'unit', 'from', 'to']);
  assert.deepEqual(orderContext.parameters.filter(p => p.in === 'query').map(p => p.name), ['section', 'cursor']);
  assert.ok(document.components.schemas.OperatorContext.properties.sections.items.properties.filters);
  assert.ok(document.paths['/v1/operators/{operatorId}/order-context/{id}/allocate']);
});

test('ledger inputs retain 18-place precision while price inputs and output reading retain 24 places', () => {
  const ledger = new RegExp(document.components.schemas.LedgerDecimal.pattern);
  const price = new RegExp(document.components.schemas.Decimal.pattern);
  assert.ok(ledger.test('0.123456789012345678'));
  assert.equal(ledger.test('0.1234567890123456789'), false);
  assert.ok(price.test('0.123456789012345678901234'));
  assert.equal(document.components.schemas.PriceRule.properties.multiplier.$ref, '#/components/schemas/Decimal');
  assert.equal(document.components.schemas.TopUpInput.properties.amount_money.$ref, '#/components/schemas/LedgerDecimal');
  const signed = new RegExp(document.components.schemas.SignedLedgerDecimal.pattern);
  assert.ok(signed.test('-0.123456789012345678'));
});

test('cache write price inputs accept both rate types and request charges identify the applied fallback', () => {
  const schemas = document.components.schemas;
  const cacheWrite = schemas.BillingItem.properties.cache_write;
  assert.equal(cacheWrite.type, 'array');
  assert.equal(cacheWrite.uniqueItems, true);
  assert.equal(cacheWrite.maxItems, 5);
  assert.deepEqual(cacheWrite.items.enum, ['all', '5m', '30m', '1h', '12h']);
  assert.equal(schemas.BillingItem.else.properties.cache_write.maxItems, 0);
  assert.equal(schemas.BillingProfile.properties.output.anyOf[0].items.allOf[1].properties.cache_write.maxItems, 0);
  assert.match(schemas.PriceRule.properties.components.description, /Omit a cache-write price component/);
  const charges = schemas.Request.properties.components.items;
  assert.deepEqual(charges.properties.price_basis.enum, ['cache_write_unified', 'cache_write_highest_tier', 'cache_write_input']);
  for (const field of ['price_basis', 'price_component', 'price_label']) {
    assert.ok(charges.properties[field]);
    assert.equal(charges.required.includes(field), false);
  }
});

test('fixed replenishment settings expose two metrics and revision checks without rule creation fields', () => {
  assert.equal(operation('alerts')['x-required-permission'], 'operations.manage');
  const settings=document.components.schemas.Operator_alerts_risk_settings;
  assert.deepEqual(settings.properties.metric.enum,['sales_space_atg','procurement_available_atg']);
  assert.equal(settings.properties.expected_version.type,'integer');
  assert.equal(settings.properties.recipients.type,'array');
  for(const field of ['id','name','critical','direction','escalation_recipients','escalate_minutes']) assert.equal(settings.properties[field],undefined);
  assert.equal(metadata.filter(item=>item.resource==='alerts').length,1);
});

test('procurement revisions explicitly retain authorization identity and require fresh consent', () => {
  const create = document.components.schemas.Operator_procurement_authorization;
  const revise = document.components.schemas.Operator_procurement_authorization_revision;
  assert.ok(create.required.includes('consent_confirmed'));
  assert.equal(create.properties.single_limit_money, undefined);
  assert.equal(create.properties.consent_reference, undefined);
  assert.equal(create.properties.id, undefined);
  assert.ok(revise.required.includes('id'));
  assert.ok(revise.required.includes('consent_confirmed'));
  assert.equal(revise.properties.renewed_consent_reference, undefined);
  assert.equal(revise.properties.consent_reference, undefined);
  assert.equal(revise.properties.expected_version.type, 'integer');
  assert.equal(revise.properties.payment.properties.payment_method.writeOnly, true);
  assert.equal(revise.properties.payment.properties.customer_ref.writeOnly, true);
});

test('payout methods retain their actual concurrency fields', () => {
  assert.equal(document.components.schemas.Operator_refunds_policy, undefined);
  for (const name of ['Operator_payment_methods_open_method']) {
    const method = document.components.schemas[name];
    assert.equal(method.properties.expected_version.type, 'integer');
    assert.equal(method.properties.payout_kind,undefined);
    assert.equal(method.properties.name,undefined);
    assert.ok(method.properties.method_kind.enum.includes('kvoucher'));
    assert.ok(method.properties.method_kind.enum.includes('offline'));
    assert.ok(method.properties.credentials);
    assert.ok(method.properties.payout_enabled);
    assert.equal(document.components.schemas.Operator_withdrawals_method, undefined);
    assert.equal(document.components.schemas.Operator_withdrawals_edit_method, undefined);
    assert.deepEqual(method.properties.fee_mode.enum, ['none', 'fixed', 'percent']);
    assert.equal(method.properties.fee_percent.$ref, '#/components/schemas/LedgerDecimal');
    assert.equal(method.properties.configuration, undefined);
    assert.equal(method.properties.requires_dual_approval, undefined);
    assert.equal(method.properties.minimum_money, undefined);
  }
  const apply = document.paths['/v1/me/withdrawals'].post.requestBody.content['application/json'].schema;
  assert.equal(apply.properties.method_id.format, 'uuid');
  for (const wallet of ['withdrawals','balance-withdrawals']) {
    const input=document.paths['/v1/me/'+wallet].post.requestBody.content['application/json'].schema;
    assert.equal(input.properties.policy_id.format,'uuid');
    assert.ok(input.required.includes('policy_id'));
  }
  assert.equal(apply.required.includes('recipient'), true);
  assert.equal(document.paths['/v1/me/withdrawals/quotes'], undefined);
  assert.equal(document.paths['/v1/me/withdrawals/quotes/{id}/confirm'], undefined);
  const source = document.components.schemas.Operator_payment_quotes_configure;
  assert.deepEqual(source.properties.source.enum, ['frankfurter']);
  assert.equal(source.properties.enabled.type, 'boolean');
  assert.equal(source.properties.rate, undefined);
});

test('generator check is reproducible and does not write reviewed or generated artifacts', () => {
  const files = ['tokenhub.json', 'operator-operations.json'];
  const before = files.map(file => fs.readFileSync(path.join(__dirname, file), 'utf8'));
  const output = execFileSync(process.execPath, [path.join(root, 'scripts/refactor-openapi.cjs'), '--check'], { cwd: root, encoding: 'utf8' });
  assert.match(output, /Verified .* paths, .* schemas and all references/);
  assert.deepEqual(files.map(file => fs.readFileSync(path.join(__dirname, file), 'utf8')), before);
});

test('automatic login and managed staff onboarding do not require an upfront identity or expose passwords', () => {
  assert.deepEqual(document.components.schemas.LoginInput.required, ['email', 'password']);
  const login = document.paths['/v1/auth/login'].post.responses['200'].content['application/json'].schema;
  assert.equal(login.$ref, '#/components/schemas/LoginResult');
  const staff = body('staff');
  assert.equal(staff.properties.initial_password.writeOnly, true);
  assert.equal(document.components.schemas.CommandResult.properties.initial_password, undefined);
  assert.ok(document.paths['/v1/auth/staff-password'].post);
});

test('contracts are private multipart uploads and renewal consent can identify the reviewed quote', () => {
  assert.ok(operation('contracts').requestBody.content['multipart/form-data']);
  assert.ok(operation('contracts/{id}/content', 'get').security.length);
  const renewal = document.paths['/v1/me/plans/{id}/renewal'].patch;
  assert.equal(renewal.requestBody.content['application/json'].schema.properties.quote_id.format, 'uuid');
  assert.ok(document.components.schemas.Quote.properties.terms_summary);
});

test('package publication accepts a price and displays purchased ATG as a derived field', () => {
  const input = body('plans');
  assert.ok(input.required.includes('price_money'));
  assert.ok(input.properties.gift_atg);
  assert.equal(input.properties.paid_atg, undefined);
  const field = metadata.find(item => item.resource === 'plans').fields.find(item => item.name === 'paid_atg');
  assert.equal(field.kind, 'read_only');
  assert.equal(field.derived_from, 'price_money');
  const fieldSchema = document.components.schemas.Field;
  assert.ok(fieldSchema.properties.kind.enum.includes('read_only'));
  assert.equal(fieldSchema.properties.derived_from.type, 'string');
});

test('procurement uses progressive bonus bands and one whole external payment per order', () => {
  const schemas = document.components.schemas;
  const quote = schemas.Operator_procurement_quote;
  assert.equal(quote.properties.price_money, undefined);
  assert.equal(quote.properties.paid_atg, undefined);
  assert.equal(quote.properties.gift_tiers.type, 'array');
  assert.equal(quote.properties.gift_tiers.items.properties.gift_percent.$ref, '#/components/schemas/LedgerDecimal');
  assert.ok(schemas.Operator_procurement_purchase.required.includes('amount_money'));
  assert.deepEqual(Object.keys(schemas.Operator_procurement_fund.properties), ['receipt_id']);
  assert.deepEqual(Object.keys(schemas.Operator_procurement_offline_purchase.properties), ['receipt_id','amount_money','external_method_id','fee_rule_id']);
  assert.ok(schemas.Operator_procurement_authorization.required.includes('amount_money'));
});

test('finance commands derive same-settlement-currency values and retain independent original fees',()=>{
 const schemas=document.components.schemas,receipt=schemas.Operator_payments_receipt;
 for(const key of ['provider','net_money','observed_at'])assert.equal(receipt.properties[key],undefined);
 assert.ok(receipt.properties.order_id);
 assert.equal(receipt.required.includes('original_amount'),false);
 assert.equal(receipt.required.includes('valuation_evidence'),false);
 assert.equal(receipt.properties.valuation_evidence,undefined);
 assert.equal(receipt.properties.original_amount['x-required-when-currency-differs-from-settlement'],true);
 assert.equal(receipt.properties.original_fee_amount,undefined);
 assert.equal(receipt.required.includes('original_fee_amount'),false);
 assert.equal(receipt.required.includes('fee_money'),false);
 assert.ok(receipt.anyOf.some(rule=>rule.required.includes('settlement_amount')));
 const refund=schemas.Operator_refunds_verify_manual;
 assert.equal(refund.required.includes('actual_money'),false);
 assert.equal(refund.required.includes('fee_money'),true);
 assert.equal(refund.properties.fee_status,undefined);
 assert.ok(schemas.Operator_refunds_execute_api);
 assert.equal(schemas.Operator_refunds_execute_api.properties.money.properties.amount['x-required-when-visible'],true);
 assert.ok(schemas.Operator_refunds_query_api);
 assert.ok(schemas.Operator_requests_correct_charge.required.includes('amount_atg'));
 assert.equal(schemas.Operator_refunds_begin_manual,undefined);
 assert.ok(schemas.Operator_refunds_confirm_fee);
 assert.equal(refund.properties.actual_money,undefined);
 assert.equal(schemas.Operator_refunds_close_execution,undefined);
 assert.equal(schemas.Operator_refunds_verify_manual_failure,undefined);
 const withdrawal=schemas.Operator_withdrawals_verify_paid;
 assert.equal(withdrawal.required.includes('original_amount'),false);
 assert.equal(withdrawal.required.includes('valuation_evidence'),false);
});

test('finance exposes one account workspace and allocates full order amounts server-side',()=>{
 assert.equal(document.paths['/v1/operators/{operatorId}/assets'],undefined);
 assert.equal(document.paths['/v1/operators/{operatorId}/evidence']?.get,undefined);
 assert.ok(document.paths['/v1/operators/{operatorId}/evidence']?.post);
 assert.equal(document.paths['/v1/operators/{operatorId}/payments/{id}/accounting'],undefined);
 const allocate=document.components.schemas.Operator_payments_allocate;
 assert.equal(allocate.properties.amount_money,undefined);
 const context=document.paths['/v1/operators/{operatorId}/order-context/{id}/allocate'].post.requestBody.content['application/json'].schema;
 assert.equal(context.properties.amount_money,undefined);
});

test('collection references include supplier sales without widening retail refund or delivery authority',()=>{
 for(const action of ['receipt','allocate']){
  const entry=metadata.find(op=>op.resource==='payments'&&op.name===action);
  assert.ok(entry.fields.find(field=>field.name==='order_id').lookup_url.endsWith('/orders?purpose=collection'));
 }
 const refund=metadata.find(op=>op.resource==='refunds'&&op.fields.some(field=>field.name==='order_id'));
 assert.ok(refund.fields.find(field=>field.name==='order_id').lookup_url.endsWith('/orders'));
 assert.equal(document.paths['/v1/operators/{operatorId}/orders/{id}/fulfill_supply'].post['x-required-permission'],'payments.manage');
 assert.equal(document.paths['/v1/operators/{operatorId}/orders/{id}/fulfill'].post['x-required-permission'],'sales.manage');
});

test('offline cash registration does not require bank details or external transaction numbers',()=>{
 const schemas=document.components.schemas;
 const receipt=schemas.Operator_payments_receipt;
 for(const field of ['provider_receipt_id','recipient_reference','payer_reference','verification_evidence']) assert.equal(receipt.required.includes(field),false);
 for(const field of ['currency','paid_at']) assert.ok(receipt.required.includes(field));
 assert.ok(receipt.anyOf.some(rule=>rule.required.includes('settlement_amount')));
 assert.equal(schemas.Operator_withdrawals_verify_paid.required.includes('payment_reference'),false);
 assert.equal(schemas.Operator_refunds_verify_manual.required.includes('reference'),false);
 assert.equal(schemas.Operator_exits_verify_manual,undefined);
 assert.equal(schemas.TakeoverSettlement,undefined);
});

test('operator and end-user APIs keep their distinct credentials, selectors and idempotency rules', () => {
  const rpc = document.paths['/partner/v1'].post;
  assert.deepEqual(rpc.security, [{PartnerKey: []}]);
  assert.deepEqual(rpc.servers, [{url: '/api'}]);
  const methods = Object.fromEntries(rpc.requestBody.content['application/json'].schema.oneOf
    .map(({properties}) => [properties.method.const, properties.params]));
  assert.equal(Object.keys(methods).length, 16);
  const customer = methods['customer.create'];
  assert.equal(customer.properties.email.format, 'email');
  assert.deepEqual(customer.required, ['external_user_id']);
  assert.deepEqual(methods['customer.batchCreate'].properties.items.items, customer);
  for (const method of ['wallet.credit', 'wallet.debit']) {
    assert.deepEqual(methods[method].required, ['transaction_id', 'amount_atg']);
    assert.equal(methods[method].additionalProperties, false);
  }
  for (const path of ['/v1/models', '/v1/balance', '/v1/usage']) {
    assert.deepEqual(document.paths[path].get.security, [{ModelKey: []}]);
  }
  assert.deepEqual(document.paths['/v1/usage'].get.parameters.map(p => p.name), ['from','to','limit','cursor']);
  const quote = document.components.schemas.QuoteInput;
  assert.ok(quote.properties.amount_money);
  assert.deepEqual(quote.required, ['plan_id']);
});

test('supplier connections protect credentials and document billable model verification', () => {
  const connection = operation('supplier-connections');
  const credentials = resolve(connection.requestBody.content['application/json'].schema);
  assert.equal(credentials.properties.api_key.writeOnly, true);
  assert.equal(document.components.schemas.SupplierConnection.properties.api_key, undefined);
  const inventory = operation('supplier-connections/{connectionId}/models', 'get');
  assert.equal(inventory.responses['200'].content['application/json'].schema.$ref, '#/components/schemas/SupplierConnectionInventory');
  const verify = 'supplier-connections/{connectionId}/verify';
  const probe = body(verify);
  assert.equal(probe.properties.allow_media.type, 'boolean');
  assert.deepEqual(probe.required, ['model_id','operation']);
  const discover = operation('supplier-connections/{connectionId}/discover');
  for (const command of [connection, discover, operation(verify)]) {
    assert.deepEqual(command.security, [{ BrowserSession: [] }]);
    assert.ok(command.parameters.some(param => param.$ref === '#/components/parameters/CSRF'));
    assert.ok(command.parameters.some(param => param.$ref === '#/components/parameters/IdempotencyKey'));
  }
});

test('supplier API key deletion binds a scoped preview to a confirmed command', () => {
  const path = 'supplier-connections/{connectionId}';
  const preview = operation(`${path}/delete-preview`, 'get');
  const deletion = operation(`${path}/delete`);
  for (const endpoint of [preview, deletion]) {
    assert.equal(endpoint['x-platform-only'], true);
    assert.equal(endpoint['x-required-permission'], 'catalog.manage');
    assert.deepEqual(endpoint.security, [{ BrowserSession: [] }]);
  }
  assert.ok(deletion.parameters.some(parameter => parameter.$ref === '#/components/parameters/CSRF'));
  assert.ok(deletion.parameters.some(parameter => parameter.$ref === '#/components/parameters/IdempotencyKey'));
  assert.deepEqual(body(`${path}/delete`).required, ['confirmation_token']);
  const impact = resolve(preview.responses['200'].content['application/json'].schema);
  assert.ok(impact.required.includes('confirmation_token'));
  assert.ok(impact.required.includes('pending_request_count'));
  assert.ok(impact.required.includes('public_models'));
  assert.equal(impact.properties.api_key, undefined);
});

test('supplier setup and public draft creation are separate catalog operations', () => {
  const supplier = body('supplier-model-batches');
  assert.equal(supplier.properties.api_key.writeOnly, true);
  assert.equal(supplier.properties.models.maxItems, 200);
  assert.ok(supplier.properties.models.items.required.includes('operations'));
  assert.deepEqual(body('public-model-batches').required, ['model_ids']);
  for (const route of ['supplier-model-batches','public-model-batches']) {
    const endpoint=operation(route);
    assert.equal(endpoint['x-required-permission'],'catalog.manage');
    assert.equal(endpoint['x-platform-only'],true);
    assert.ok(endpoint.parameters.some(p=>p.$ref==='#/components/parameters/IdempotencyKey'));
  }
  const directory=operation('supplier-model-directory','get');
  assert.ok(directory.parameters.some(p=>p.name==='provider' && p.explode));
  assert.ok(document.components.schemas.SupplierModelDirectoryItem.properties.pricing);
});

test('pool copies use the technical catalog permission and return the new pool', () => {
  const path='model-pools/{poolId}/copy';
  const endpoint=operation(path);
  assert.equal(endpoint['x-platform-only'],true);
  assert.equal(endpoint['x-required-permission'],'catalog.manage');
  assert.deepEqual(endpoint.security,[{BrowserSession:[]}]);
  assert.ok(endpoint.parameters.some(p=>p.$ref==='#/components/parameters/CSRF'));
  assert.ok(endpoint.parameters.some(p=>p.$ref==='#/components/parameters/IdempotencyKey'));
  assert.ok(endpoint.parameters.some(p=>p.name==='poolId' && p.in==='path' && p.required && p.schema.format==='uuid'));
  const input=body(path);
  assert.deepEqual(input.required,['name']);
  assert.deepEqual(Object.keys(input.properties),['name','description']);
  assert.equal(endpoint.responses['200'].content['application/json'].schema.$ref,'#/components/schemas/ModelPool');
});
