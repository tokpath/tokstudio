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

test('Casdoor staff linking keeps the legacy password write-only and resolves the identity on the server', () => {
  const { get, post } = document.paths['/v1/auth/casdoor/staff-link'];
  const pending = resolve(get.responses['200'].content['application/json'].schema);
  const input = resolve(post.requestBody.content['application/json'].schema);
  assert.deepEqual(Object.keys(pending.properties).sort(), ['account', 'link_id']);
  assert.deepEqual(input.required.slice().sort(), ['email', 'link_id', 'password']);
  assert.equal(input.additionalProperties, false);
  assert.equal(input.properties.password.writeOnly, true);
  assert.equal(input.properties.link_id.pattern, pending.properties.link_id.pattern);
  assert.equal(post.responses['200'].content['application/json'].schema.$ref, '#/components/schemas/Session');
});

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
  assert.equal(document.paths['/v1/auth/language'], undefined);
  assert.equal(document.paths['/v1/me/notifications/preferences'], undefined);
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

test('platform audit combines call status and charge fallback, while supplier costs stay period totals',()=>{
 const params = operation('requests','get').parameters;
 assert.deepEqual(params.find(p=>p.name==='view').schema.enum,['requests']);
 const statuses=params.find(p=>p.name==='status').schema.enum;
 for (const status of ['metering_exception','usage_unavailable','estimated_usage']) assert.ok(statuses.includes(status));
 assert.equal(operation('requests/{id}/correct_charge')['x-required-permission'],'payments.manage');
 const statements=operation('supplier-costs','get');
 assert.equal(statements['x-required-permission'],'platform.manage');
 for (const query of ['record','cursor','supplier','currency','from','to','basis']) assert.ok(statements.parameters.find(p=>p.name===query));
 for(const schema of body('supplier-costs').oneOf.map(resolve)){
   for(const field of ['provider_id','starts_at','ends_at','currency','amount'])assert.ok(schema.required.includes(field));
   for(const field of ['account_coverage','subscription_kind','supplier_model_id'])assert.ok(!(field in schema.properties));
 }
});

test('reports export only content and dates and download a private CSV', () => {
  const input = body('exports');
  assert.deepEqual(Object.keys(input.properties).sort(), ['from','kind','to']);
  assert.deepEqual(input.properties.kind.enum, ['financial','orders','payments','requests','procurement','ledger']);
  assert.ok(document.paths['/v1/operators/{operatorId}/exports/{id}/download'].get.responses['200'].content['text/csv']);
  const report = document.components.schemas.FinancialReport;
  for(const field of ['self','operators']) assert.ok(report.required.includes(field));
  for(const field of ['stock','held','sold_atg','supplied_atg','gift_atg','external_atg','charged_atg','money']) assert.ok(report.properties.self.properties[field]);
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
  assert.equal(operation('atg/supplies')['x-required-permission'], 'payments.manage');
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

test('the platform publishes one shared price and a multi-capability billing profile at one effective time', () => {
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
  assert.equal(publication.properties.prices.maxItems, 1);
  assert.equal(document.components.schemas.PriceScope.properties.kind.const,'retail');
  assert.equal(document.components.schemas.PriceScope.properties.buyer_id,undefined);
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
  assert.ok(!query.some(p=>p.name==='buyer_id'));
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
  assert.deepEqual(customerContext.parameters.filter(p => p.in === 'query').map(p => p.name), ['section', 'cursor', 'q', 'status', 'unit', 'from', 'to']);
  assert.ok(document.components.schemas.OperatorContext.properties.sections.items.properties.filters);
  assert.ok(operation('atg/orders','get').parameters.find(p=>p.name==='order_id'));
  assert.equal(document.paths['/v1/operators/{operatorId}/order-context/{id}/allocate'],undefined);
});

test('ledger inputs retain 18-place precision while price inputs and output reading retain 24 places', () => {
  const ledger = new RegExp(document.components.schemas.LedgerDecimal.pattern);
  const price = new RegExp(document.components.schemas.Decimal.pattern);
  assert.ok(ledger.test('0.123456789012345678'));
  assert.equal(ledger.test('0.1234567890123456789'), false);
  assert.ok(price.test('0.123456789012345678901234'));
  assert.equal(document.components.schemas.PriceRule.properties.multiplier.$ref, '#/components/schemas/Decimal');
  assert.equal(body('atg/supplies').properties.quantity.$ref, '#/components/schemas/LedgerDecimal');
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

test('payment amounts are locked separately from sale quantities, grants and withdrawals',()=>{
 const schemas=document.components.schemas;
 const customer=(name,method='post')=>document.paths['/v1/me/atg/'+name][method];
 const input=name=>customer(name).requestBody.content['application/json'].schema;
 assert.equal(schemas.ATGTerms.properties.atg_per_usd.const,100);
 assert.deepEqual(input('quote').oneOf,[{required:['quantity']},{required:['amount']}]);
 assert.equal(input('quote').properties.campaign_id.type,'string');
 assert.deepEqual(input('orders').required,['token']);
 assert.ok(schemas.ATGPreview.required.includes('rate_date'));
 assert.ok(schemas.ATGPreview.required.includes('paid_atg'));
 assert.ok(schemas.ATGOrder.required.includes('expires_at'));
 assert.ok(customer('orders/{id}/close'));
 assert.deepEqual(body('atg/receive').required,['order_id','reference','currency','amount','paid_at']);
 assert.ok(input('quote').properties.method_id);
 assert.equal(body('atg/settings').properties.methods.type,'array');
 assert.equal(body('atg/settings').properties.instructions,undefined);
 assert.deepEqual(body('atg/supplement').required,['id','reason']);
 assert.equal(operation('atg/supplement')['x-required-permission'],'payments.manage');
 assert.deepEqual(operation('atg/supplies').requestBody.content['multipart/form-data'].schema.required,['data','file']);
 assert.equal(operation('atg/supplies/{id}/proof','get')['x-required-permission'],'payments.manage');
 assert.deepEqual(body('atg/supplies').required,['buyer_id','currency','amount','quantity','reference']);
 assert.deepEqual(body('atg/reverse').required,['id','reason']);
 assert.deepEqual(body('atg/gifts').properties.kind.enum,['gift','compensation']);
 assert.equal(body('atg/gifts').properties.expires_at,undefined);
 assert.equal(input('payouts').oneOf[1].properties.destination.writeOnly,true);
 assert.equal(schemas.ATGPayout.properties.destination,undefined);
 assert.equal(operation('atg/payouts/{id}/destination','get')['x-required-permission'],'withdrawals.manage');
 assert.equal(schemas.Credits.properties.money_balance,undefined);
 assert.ok(schemas.Credits.properties.commission_atg);
});

test('KOL eligibility, campaigns and commissions refer to a paid purchase',()=>{
 const policy=body('atg/policy').properties;
 assert.match(policy.threshold_atg.description,/Zero disables/);
 assert.ok(policy.direct_rate&&policy.indirect_rate);
 const campaign=document.paths['/v1/me/atg/campaigns'].post.requestBody.content['application/json'].schema;
 for(const k of ['starts_at','ends_at','name','concession'])assert.ok(campaign.required.includes(k));
 assert.ok(campaign.properties.per_customer);
 assert.equal(campaign.properties.package_id,undefined);
 const commission=document.components.schemas.ATGCommission;
 assert.ok(commission.required.includes('order_id')&&commission.required.includes('basis'));
});

test('display groups do not change key identity and wire selection is automatic',()=>{
 const schemas=document.components.schemas;
 const pool=body('model-pools').properties;
 assert.equal(pool.group_name.maxLength,80);
 assert.deepEqual(pool.forwarding.enum,['auto','direct','standard']);
 assert.equal(pool.forwarding.deprecated,true);
 assert.deepEqual(schemas.PublicModelInput.properties.forwarding.enum,['auto','inherit','direct','standard']);
 assert.equal(schemas.PublicModelInput.properties.forwarding.deprecated,true);
 assert.equal(schemas.PriceRule.properties.workday_windows.maxItems,8);
 assert.ok(schemas.SupplierModelWrite.properties.supplier_model.properties.native_protocols.uniqueItems);
 assert.deepEqual(schemas.RouteConfiguration.properties.route.properties.strategy.enum,['priority','lowest_latency']);
 assert.equal(schemas.SupplierModelWrite.properties.supplier_model.properties.pricing_reference,undefined);
 assert.ok(document.paths['/v1/public/model-comparison'].get.parameters.some(p=>p.name==='model'&&p.required));
 const actions=resolve(body('pricing')).oneOf;
 for(const name of ['pool_pricing','inherit_pool_pricing']){
   const targets=actions.find(a=>a.properties.action.const===name).properties.targets;
   assert.equal(targets.maxItems,1); assert.equal(targets.items.properties.buyer_id,undefined);
 }
});

test('retired checkout, subscription accounts, wallet and refund operations are absent',()=>{
 const retired=/\/(?:plans|monetary|refunds|payment-methods|payment-quotes|balance-withdrawals|subscription-pools|subscription-oauth|coverage|webhooks)(?:\/|$)/;
 for (const url of Object.keys(document.paths))assert.doesNotMatch(url,retired);
 assert.equal(document.paths['/v1/me/orders'],undefined);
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

test('active operator actions match model controls, private receipts and in-app notices',()=>{
  const availability = operation('catalog/{id}/availability');
  assert.equal(availability['x-required-permission'], 'catalog.manage');
  assert.equal(availability['x-platform-only'],true);
  assert.deepEqual(body('catalog/{id}/availability').required, ['enabled','expected_version']);
  assert.equal(body('model-pools').properties.rename_group.default, false);
  const evidence = operation('evidence/{id}/content','get');
  assert.equal(evidence['x-required-permission'],'payments.manage');
  assert.deepEqual(evidence.security,[{BrowserSession:[]}]);
  for (const type of ['application/pdf','image/png','image/jpeg']) {
    assert.equal(evidence.responses['200'].content[type].schema.contentEncoding,'binary');
  }
  assert.ok(operation('evidence').requestBody.content['multipart/form-data']);
  assert.equal(operation('evidence','get'),undefined);
  for (const path of ['assets','notifications/{id}/retry']) {
    assert.equal(document.paths['/v1/operators/{operatorId}/'+path],undefined);
  }
  assert.ok(operation('notifications/{id}/read'));
  assert.ok(operation('notifications/read-all'));
});

test('contracts remain private multipart uploads',()=>{
  assert.ok(operation('contracts').requestBody.content['multipart/form-data']);
  assert.ok(operation('contracts/{id}/content', 'get').security.length);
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

test('scoped history, original-currency filters and billing status are documented',()=>{
 const param=(op,name)=>op.parameters.find(p=>p.name===name).schema;
 const staff=operation('atg/history','get'), own=document.paths['/v1/me/atg/history'].get;
 for(const op of [staff,own]){
   assert.equal(param(op,'record').format,'uuid');
   assert.ok(param(op,'view').enum.includes('commissions'));
 }
 assert.ok(param(staff,'view').enum.includes('receipts'));
 assert.equal(param(own,'view').enum.includes('receipts'),false);
 for(const filter of ['subject_id','model_id','pool_id','currency','provider','offset'])assert.ok(param(operation('reports/financial','get'),filter));
 const usage=document.paths['/v1/me/requests'].get;
 for(const name of ['from','until','model','key_id','status','charge','overview'])assert.ok(param(usage,name));
 assert.ok(usage.responses['200'].content['application/json'].schema.properties.totals);
 for(const filter of ['payment_status','delivery_status'])assert.ok(param(operation('atg/orders','get'),filter));
});

test('integration guides exercise every management method and explain the same settlement fields', () => {
  function examples(name) {
    const guide = fs.readFileSync(path.join(root, 'docs/product-spec', 'TokenHub'+name+'API接入手册-v1.md'), 'utf8');
    return [...guide.matchAll(/```json\n([\s\S]*?)\n```/g)].map(match => JSON.parse(match[1]));
  }
  const partner = examples('经营方管理'), user = examples('用户');
  const rpc = document.paths['/partner/v1'].post;
  const methods = rpc.requestBody.content['application/json'].schema.oneOf.map(v => v.properties.method.const);
  assert.deepEqual(partner.filter(v => v.method).map(v => v.method).sort(), methods.slice().sort());
  const usage = partner[partner.findIndex(v => v.method === 'usage.list')+1].result.items[0];
  const own = user.find(v => v.items?.[0]?.model_request_id).items[0];
  const responses = rpc.responses['200'].content['application/json'].schema.properties.result.anyOf;
  const operatorItem = responses[methods.indexOf('usage.list')].properties.items.items;
  for (const field of ['charged_atg','corrected_charged_atg','net_charged_atg']) {
    assert.ok(Object.hasOwn(usage,field) && Object.hasOwn(own,field));
    assert.deepEqual(operatorItem.properties[field], document.components.schemas.OpenKeyUsage.properties[field]);
  }
});

test('Gemini native image inputs match the synchronous catalog and remain distinct from text SSE', () => {
  const body = method => document.paths['/v1beta/models/{model}:'+method].post.requestBody.content['application/json'].schema.properties;
  const sync = body('generateContent');
  assert.ok(sync.contents.items.properties.parts.items.properties.inlineData.properties.data);
  assert.ok(sync.generationConfig.properties.responseModalities.items.enum.includes('IMAGE'));
  assert.deepEqual(body('streamGenerateContent').generationConfig.properties.responseModalities.items.enum, ['TEXT']);
});

test('every operations credential grant maps to one real method and its runtime schema', () => {
  const post = document.paths['/admin/v1'].post;
  const content = post.requestBody.content;
  assert.deepEqual(post.security, [{ OperationKey: [] }]);
  assert.deepEqual(post.servers, [{ url: '/api' }]);
  assert.deepEqual(post.parameters.map(p => [p.name, p.required]), [['Idempotency-Key', false]]);
  const json = content['application/json'].schema.oneOf.map(resolve);
  const multi = content['multipart/form-data'].schema.properties.request.oneOf.map(resolve);
  const operations = new Map([...json, ...multi].map(entry => [entry.title, entry]));
  assert.equal(operations.size, 167);
  assert.equal(json.length + multi.length, operations.size + 1);
  assert.ok(multi.some(m => m.title === 'supply.register'));
  const grantable = document.components.schemas.OperationCredential.properties.methods.items.enum;
  const spec = path.join(root, 'backend/internal/portal/adminspec');
  const methods = fs.readdirSync(spec).filter(f => f.endsWith('.json')).flatMap(f => JSON.parse(fs.readFileSync(path.join(spec, f), 'utf8')));
  assert.deepEqual([...operations.keys()].sort(), [...grantable].sort());
  assert.deepEqual([...operations.keys()].sort(), methods.map(m => m.method).sort());
  for (const m of methods) {
    const op = operations.get(m.method);
    assert.equal(m.method.startsWith('adminKey.'), false);
    assert.deepEqual(op.properties.params, m.input);
    assert.equal(op.properties.params.additionalProperties, false);
    assert.equal('operator_id' in m.input.properties, false);
    assert.equal(op.properties.method.const, m.method);
    assert.equal('dry_run' in m.input.properties, m.mode === 'preview');
    assert.deepEqual(op.examples, [m.example]);
    assert.equal(op['x-scope'], m.scope);
    assert.equal(op['x-permission'], m.permission);
    assert.ok(m.errors.includes('invalid_params') && m.errors.includes('forbidden'));
    assert.deepEqual(op['x-errors'], m.errors);
    if (JSON.stringify(m.input).includes('"expected_version"')) assert.ok(m.version_source);
    assert.equal(op['x-version-source'], m.version_source);
    if (m.mode !== 'download') assert.deepEqual(resolve(op['x-result']), {title: m.method, ...m.output});
  }
  // The distributable operator Skill must refer to actual grantable methods.
  const skill = path.join(root, 'skills/tokpath-operations');
  const instructions = ['SKILL.md','references/operations.md','references/translations.md']
    .map(file => fs.readFileSync(path.join(skill, file), 'utf8')).join('\n');
  for (const [,name] of instructions.matchAll(/`([A-Za-z]+\.[A-Za-z]+)`/g)) {
    if (!['operator.id','error.code','plan.digest'].includes(name)) assert.ok(operations.has(name), name);
  }
  const sample = JSON.parse(instructions.match(/```json\n([\s\S]*?)\n```/)[1]);
  assert.equal(sample.method, 'pool.batchUpdateContent');
  const params = operations.get(sample.method).properties.params.properties;
  for (const field of Object.keys(sample.params)) assert.ok(Object.hasOwn(params, field), field);
  for (const field of Object.keys(sample.params.items[0])) assert.ok(Object.hasOwn(params.items.items.properties, field), field);
  for(const method of ['pool.updateContent','pool.batchUpdateContent','report.supplierQuality']) {
    assert.equal(operations.get(method)['x-scope'], 'platform');
    assert.equal(operations.get(method)['x-permission'], 'catalog.manage');
  }
  const inputs = method => operations.get(method).properties.params.properties;
  assert.ok(inputs('pool.updateContent').names);
  assert.ok(!inputs('pool.updateDescriptions').names);
  assert.ok(!inputs('sales.save').methods.items.properties.api_secret);
  const order = resolve(operations.get('order.get')['x-result']).properties.order.properties;
  assert.ok(order.payer_fee && order.kvoucher.properties.gross);
  assert.deepEqual(operations.get('supplier.verify')['x-paid'], true);
  assert.ok(post.responses['200'].content['text/csv']);
  assert.ok(post.responses['200'].content['application/pdf']);
});

test('manual credentials, sensitive handover, pool text and export preview stay on browser routes', () => {
  for (const route of ['operation-keys', 'operator-activity/{id}/delivery', 'exports/preview', 'model-group-content']) {
    const post = operation(route);
    assert.deepEqual(post.security, [{ BrowserSession: [] }]);
    assert.ok(post.parameters.some(p => p.$ref?.endsWith('/CSRF')));
    assert.equal(post.parameters.some(p => p.$ref?.endsWith('/IdempotencyKey')), route !== 'exports/preview');
  }
  for (const route of ['operation-keys', 'operation-keys/{id}', 'operator-activity']) {
    assert.deepEqual(operation(route, 'get').security, [{ BrowserSession: [] }]);
  }
  assert.deepEqual(body('operation-keys').oneOf.flatMap(t => t.properties.action.enum || [t.properties.action.const]),
    ['create', 'edit', 'rotate', 'enable', 'disable', 'revoke']);
  assert.equal('token_hash' in document.components.schemas.OperationCredential.properties, false);
});

test('KVoucher secrets are write-only, checkout is session-bound and the signed webhook is independent',()=>{
  const setup=operation('atg/kvoucher');
  assert.equal(setup['x-required-permission'],'payments.manage');
  assert.deepEqual(setup.security,[{BrowserSession:[]}]);
  for(const key of ['api_key','api_secret']){
    assert.equal(body('atg/kvoucher').properties[key].writeOnly,true);
    assert.equal(document.components.schemas.ATGSettings.properties[key],undefined);
  }
  const checkout=document.paths['/v1/me/atg/orders/{id}/gkash'].post;
  assert.deepEqual(checkout.security,[{BrowserSession:[]}]);
  assert.deepEqual(checkout.requestBody.content['application/json'].schema.required,['generation']);
  const hook=document.paths['/v1/payments/kvoucher/notify/{operatorId}'].post;
  assert.deepEqual(hook.security,[{KVoucherSignature:[]}]);
  assert.equal(document.components.securitySchemes.KVoucherSignature.name,'X-KVoucher-Signature');
  assert.deepEqual(hook.parameters.map(p=>p.name),['operatorId']);
  assert.ok(hook.responses['204']);
  assert.equal(hook.responses['200'],undefined);
});
