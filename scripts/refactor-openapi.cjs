#!/usr/bin/env node
// Build the public contract from the same Zod output schemas used by the browser.
// No server, database, secret, or generated customer data is required.
const fs=require('node:fs'),path=require('node:path'),vm=require('node:vm'),{createRequire}=require('node:module');
const root=path.resolve(__dirname,'..'),req=createRequire(path.join(root,'web/package.json')),ts=req('typescript');
const stringFormats = new Map([['email', 'email'], ['uuid', 'uuid'], ['datetime', 'date-time'], ['url', 'uri']]);
function schema(zodSchema, depth = 0) {
  // Keep recursive JSON values inline at the same depth as the reviewed contract.
  if (depth > 18) return {};
  const definition = zodSchema.def;
  const child = item => schema(item, depth + 1);
  switch (definition.type) {
    case 'string': {
      const result = { type: 'string' };
      const checks = [definition, ...(definition.checks ?? []).map(check => check._zod.def)];
      for (const check of checks) {
        if (check.format === 'regex') result.pattern = check.pattern.source;
        if (check.check === 'min_length') result.minLength = check.minimum;
        if (check.check === 'max_length') result.maxLength = check.maximum;
        const format = stringFormats.get(check.format);
        if (format) result.format = format;
      }
      return result;
    }
    case 'number':
      return { type: zodSchema.format?.includes('int') ? 'integer' : 'number' };
    case 'boolean':
    case 'null':
      return { type: definition.type };
    case 'literal': {
      if (definition.values.length !== 1) throw new Error('Expected a single OpenAPI literal value');
      const [value] = definition.values;
      return { const: value, type: typeof value };
    }
    case 'enum':
      return { type: 'string', enum: zodSchema.options };
    case 'array':
      return { type: 'array', items: child(definition.element) };
    case 'object': {
      const fields = Object.entries(definition.shape);
      const properties = Object.fromEntries(fields.map(([key, field]) => [key, child(field)]));
      const required = fields.filter(([, field]) => !field.safeParse(undefined).success).map(([key]) => key);
      return { type: 'object', properties, ...(required.length ? { required } : {}), additionalProperties: definition.catchall?.def.type !== 'never' };
    }
    case 'optional':
    case 'default':
    case 'prefault':
      return child(definition.innerType);
    case 'nullable':
      return { anyOf: [child(definition.innerType), { type: 'null' }] };
    case 'union': {
      const options = definition.options.map(child);
      if (definition.discriminator) return { oneOf: options, discriminator: { propertyName: definition.discriminator } };
      return { anyOf: options };
    }
    case 'record':
      return { type: 'object', additionalProperties: child(definition.valueType) };
    case 'lazy':
      return child(definition.getter());
    default:
      throw new Error(`Unsupported Zod schema type for OpenAPI: ${definition.type}`);
  }
}
function browserResponseSchemas(filename) {
  const source = fs.readFileSync(path.join(root, 'web/lib', filename), 'utf8');
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  });
  const module = { exports: {} };
  vm.runInNewContext(outputText, { module, exports: module.exports, require: req });
  return Object.fromEntries(Object.entries(module.exports)
    .filter(([name]) => name.endsWith('Schema') || name === 'Decimal' || name === 'SignedDecimal')
    .map(([name, contract]) => [name.replace(/Schema$/, ''), schema(contract)]));
}
const schemas = browserResponseSchemas('contracts.ts');
const requestCharge = schemas.Request.properties.components.items.properties;
requestCharge.price_component.description = 'For a fallback charge, the price component used to bill this measurement.';
requestCharge.price_label.description = 'Display label of the price component used for a fallback charge.';
requestCharge.price_basis.description = 'The rate used when there is no priced cache write lifetime for this measurement.';
schemas.Order.properties.status.description = 'Expired means payment is no longer available. Read reservation_closed to distinguish release of the reservation from the end of checkout.';
schemas.Order.properties.expires_at.description = 'Normal payment ends 20 minutes after original order creation. A specific payment quote may end earlier.';
schemas.Order.properties.hold_expires_at.description = 'Latest time to keep an order with no verified deliverable payment reserved, one hour after original order creation.';
schemas.Order.properties.reservation_closed.description = 'The order was closed and its outstanding reservations were released after the cutoff or an earlier confirmed failure.';
schemas.Order.properties.has_verified_receipt.description = 'A verified receipt or receipt fact exists for this order, including amounts awaiting settlement or matching.';
schemas.Order.properties.can_reconcile_payment.description = 'The customer can check the original online payment during the order reservation window.';
const fixedPlan = schemas.Plan.anyOf.find(option => option.properties.purchase_atg);
fixedPlan.properties.purchase_atg.description = 'Purchased ATG calculated from the published settlement-currency price and the effective global ATG ratio.';
schemas.Quote.properties.purchase_atg.description = 'Purchased ATG from the reviewed package list price. Activity discounts change the order payment amount and preserve this quantity.';
const ref=n=>({$ref:'#/components/schemas/'+n}),str={type:'string'},bool={type:'boolean'},uuid={type:'string',format:'uuid'},integer={type:'integer',minimum:0},decimal=ref('LedgerDecimal'),priceDecimal=ref('Decimal'),obj=(p,r=Object.keys(p))=>({type:'object',properties:p,required:r,additionalProperties:false}),array=s=>({type:'array',items:s}),collection=n=>obj({items:array(ref(n)),next_cursor:{type:['string','null']}},['items']);
schemas.LedgerDecimal={type:'string',pattern:'^(0|[1-9][0-9]{0,19})(\\.[0-9]{1,18})?$',description:'Exact unsigned NUMERIC(38,18) ledger amount; never round incoming values.'};
schemas.SignedLedgerDecimal={type:'string',pattern:'^-?(0|[1-9][0-9]{0,19})(\\.[0-9]{1,18})?$',description:'Exact signed NUMERIC(38,18) ledger quantity.'};
schemas.NewPassword={type:'string',minLength:10,maxLength:30,pattern:'^[!-~]+$',allOf:[{anyOf:[
 {pattern:'(?=.*[0-9])(?=.*[A-Z])'},{pattern:'(?=.*[0-9])(?=.*[a-z])'},{pattern:'(?=.*[0-9])(?=.*[^0-9A-Za-z])'},
 {pattern:'(?=.*[A-Z])(?=.*[a-z])'},{pattern:'(?=.*[A-Z])(?=.*[^0-9A-Za-z])'},{pattern:'(?=.*[a-z])(?=.*[^0-9A-Za-z])'}
]}],writeOnly:true,description:'10–30 visible ASCII characters from at least two categories: digits, uppercase letters, lowercase letters, and symbols.'};
const playgroundFields = {
  key_id: {...uuid,description:'ID of an active regular API key owned by the signed-in customer.'},
  model: str,
  capability: {enum:['chat','responses','embedding','image','image_edit','speech','transcription','video']},
  input: str, voice: str, response_format: str, seconds: str,
  parameters: {type:'object',additionalProperties:{anyOf:[str,{type:'number'},bool]}},
};
const playgroundRequired = ['key_id','model','capability'];
const playgroundInput = obj({
  ...playgroundFields, file:{type:'string',contentEncoding:'base64'}, filename:str,
}, playgroundRequired);
Object.assign(schemas,{LoginInput:obj({kind:{enum:['customer','staff']},email:{type:'string',format:'email'},password:str},['email','password']),RegistrationInput:obj({email:{type:'string',format:'email'},password:ref('NewPassword'),display_name:str,invite_code:{type:'string',pattern:'^([0-9A-Za-z]{6})?$',description:'Six digits/Latin letters; case-insensitive. Empty or omitted means brand-direct registration.'},next:{type:'string',maxLength:2048,description:'Optional browser continuation to /workspace/models, /workspace/plans or /workspace/playground. The verification email contains the code only; the browser retains the continuation independently from registration attribution.'}},['email','password','display_name']),KeyInput:obj({name:str,model_ids:{anyOf:[array(str),{type:'null'}]},budget:obj({limit_atg:{anyOf:[decimal,{type:'null'}]},period:{enum:['lifetime','month','quarter','year']},timezone:str},['limit_atg','period']),rate_limit_rpm:{type:['integer','null'],minimum:1},concurrency_limit:{type:['integer','null'],minimum:1},version:integer},['name','model_ids','budget','rate_limit_rpm','concurrency_limit']),OrderInput:obj({quote_id:uuid,terms_version:str,funding:obj({money_balance:decimal,commission_money:decimal,external_method_id:uuid,fee_rule_id:uuid},['money_balance','commission_money']),auto_renew:bool,allow_commission:bool}),QuoteInput:obj({plan_id:uuid,amount_money:{...decimal,description:'Customer-selected principal for an arbitrary-amount package in the settlement currency.'},operator_activity_id:uuid,kol_activity_id:uuid},['plan_id']),TopUpInput:obj({amount_money:decimal,external_method_id:uuid,fee_rule_id:uuid},["amount_money","external_method_id"]),ReferencePage:obj({items:array(obj({value:str,label:str,defaults:{type:'object',additionalProperties:true}},['value','label'])),next_cursor:str},['items']),InvoiceInput:obj({issuer_id:uuid,lines:array(obj({order_id:uuid})),details:obj({title:str,tax_id:str,email:{type:'string',format:'email'},address:str},['title','tax_id','email'])},['lines','details']),Destination:obj({network:{enum:['bank']},asset:str,address:str},['network','asset','address']),DestinationProposal:obj({destination:ref('Destination'),authorization_reference:str,responsible_execution:bool},['destination','authorization_reference']),PlaygroundInput:playgroundInput,VersionInput:obj({version:integer}),NotificationPreferencesInput:obj({marketing:bool,usage_email:bool})});
const paths={};const commonError={'400':'Invalid input or missing idempotency key','401':'Authentication required','403':'Wrong tenant, permission, origin, CSRF or frozen action','404':'Not found in authenticated scope','409':'Business state, configuration, version, or unknown outcome requires review','410':'Temporary result expired or unavailable','429':'Request budget, rate, or concurrency limit','503':'Dependency or verified route unavailable'};
const json=s=>({'application/json':{schema:typeof s==='string'?ref(s):s}}),query=(name,description)=>({name,in:'query',required:false,description,schema:str});
function add(method,url,summary,response,body,security='browser',extra={}){
 const [pathname,search='']=url.split('?');
 if(!(pathname==='/partner/v1'||pathname.startsWith('/v1/')||pathname.startsWith('/v1beta/models/'))||url.includes('#')||url.split('?').length>2)throw new Error('Invalid API operation URL '+url);
 const writes=!['get','head'].includes(method),parameters=[];
 for(const m of pathname.matchAll(/\{([^}]+)\}/g))parameters.push({name:m[1],in:'path',required:true,schema:str});
 for(const[name,value]of new URLSearchParams(search))parameters.push({name,in:'query',required:false,description:name==='target_operator_id'?'Exact selected operator target. Omission selects the current operator only where its domain authority permits; it never grants membership or access to the target workspace.':'Workflow query parameter.',schema:name.endsWith('_id')?uuid:/^\{[^}]+\}$/.test(value)?str:{type:'string',enum:[value]}});
 if(writes&&security!=='webhook'){parameters.push({$ref:'#/components/parameters/IdempotencyKey'});if(security==='browser')parameters.push({$ref:'#/components/parameters/CSRF'})}
 const operation={operationId:method+'_'+pathname.replace(/[^a-zA-Z0-9]+/g,'_'),summary,tags:[security==='model'?'Model API':pathname.includes('/operators/')?'Operator browser API':pathname.includes('/auth/')?'Authentication':'Customer browser API'],security:security==='public'?[]:security==='model'?[{ModelKey:[]}]:security==='webhook'?[]:[{BrowserSession:[]}],parameters,responses:{'200':{description:'Successful response',content:json(response||'CommandResult')},...Object.fromEntries(Object.entries(commonError).map(([status,description])=>[status,{description,content:json('APIError')}]))},...extra};
 if(body)operation.requestBody={required:true,content:json(body)};paths[pathname]??={};paths[pathname][method]=operation;return operation;
}
// One global monetary foundation, independent of each operator's business switch.
const timestamp={type:'string',format:'date-time'};
schemas.Monetary=obj({currency:{type:'string',pattern:'^[A-Z]{3}$',not:{enum:['XXX','XTS']},description:'Global settlement ISO 4217 currency; XXX and XTS are rejected.'},atg_per_unit:{...decimal,description:'ATG granted for one settlement-currency unit. Strictly positive; not a foreign-exchange rate.'},status:{enum:['unconfigured','scheduled','locked']},effective_at:timestamp,version:{type:'integer',minimum:1},configured_by:str,confirmed_at:timestamp},['currency','atg_per_unit','status','version']);
schemas.MonetaryConfigurationInput=obj({currency:{type:'string',pattern:'^[A-Z]{3}$',not:{enum:['XXX','XTS']},description:'Selected ISO 4217 settlement currency, excluding XXX and XTS.'},atg_per_unit:{allOf:[decimal,{not:{pattern:'^0(?:\\.0+)?$'}}],description:'Strictly positive ATG per one settlement-currency unit.'},effective_at:{...timestamp,description:'Must be strictly later than the database current time. The settings lock permanently when this time arrives.', 'x-after-database-time':true},expected_version:integer,confirmed:{type:'boolean',const:true,description:'Explicit confirmation of the selected currency, ATG ratio, and irreversible lock at the effective time.'}});
schemas.MonetaryCancelInput=obj({expected_version:integer});
add('get','/v1/monetary/settings','Read the global settlement currency, ATG ratio and effective status','Monetary',null,'public',{tags:['Monetary foundation'],description:'Public readiness facts. Before effectiveness, customer transactions and grants remain unavailable. Each operator business switch is separate; stopping business never unlocks effective monetary settings.'});
const monetaryOwner={tags:['Monetary foundation'],'x-required-role':'owner','x-required-role-status':'active','x-authority-scope':'installation.platform_operator_id'};
const configureMonetary=add('post','/v1/monetary/settings','Confirm and schedule the global monetary foundation','CommandResult','MonetaryConfigurationInput','browser',{...monetaryOwner,description:'Requires an active real owner membership on the installed platform operator, verified from the authenticated staff session. Broad permissions, inherited authority or a supplied actor ID are insufficient. confirmed must be true and expected_version must match the current row. effective_at must be in the future according to the database clock. Only unconfigured settings can be scheduled; an existing schedule must first be cancelled. At effectiveness the currency and ATG ratio become permanently immutable, even when every business switch is off. No exchange rate is fetched, stored or inferred.', 'x-permanently-locked-on-effect':true});
configureMonetary.responses['409'].description='Current version mismatch, an existing uncancelled schedule, or permanently locked effective settings.';
const cancelMonetary=add('post','/v1/monetary/cancel','Cancel a scheduled monetary foundation before it takes effect','CommandResult','MonetaryCancelInput','browser',{...monetaryOwner,description:'Requires the same active real platform owner membership and current expected_version. Cancellation succeeds only while a schedule exists and the database time is strictly before effective_at. The currency and ratio become configurable again after cancellation; cancellation after effectiveness is permanently forbidden.', 'x-required-monetary-status':'scheduled'});
cancelMonetary.responses['409'].description='Current version mismatch, no pending schedule, or permanently locked effective settings.';
add('get','/v1/public/context','Resolve brand, actual merchant, inherited theme and business availability','PublicContext',null,'public',{parameters:[query('invite_code','Optional explicit invitation; invalid invitation is not silently discarded.')]});
for (const [resource, type, description] of [
  ['models', 'Model', 'Set to 1 to return up to three models for the home page.'],
  ['plans', 'Plan', 'Set to 1 to return up to three plans currently eligible for a new purchase.'],
]) {
  const operation = add('get', '/v1/public/' + resource, 'Public ' + resource + ' in resolved merchant context', collection(type), null, 'public');
  operation.parameters.push({ ...query('featured', description), schema: { type: 'string', enum: ['1'] } });
}
const publicLogo=add('get','/v1/branding/assets/{id}/content','Read the current brand or channel logo without exposing private object storage',{},null,'public');
publicLogo.parameters.push({name:'operator_id',in:'query',required:false,schema:uuid,description:'The actual channel operator within the resolved brand; omission selects the brand owner.'});
publicLogo.responses['200'].content=Object.fromEntries(['image/png','image/jpeg','image/webp'].map(type=>[type,{schema:{type:'string',contentEncoding:'binary'}}]));
const ownLogo=add('get','/v1/operators/{operatorId}/branding/assets/{id}/content','Read the published logo for an authenticated member of this workspace',{},null,'browser',{description:'Requires an active staff membership in the exact workspace, including read-only staff. Does not grant appearance editing or access to another operator. Supports OEM and channel headers on a shared login hostname.'});ownLogo.responses['200'].content=publicLogo.responses['200'].content;
add('post','/v1/auth/login','Detect the authenticated account; choose a workspace only if both credentials match','LoginResult','LoginInput','public');add('get','/v1/auth/me','Current independent customer or staff permission context','Session',null,'public');add('post','/v1/auth/staff-password','Change staff password and revoke other sessions','CommandResult',obj({current_password:str,new_password:ref('NewPassword')}));add('post','/v1/auth/language','Remember the signed-in recipient’s UI language for system emails, without changing notification consent','CommandResult',obj({operator_id:uuid,language:{enum:['zh','en','ja','ru','hi','ms','th']}},['operator_id','language']));add('post','/v1/auth/logout','Revoke current browser session','CommandResult',obj({}));
schemas.EmailVerificationCode = {type:'string',pattern:'^[0-9A-Z]{8}$',writeOnly:true,description:'Single-use email verification code. Expires 5 minutes after issuance.'};
for (const name of ['RegistrationResult','PasswordResetCodeResult']) {
  schemas[name].properties.expires_at.description = 'Expiration of the issued email code.';
  schemas[name].properties.server_time.description = 'Current server time at this response, including idempotent replays.';
}
const inviteCode = schemas.RegistrationInput.properties.invite_code;
const emailContinue = add('post', '/v1/auth/email/continue', 'Continue with email for this brand', 'EmailContinueResult',
  obj({email: {type:'string',format:'email'}, invite_code:inviteCode}, ['email']), 'public',
  {description:'An existing identity continues with its password. When registration is open, a new email receives a registration code.'});
const registration = add('post','/v1/auth/registrations','Begin registration and enqueue its email verification code','RegistrationResult','RegistrationInput','public');
const registrationResend = add('post','/v1/auth/registrations/resend','Send a replacement code for an expired registration verification','RegistrationResult',obj({registration_id:uuid,invite_code:inviteCode},['registration_id']),'public',{description:'Replace an expired registration code within its resend window. The unified email flow accepts the current invitation code.'});
const tokenInput = {type:'string',writeOnly:true};
const verifyEmail = add('post','/v1/auth/verify','Complete registration with a code or verify an issued email-change link','CommandResult',{oneOf:[
  obj({registration_id:uuid,code:ref('EmailVerificationCode')}),
  obj({registration_id:uuid, code:ref('EmailVerificationCode'), display_name:str, password:ref('NewPassword'),
    operator_id:uuid, invite_code:inviteCode}, ['registration_id','code','display_name','password','operator_id']),
  obj({token:tokenInput}),
]},'public',{description:'After email continuation, submit the code, credentials and confirmed operator. A registration that already supplied its details needs only the ID and code. The token form is for email-change links and any unexpired legacy registration links.'});
add('post','/v1/auth/password-resets','Enqueue a recovery code without disclosing account existence','PasswordResetCodeResult',obj({email:{type:'string',format:'email'}}),'public',{description:'Customer recovery uses the account and mail service of the requested brand. Staff recovery uses the platform brand. Distinct customer and staff accounts at the same email address receive separate codes. Repeated requests return the current verification until expiry.'});
const passwordResend = add('post','/v1/auth/password-resets/resend','Send replacement recovery codes after expiry','PasswordResetCodeResult',obj({id:uuid}),'public',{description:'Available for 24 hours after the code expires. The same response applies to email addresses with and without eligible accounts.'});
const passwordComplete = add('post','/v1/auth/password-resets/complete','Complete a password reset within the issuing brand','CommandResult',{oneOf:[
  obj({id:uuid,code:ref('EmailVerificationCode'),password:ref('NewPassword')}),
  obj({token:tokenInput,password:ref('NewPassword')}),
]},'public',{description:'Use the code for the customer or staff identity in the email. The token form accepts an unexpired legacy recovery link.'});
for (const operation of [emailContinue,registration,registrationResend,passwordResend]) {
  operation.responses['429'].description += '. A still-active registration or recovery code blocks new issuance with verification_resend_not_ready.';
  operation.responses['429'].headers = {'Retry-After':{description:'Seconds until the active code expires, when it is too early to resend.',schema:{type:'integer',minimum:1}}};
}
for (const operation of [verifyEmail,passwordComplete]) {
  operation.responses['400'].description += '. Wrong, expired, already used or locked codes return invalid_verification_code.';
}
add('post','/v1/auth/staff-invitations/accept','Accept actual staff invitation with password or verified existing identity','CommandResult',obj({token:str,password:{type:'string',writeOnly:true,description:'Current password for an existing staff account. For a new account, use the NewPassword schema.'},display_name:str},['token','password']),'public');
add('get','/v1/me/credits','Exact available, held, purchased, gifted, wallet and commission balances','Credits');for(const[r,n]of[['models','Model'],['plans/catalog','Plan'],['plans','Subscription'],['keys','Key'],['orders','Order'],['requests','Request'],['commissions','Commission'],['notifications','Notification'],['refunds','Settlement']]){const op=add('get','/v1/me/'+r,'Authenticated own '+r,collection(n));if(r==='plans')op.parameters.push(query('cursor','Opaque cursor returned by next_cursor.'));if(['orders','requests','commissions','notifications'].includes(r))op.parameters.push(query('cursor','Opaque cursor returned by next_cursor; do not decode or construct.'),query('q','Server-side bounded search.'))}
add('get','/v1/me/referrals','Own invitation and two-hop qualification facts','Referral');add('post','/v1/me/keys','Create API key; the initial response contains the full secret','KeySecret','KeyInput');add('get','/v1/me/keys/{id}/secret','Read the stored API key so its owner can copy it again','KeyReveal');add('patch','/v1/me/keys/{id}','Change API key configuration; current budget usage is retained','Key','KeyInput');for(const action of['enable','disable','reset'])add('post',`/v1/me/keys/{id}/${action}`,action+' API key; already admitted requests keep settlement',action==='reset'?'KeySecret':'CommandResult','VersionInput');add('delete','/v1/me/keys/{id}','Delete API key without deleting financial history','CommandResult','VersionInput');
add('post','/v1/me/orders/quotes','Preview exact price and benefits without persisting activity capacity','Quote','QuoteInput');add('post','/v1/me/orders','Create order against quote; reuse same idempotency key on uncertain result','Order','OrderInput');add('get','/v1/me/orders/{id}','Own order, receipt and payment instructions','Order');add('post','/v1/me/orders/{id}/reconcile','Query original external payment; never create another payment','CommandResult',obj({}));add('post','/v1/me/orders/{id}/cancel','Cancel an order before any payment is recorded and release its holds','Order',obj({}));add('post','/v1/me/orders/{id}/payment-method','Replace an unpaid checkout method and open the new payment instructions','Order',obj({external_method_id:uuid,fee_rule_id:uuid},['external_method_id']));add('post','/v1/me/topups','Create wallet top-up and original checkout','CommandResult','TopUpInput');add('get','/v1/me/plans/{id}/offers','Eligible activities and explicit compatible campaign IDs',collection('Offer'));add('patch','/v1/me/plans/{id}/renewal','Explicit renewal authorization; takeover requires current merchant plan','CommandResult',obj({auto_renew:bool,allow_commission:bool,version:integer,confirmed_changed_terms:bool,plan_id:uuid,quote_id:uuid},['auto_renew','allow_commission','version']));
for(const [pathname, method] of [['/v1/me/orders/quotes','post'],['/v1/me/orders','post'],['/v1/me/plans/{id}/renewal','patch']]) {
 paths[pathname][method].responses['409'].description += '. An outdated package quote returns package_purchase_out_of_date when the purchase or new renewal agreement requires a republished quote.';
}
schemas.Quote.properties.id.description = 'Temporary checkout quote ID scoped to the signed-in customer. It is valid until expires_at, 15 minutes after preview.';
paths['/v1/me/orders'].post.responses['404'].description += '. A new order requires an active checkout quote. Reuse the original Idempotency-Key to recover a committed order after its quote expires.';
for(const pathname of ['/v1/me/orders/{id}/payment/open','/v1/operators/{operatorId}/procurement/{id}/open_payment']) {
  const open = add('post',pathname,'Open the original Gkash checkout','GkashOpenResult','GkashOpenRequest');
  open.description = 'Send the current gkash_generation from the selected checkout within the original order payment period. Each eligible action issues its form once. Reopening after the first form requires the original KVoucher order to report pending_payment and return a fresh Cart ID. A replay, stale generation or concurrent open returns payment_already_opened with no form. The current generation is included in either success response.';
}
for (const pathname of ['/v1/me/orders/{id}/payment/open', '/v1/me/orders/{id}/payment-method', '/v1/operators/{operatorId}/procurement/{id}/open_payment']) {
  paths[pathname].post.responses['409'].description += '. Expired orders return order_expired. A new payment requires a new order.';
}
add('get','/v1/me/requests/{id}','Own usage, exact billing components and source allocation','Request');
const result = add('get','/v1/me/requests/{id}/result','Read or preview an owned private temporary result',{});
result.description = 'With view=preview, returns the same result preview as the playground. Video and playable audio previews contain metadata and the original result link. With view=image, reads an embedded raster image using its index in the preview. With view omitted, returns the original model output or binary. Expired or unavailable temporary results return HTTP 410.';
result.parameters.push(
  {...query('view','Use preview for the structured browser preview or image for one retained raster image. Omit to read the original result.'),schema:{type:'string',enum:['preview','image']}},
  {...query('index','Zero-based position in the preview images array. Required with view=image. The position must identify a retained raster image.'),schema:{type:'integer',minimum:0,maximum:3}},
);
const originalResultBinary = {schema:{type:'string',contentEncoding:'binary'}};
result.responses['200'].content = {
  'application/json':{schema:{anyOf:[ref('PlaygroundResult'),{}]}},
  'application/octet-stream':originalResultBinary,
  'audio/*':originalResultBinary,
  'video/*':originalResultBinary,
  'image/png':originalResultBinary,
  'image/jpeg':originalResultBinary,
  'image/webp':originalResultBinary,
  'image/gif':originalResultBinary,
};
result.responses['200'].headers = {
  'X-TokenHub-Request-ID':{description:'Stable request ID returned with a preview or preview image.',schema:uuid},
};
const previewFields = schemas.PlaygroundResult.properties;
previewFields.images.maxItems = 4;
previewFields.images.description = 'Previewable images using authenticated relative paths for retained raster images, absolute HTTPS links, or validated raster data URLs when temporary storage is unavailable.';
previewFields.vector_summary.description = 'Embedding result overview. Count is the number of returned entries. Dimensions is present when all entries contain numeric vectors of a known, uniform length.';
previewFields.vector_summary.properties.count.minimum = 0;
previewFields.vector_summary.properties.dimensions.minimum = 1;
paths['/v1/me/requests'].get.description = 'Returns paginated billing summaries. Open the individual request for billing components, credit sources, and temporary result availability.';
schemas.APIError.properties.error.properties.key_id.description = 'Identifies the completed Key for secret_already_displayed when a create or reset request is replayed.';
paths['/v1/auth/logout'].post.description = 'Revokes the live session and clears its cookie. A retry after logout or expiry also clears the cookie and returns success. A live session requires its CSRF token.';
const playground = add('post','/v1/me/playground','Run a model with the customer’s selected API key','PlaygroundResult','PlaygroundInput');
playground.description = 'The selected key’s model permissions, budget, rate and concurrency limits apply. An admitted request returns its stable request ID and current status. If the response is interrupted, look up the original request using the selected key ID and the original Idempotency-Key.';
playground.requestBody.content['multipart/form-data'] = {schema:obj({
  ...playgroundFields,
  capability:{enum:['image_edit','transcription']},
  file:{type:'string',format:'binary'},
  parameters:{type:'string',contentMediaType:'application/json'},
}, [...playgroundRequired, 'file'])};
const playgroundHeaders = {
  'X-TokenHub-Request-ID': {description:'Stable request ID used by the usage record.',schema:uuid},
};
playground.responses['200'].headers = playgroundHeaders;
playground.responses['202'] = {
  description:'The request is admitted and still processing.',
  headers:playgroundHeaders,
  content:json('PlaygroundResult'),
};
delete playground.responses['410'];
playground.responses['400'].description = 'Invalid input or Idempotency-Key. A missing or malformed key_id returns playground_key_required. An unavailable, inactive, or foreign key returns playground_key_unavailable.';
playground.responses['403'].description += '. A model outside the selected key’s permissions returns playground_model_not_allowed.';
const playgroundRequest = add('get','/v1/me/playground/request','Look up an admitted playground request','PlaygroundResult');
playgroundRequest.description = 'Read the original playground request in the signed-in customer’s scope, including after the selected key is disabled or deleted. The response includes available temporary output and its expiry. After expiry, the response still returns the original request ID, status and charge.';
playgroundRequest.parameters.push(
  {...query('key_id','The API key ID submitted with the original playground request.'),required:true,schema:uuid},
  {...query('idempotency_key','The Idempotency-Key header value of the original playground request.'),required:true,schema:uuid},
);
playgroundRequest.responses['400'].description = 'Both key_id and idempotency_key must be valid UUIDs.';
playgroundRequest.responses['404'].description = 'No admitted playground request matches these identifiers in the signed-in customer’s scope.';
playgroundRequest.responses['200'].headers = playgroundHeaders;
delete playgroundRequest.responses['410'];
add('get','/v1/me/notifications/unread-count','Count unread notifications addressed to the signed-in customer','UnreadCount');add('get','/v1/operators/{operatorId}/notifications/unread-count','Count unread notifications addressed to the signed-in staff member','UnreadCount');
const notificationDetails=add('get','/v1/operators/{operatorId}/notifications/notices','Cursor-paginated personal notices or authorized event recipients','ResourcePage');notificationDetails.parameters.push(query('group','personal, or a permitted notification event key'),query('cursor','Opaque detail cursor'),query('q','Search within this authorized group'),query('status','Exact delivery state'));
add('get','/v1/me/notifications/preferences','Read stored legacy notification preferences','NotificationPreferencesInput').deprecated=true;add('post','/v1/me/notifications/preferences','Store legacy notification preferences without changing delivery channels','CommandResult','NotificationPreferencesInput').deprecated=true;add('post','/v1/me/notifications/read-all','Mark every unread notice addressed to the signed-in customer as read','CommandResult',obj({}));add('post','/v1/me/notifications/{id}/read','Persist actual read evidence','CommandResult',obj({}));add('post','/v1/me/refunds','Rejected. Payment-balance cash-out is a withdrawal, not a source-linked refund','CommandResult',obj({amount_money:decimal,reason:str}));add('post','/v1/me/refunds/{id}/cancel','Cancel only a not yet executed original refund','CommandResult',obj({}));add('get','/v1/me/refunds/{id}/destinations','Own immutable refund leg destinations',collection('RefundDestination'));add('post','/v1/me/refunds/legs/{id}/destination','Customer explicitly proposes exact external refund destination','CommandResult','DestinationProposal');add('post','/v1/me/invoices','Invoice completed purchases once at their full paid amounts','CommandResult','InvoiceInput');add('post','/v1/me/invoices/{id}/replacement','Request replacement for the same orders on the voided original invoice','CommandResult',obj({details:schemas.InvoiceInput.properties.details},['details']));add('get','/v1/me/invoices/{id}/files','Read own application details, purchase orders and available private invoice files','InvoiceFiles');const file=add('get','/v1/me/invoices/{id}/files/{fileID}','Download authorized private invoice file',{});file.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}};add('post','/v1/me/withdrawals','Submit one commission withdrawal after the customer compares fees and provides the selected method recipient materials','CommandResult',obj({method_id:uuid,policy_id:uuid,amount_money:decimal,recipient:{type:'object',additionalProperties:{type:'string'},description:'Field names required by the selected payout method, such as payee name, account, bank or email.'}},['method_id','policy_id','amount_money','recipient']));add('post','/v1/me/withdrawals/{id}/cancel','Cancel eligible unexecuted withdrawal','CommandResult',obj({}));add('post','/v1/me/balance-withdrawals','Submit one payment-balance withdrawal. The fee is fixed at submission and paid by the customer; the payout is not split across top-up receipts','CommandResult',obj({method_id:uuid,policy_id:uuid,amount_money:decimal,recipient:{type:'object',additionalProperties:{type:'string'},description:'Field names required by the selected payout method.'}},['method_id','policy_id','amount_money','recipient']));add('post','/v1/me/balance-withdrawals/{id}/cancel','Cancel an unreviewed payment-balance withdrawal and release its hold','CommandResult',obj({}));add('post','/v1/me/account/email-changes','Begin verified email change','CommandResult',obj({current_password:str,new_email:{type:'string',format:'email'}}));add('get','/v1/me/account/closure','Read all real closure requirements',{});add('post','/v1/me/account/lifecycle/{action}','stop/resume/begin-close/complete-close with explicit customer evidence','CommandResult',obj({version:integer,evidence:str,waiver_evidence:str,waive_balance_money:{...decimal,description:'Optional exact payment wallet balance explicitly relinquished by its owner on complete-close. All other obligations must be closed.'}},['version']));add('post','/v1/me/account/waive-credits','Explicit ATG waiver only during closing; settlement-currency and commission balances retained','CommandResult',obj({waiver_evidence:str,version:integer}));
const workspace=add('get','/v1/me/{resource}/workspace','Typed operational workspace for topups, refunds, invoices, activities, withdrawals, account and credit-sources','ResourcePage');workspace.parameters.push(query('cursor','Opaque cursor from next_cursor'),query('q','Server-side search'));
const referenceKinds=['branding-brands','models','scope-subjects','customers','plans','orders','receipts','credentials','supplier-models','pricing-models','cost-suppliers','cost-models','merchants','supplier-methods','buyers','suppliers','purchase-quotes','campaigns'];
for(const base of['/v1/me','/v1/operators/{operatorId}'])add('get',base+'/references/{reference}','Permission-scoped name/ID selector; bounded server search and cursor','ReferencePage',null,'browser',{parameters:[...(base.includes('operatorId')?[{name:'operatorId',in:'path',required:true,schema:str}]:[]),{name:'reference',in:'path',required:true,schema:{type:'string',enum:referenceKinds}},query('q','Search by actual name or ID; at most 200 characters'),query('cursor','Cursor returned by next_cursor'),query('public_model_id','For supplier-models: offer models supporting at least one public operation'),query('provider_id','For cost-models: limit choices to this supplier'),...(base.includes('operatorId')?[{name:'buyer_id',in:'query',required:false,schema:uuid,description:'For models only: an exact direct child operator. Adds its actual authorization_version; without this query, authorization_version is omitted.'}]:[])]});
schemas.ModelReferenceDefaults=obj({
  public_model_id:str,pool_id:uuid,call_name:str,identity:str,expected_version:integer,listing_version:integer,authorization_version:integer,
  model_enabled:{...bool,description:'With purpose=listing, whether the platform has enabled the public model. Omitted when the model is outside the operator’s scope and only its own pending change is shown.'},
  can_enable:{...bool,description:'With purpose=listing, whether the public model is enabled and the operator has all required upstream authorizations.'},
  listing_enabled:{...bool,description:'With purpose=listing, whether the current operator has an enabled listing.'},
  authorization_enabled:{...bool,description:'With purpose=listing and buyer_id, whether the operator has an enabled grant to this direct child.'},
  pending_enabled:{...bool,description:'With purpose=listing, the direction of an existing pending listing or grant for the selected buyer. Omitted when there is no pending change.'},
  authorizations:{type:'object',additionalProperties:obj({version:integer,enabled:bool,pending_enabled:bool},['version','enabled']),description:'With purpose=listing, current authorization and optional pending direction keyed by each selected direct buyer UUID. A missing authorization has version 0 and enabled false.'},
  billing:{anyOf:[{type:'object',additionalProperties:ref('BillingProfile')},{type:'null'}]},
  pricing_components:array(obj({key:str,label:str,unit:str,per:priceDecimal})),
  billing_effective_at_required:{...bool,description:'With purpose=billing, whether a billing template change needs a selected effective time. True when the model is enabled or any operator has an enabled listing.'},
  routing_version:integer,route_strategy:{enum:['priority','lowest_latency','lowest_cost']},route_bindings:array(ref('RouteBindingInput')),
},['public_model_id','identity','listing_version']);
schemas.ModelReferencePage=obj({items:array(obj({value:str,label:str,defaults:ref('ModelReferenceDefaults')})),next_cursor:str},['items']);
const modelReferences=add('get','/v1/operators/{operatorId}/references/models','Verified model identities and actual listing or direct-buyer authorization revisions','ModelReferencePage');
modelReferences.parameters.push(query('q','Search model name or public ID; at most 200 characters'),query('cursor','Cursor returned by next_cursor'),
  {name:'buyer_id',in:'query',required:false,style:'form',explode:true,schema:{...array(uuid),minItems:1,maxItems:50,uniqueItems:true},description:'Exact direct child operator. Repeat with purpose=listing to return authorizations keyed by the selected buyers. A single buyer_id also returns authorization_version. Every choice returns the current operator’s listing_version.'},
  {name:'model_id',in:'query',required:false,style:'form',explode:true,schema:{...array(str),minItems:1,maxItems:50},description:'With purpose=listing, return scoped results for the exact public model IDs provided.'});
modelReferences.parameters.push({name:'purpose',in:'query',required:false,schema:{type:'string',enum:['routing','listing','billing']},description:'routing includes current route bindings, order, strategy and routing_version for platform catalog managers. listing includes models eligible for activation, enabled listings or grants to the selected buyers that can be withdrawn, and the current operator’s pending changes for the selected action. billing includes billing_effective_at_required and requires platform staff with pricing and catalog permissions.'});
modelReferences['x-required-permissions-any']=['catalog.manage','sales.manage'];
const brandingReferences=add('get','/v1/operators/{operatorId}/references/branding-brands','Only brand operators this staff member may configure through this parent workspace','ReferencePage');
brandingReferences.description='Includes the current brand operator and permitted direct OEM children; channels are excluded. Each result value is the target operator ID, never a brand ID. Appearance authority does not grant customer or financial access.';
brandingReferences.parameters.push(query('q','Search actual target name or ID; at most 200 characters'),query('cursor','Cursor returned by next_cursor'));brandingReferences['x-required-permission']='organization.read';
schemas.OperatorContext=obj({subject:ref('Entity'),subject_operations:array(ref('Operation')),sections:array(obj({resource:str,title:str,page:ref('ResourcePage'),filters:obj({statuses:array(str),units:array(str)},[]),manual_kol_granted_at:{...timestamp,description:'Manual KOL qualification effective time in the scoped customer promotion section.'}},['resource','title','page'])),next_actions:array(str)},['subject','sections','next_actions']);
for(const kind of ['customer','order']){const op=add('get',`/v1/operators/{operatorId}/${kind}-context/{id}`,'Exact permission-scoped '+kind+' workspace','OperatorContext');op.parameters.push(query('section','One returned section to paginate'+(kind==='customer'?' or filter. Required with cursor or filters.':'')),query('cursor','Previous next_cursor for this section with the same filters'));if(kind==='customer')op.parameters.push(query('q','Case-insensitive literal search of visible section fields, up to 200 characters'),query('status','Status value offered by the section'),query('unit','Asset unit offered by the assets section'),{...query('from','Inclusive lower bound on the section date'),schema:{type:'string',format:'date-time'}},{...query('to','Exclusive upper bound on the section date'),schema:{type:'string',format:'date-time'}});}
add('post','/v1/operators/{operatorId}/order-context/{id}/allocate','Allocate an existing verified receipt to this exact operator order','CommandResult',obj({receipt_id:uuid}));
const contractFile=add('get','/v1/operators/{operatorId}/contracts/{id}/content','Download a private cooperation contract visible to this supplier or associated buyer',{});contractFile.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}};
const resources=['receipt-valuations','gifts','overview','customers','plans','orders','payments','payment-methods','payment-quotes','pricing','marketing','commissions','ledger','operators','contracts','procurement','procurement-invoices','coverage','alerts','takeovers','exits','branding','domains','channel-themes','staff','restrictions','notifications','business-status','refunds','withdrawals','disputes','invoices','reconciliation','reports','exports','providers','catalog','routes','requests','jobs','mail','bifrost','supplier-costs'];
for(const resource of resources){const op=add('get',`/v1/operators/{operatorId}/${resource}`,'Read exact operator '+resource+' workspace','ResourcePage');op.description='Requires authenticated staff membership and the domain permission for this exact operator. Allowed operations, explicit typed fields and row actions are returned by the workspace; no generic writable table API exists.';op.parameters.push(query('cursor','Opaque page cursor'),query('q','Server-side search only when the response declares search_supported; matching occurs within the authorized scope before pagination.'),query('status','Exact business status only when the response declares status_supported; applied in the authorized scope before pagination.'),query('view','Only workspace-provided view values are accepted.'),...(resource==='procurement'?[query('section','orders, quotes or automatic; filters are applied before pagination.')]:[]),query('record','Exact refund case context when following an authorized business record.'))}
const requestReview = paths['/v1/operators/{operatorId}/requests'].get;
const receiptList = paths['/v1/operators/{operatorId}/payments'].get;
receiptList.description += ' The default view lists recorded receipts by their allocation or refund progress. A fully linked receipt is allocated regardless of whether a merchant-side fee is known. Merchant fees and fees collected from the payer are separate facts.';
const receiptProgressFilter = receiptList.parameters.find(parameter => parameter.name === 'status');
receiptProgressFilter.description = 'Exact processing status shown on the recorded receipt. Offered values are in status_options. The KVoucher review view has no status filter.';
receiptProgressFilter.schema = { ...str, enum: ['unallocated', 'partially_allocated', 'allocated', 'late_payment_review', 'refund_in_progress', 'partially_refunded', 'refunded'] };
paths['/v1/operators/{operatorId}/overview'].get.description += ' A reports.summary grant permits only active customer and open plan counts. Pending business counts in the full overview follow the permissions of their source resource.';
const auditCursor = query('cursor', 'Use next_cursor from the same staff identity, operator and exact filters.');
const auditSupplier = { ...query('supplier', 'Exact supplier provider ID, up to 128 bytes.'), schema: { ...str, maxLength: 128 } };
const auditCurrency = { ...str, pattern: '^[A-Z]{2,12}$' };
requestReview['x-required-permission'] = 'platform.manage';
requestReview.description = [
  'Platform operator only. Requires staff membership with platform.manage. Each page contains at most 50 rows, newest first.',
  'The requests view lists the platform operator’s own calls and their usage and ATG charges. Charge correction additionally requires refunds.manage.',
  'The supplier-costs view lists attempts across operating scopes. Its rows contain supplier and model information, original request IDs, statuses, timestamps and separate original-currency cost evidence.',
  'The default range is one UTC calendar month before the cursor snapshot. Supplier evidence and awaiting-usage requests can use a historical window of up to one UTC calendar month ending at the selected end time. Explicit starts earlier than the default window for other calls are clamped to that window.',
].join(' ');
requestReview.parameters = [
  ...requestReview.parameters.filter(parameter => parameter.in === 'path'),
  auditCursor,
  { ...query('view', 'Choose call records or the platform-wide supplier evidence workspace.'), schema: { ...str, enum: ['requests', 'supplier-costs'], default: 'requests' } },
  { ...query('status', 'In requests, filter by request status. In supplier-costs, filter by evidence status or use has_reference to include every attempt with a reference amount, including attempts that also have a supplier report.'), schema: { ...str, enum: ['accepted', 'executing', 'submitted', 'awaiting_usage', 'completed', 'failed', 'free', 'cancelled', 'reported', 'has_reference', 'reference_only', 'awaiting_evidence', 'missing_evidence', 'not_dispatched', 'subscription'] } },
  { ...query('record', 'Exact historical request UUID in requests. In supplier-costs, accepts a request UUID or an upstream attempt UUID. Lookup uses the original acceptance month and takes precedence over q.'), schema: uuid },
  { ...query('q', 'Same exact UUID lookup as record when record is omitted.'), schema: uuid },
  { ...query('from', 'Inclusive start on the selected time basis. Exact ID lookup resolves the original acceptance month independently of this date.'), schema: timestamp },
  { ...query('to', 'Exclusive end on the selected time basis, capped at the cursor snapshot. Exact ID lookup resolves the original acceptance month independently of this date.'), schema: timestamp },
  { ...auditSupplier, description: 'Supplier-costs view only. Exact supplier provider ID, up to 128 bytes.' },
  { ...query('currency', 'Supplier-costs view only. With status reported, matches the supplier-reported currency. With has_reference or reference_only, matches the reference currency.'), schema: auditCurrency },
  { ...query('basis', 'Supplier-costs view only. The default basis is request acceptance time. Use recorded with accepted_month and either status reported or status has_reference to filter by the corresponding evidence recording time.'), schema: { ...str, enum: ['recorded'] } },
  { ...query('accepted_month', 'UTC request acceptance month required with basis=recorded. Selects the acceptance partition while from and to select the evidence recording window.'), schema: { ...str, pattern: '^[0-9]{4}-(0[1-9]|1[0-2])$' } },
];

const supplierStatements = paths['/v1/operators/{operatorId}/supplier-costs'].get;
supplierStatements['x-required-permission'] = 'platform.manage';
supplierStatements.description = [
  'Platform operator only. Requires staff membership with platform.manage for both the list and exact record lookup.',
  'Lists at most 50 registered supplier statements per page by registration time, newest first. Both metered and subscription statements show the actual bill amount in its original currency, service period and supplier.',
  'An exact metered statement lookup also compares Bifrost USD reference estimates, supplier-reported costs grouped by original currency and the count of attempts missing evidence during the statement’s service period. Those amounts are separate from the registered bill amount.',
  'An exact subscription statement shows its bill, statement reference and account coverage where supplied.',
].join(' ');
supplierStatements.parameters = [
  ...supplierStatements.parameters.filter(parameter => parameter.in === 'path'),
  auditCursor,
  { ...query('view', 'Choose all statements, metered API statements or subscription statements.'), schema: { ...str, enum: ['all', 'api-billed', 'subscription-billed'], default: 'all' } },
  { ...query('record', 'Exact statement UUID. Resolves the statement independently of the date range and time basis. The view, currency and supplier filters still apply.'), schema: uuid },
  { ...query('from', 'Inclusive start on the selected time basis. Optional date filters use a window of up to one UTC calendar month ending at to.'), schema: timestamp },
  { ...query('to', 'Exclusive end on the selected time basis, capped at the cursor snapshot. Omitting dates and basis lists all registered history as of that snapshot.'), schema: timestamp },
  auditSupplier,
  { ...query('currency', 'Exact original statement currency.'), schema: auditCurrency },
  { ...query('basis', 'The default date basis is statement registration time. Use service to select statements whose service periods overlap the requested window. The default service window is one UTC calendar month ending at the selected end.'), schema: { ...str, enum: ['service'] } },
];

paths['/v1/operators/{operatorId}/payment-quotes'].get.description='Platform only. Configure exchange rate sources used for payment quotes; OEM and channel workspaces have no access.';
paths['/v1/operators/{operatorId}/mail'].get.description='Platform or OEM only. Channels automatically use their brand’s email service and have no mail workspace.';
const invitation=add('get','/v1/operators/{operatorId}/customer-invitation','Read this channel\'s permanent customer invite code and its own verified brand registration URL','ChannelInvitation');invitation['x-required-permission']='customers.read';
add('get','/v1/operators/{operatorId}/reports/financial','Repeatable-read exact financial report; 1–366 days','FinancialReport',null,'browser',{parameters:[{name:'operatorId',in:'path',required:true,schema:str},{name:'from',in:'query',required:true,schema:{type:'string',format:'date-time'}},{name:'to',in:'query',required:true,schema:{type:'string',format:'date-time'}}]});
const exportFile=add('get','/v1/operators/{operatorId}/exports/{id}/download','Download own private expiring CSV; financial files additionally require reports.view',{});exportFile.responses['200'].content={'text/csv':{schema:{type:'string'}}};exportFile['x-required-permission']='reports.export';
for (const [path, summary, parameters] of [
  ['/v1/me/orders/{id}/voucher/{kind}', 'Download an order or verified receipt voucher for the signed-in customer', [{name:'id',in:'path',required:true,schema:uuid},{name:'kind',in:'path',required:true,schema:{enum:['order','receipt']}}]],
  ['/v1/me/refunds/{id}/voucher', 'Download a completed refund voucher for the signed-in customer', [{name:'id',in:'path',required:true,schema:uuid}]],
  ['/v1/me/statement', 'Download the signed-in customer’s ledger statement for up to 366 days', [query('from','Inclusive RFC 3339 timestamp'),query('to','Exclusive RFC 3339 timestamp')]],
]) {
  const voucher = add('get', path, summary, {}, null, 'browser', {parameters});
  voucher.responses['200'].content = {'text/csv':{schema:{type:'string'}}};
}
const modelBodies={chat:{model:str,messages:array({type:'object',additionalProperties:true}),stream:bool,max_completion_tokens:integer,tools:array({type:'object',additionalProperties:true})},responses:{model:str,input:{},stream:bool,max_output_tokens:integer},embeddings:{model:str,input:{anyOf:[str,array(str)]},encoding_format:{enum:['float','base64']}},image:{model:str,prompt:str,n:{type:'integer',minimum:1,maximum:10},size:str,quality:str,response_format:str,stream:bool,partial_images:integer},speech:{model:str,input:str,voice:str,response_format:str,stream:bool},transcription:{model:str,file:{type:'string',contentEncoding:'binary'},language:str,response_format:str},video:{model:str,prompt:str,seconds:str,size:str}};
for(const[url,kind,required]of[['chat/completions','chat',['model','messages']],['responses','responses',['model','input']],['embeddings','embeddings',['model','input']],['images/generations','image',['model','prompt']],['audio/speech','speech',['model','input','voice']],['audio/transcriptions','transcription',['model','file']],['videos','video',['model','prompt']]]){const s=obj(modelBodies[kind],required);s.additionalProperties=true;const op=add('post','/v1/'+url,'Execute verified '+kind+' capability',{},s,'model');op.description='OpenAI-shaped call for a capability this public model offers. Customer parameters are forwarded unchanged. Brand-bound Bearer API Key. Optional stable Idempotency-Key up to150 characters: retrying identical content reuses one admitted request and charge; different content conflicts. No key means a new request. Billing requires verified usage. Disconnecting stops response delivery. An admitted call continues until its usage is verified or the processing deadline is reached. Stream errors after headers are emitted as SSE error events. Temporary result retention is bounded.';op.parameters=op.parameters.map(x=>x.$ref?.endsWith('IdempotencyKey')?{name:'Idempotency-Key',in:'header',required:false,schema:{type:'string',maxLength:150}}:x);op.responses['200'].headers={'X-TokenHub-Request-ID':{description:'Platform request ID used by the customer usage and billing records.',schema:uuid}};op.responses['200'].content={'application/json':{schema:{}},'text/event-stream':{schema:{type:'string'},example:'data: {"choices":[{"delta":{"content":"..."}}]}\n\ndata: [DONE]\n\n'}};if(['speech','video'].includes(kind))op.responses['200'].content['application/octet-stream']={schema:{type:'string',contentEncoding:'binary'}};if(kind==='video')op.responses['202']={description:'One durable asynchronous task, never fabricated completed usage',content:json(obj({id:str,object:{const:'video'},status:str,model:str,created_at:integer,delivered_at:{anyOf:[timestamp,{type:'null'}]}}))};if(['transcription','video'].includes(kind))op.requestBody.content['multipart/form-data']={schema:s}}
const chat = paths['/v1/chat/completions'].post;
chat.description += ' A public model that offers Responses instead of Chat Completions can accept supported Chat requests through an eligible Codex or Grok subscription pool. Restrictions on the upstream fields still apply.';
const messageContent = {type:'object',additionalProperties:true};
const messages = add('post','/v1/messages','Execute a text request using Anthropic Messages',{},obj({
 model:str,messages:array(messageContent),max_tokens:{type:'integer',minimum:1},
 system:{anyOf:[str,array(messageContent)]},stream:bool,tools:array(messageContent),tool_choice:messageContent,
 thinking:messageContent,output_config:messageContent,output_format:messageContent,temperature:{type:'number'},top_p:{type:'number'},
},['model','messages','max_tokens']),'model');
messages.description = 'Use a brand-bound TokenHub key. Messages uses the public Responses capability when offered and otherwise uses Chat. The request must meet that route’s supported parameters. Billing uses the price of the selected capability and verified upstream usage. Reusing an Idempotency-Key with identical contents replays the original request. An admitted call continues processing and verifies usage if the client disconnects.';
messages.security = [{ModelKey:[]},{MessagesKey:[]}];
const modelIdempotency = {name:'Idempotency-Key',in:'header',required:false,schema:{type:'string',maxLength:150}};
messages.parameters = [modelIdempotency];
messages.responses['200'].headers = chat.responses['200'].headers;
messages.responses['200'].content = {
 ...json({}),
 'text/event-stream':{schema:str,example:'event: message_stop\ndata: {"type":"message_stop"}\n\n'},
};
const messagesError = obj({type:{const:'error'},error:obj({type:str,message:str}),request_id:str});
for (const [status,response] of Object.entries(messages.responses)) {
 if (status !== '200') response.content = json(messagesError);
}
const geminiText = obj({text:str});
const geminiContent = obj({role:{enum:['user','model']},parts:array(geminiText)},['parts']);
const geminiBody = obj({contents:array(geminiContent),systemInstruction:obj({parts:array(geminiText)},['parts']),
 generationConfig:obj({maxOutputTokens:integer,temperature:{type:'number'},topP:{type:'number'},stopSequences:array(str),
  candidateCount:{const:1},responseMimeType:{const:'text/plain'},responseModalities:array({const:'TEXT'})},[])},['contents']);
const geminiResponse = obj({candidates:array(obj({content:geminiContent,finishReason:str,index:integer},[])),usageMetadata:{type:'object'}},[]);
for (const method of ['generateContent','streamGenerateContent']) {
 const stream = method === 'streamGenerateContent';
 const op = add('post','/v1beta/models/{model}:'+method,'Generate text using the Gemini API'+(stream?' (SSE)':''),geminiResponse,geminiBody,'model');
 op.security = [{GeminiKey:[]}];
 op.description = 'Supply the public model ID in the URL and the brand API key in x-goog-api-key. Text turns, system instructions and supported generation parameters use the same account authorization, limits and billing as text chat.';
 op.parameters = op.parameters.filter(p => !p.$ref).concat(modelIdempotency);
 if (stream) {
  op.parameters.push({...query('alt','SSE response format'),required:true,schema:{const:'sse'}});
  op.responses['200'].content = {'text/event-stream':{schema:str}};
 }
 op.responses['200'].headers = chat.responses['200'].headers;
 for (const [status,response] of Object.entries(op.responses)) {
  if (status !== '200') response.content = json(obj({error:obj({code:integer,status:str,message:str})}));
 }
}
const elevenSpeech=add('post','/v1/text-to-speech/{voice_id}','Synthesize speech using the ElevenLabs API',{},
 obj({model_id:str,text:str},['model_id','text']),'model');
elevenSpeech.security=[{ElevenLabsKey:[]}];
elevenSpeech.parameters=elevenSpeech.parameters.filter(p=>!p.$ref).concat(modelIdempotency,{
 ...query('output_format','MP3 at 44.1 kHz and 128 kbps (the default)'),schema:{const:'mp3_44100_128'},
});
elevenSpeech.responses['200'].headers=chat.responses['200'].headers;
elevenSpeech.responses['200'].content={'audio/mpeg':{schema:{type:'string',contentEncoding:'binary'}}};
for (const [status,response] of Object.entries(elevenSpeech.responses)) {
 if (status !== '200') response.content=json(obj({detail:obj({status:str,message:str})}));
}
const imageReference=obj({image:{type:'string',contentEncoding:'base64'},url:{type:'string',format:'uri'},image_url:{type:'string',format:'uri'}},[]);
imageReference.oneOf=['image','url','image_url'].map(key=>({required:[key]}));
const imageEdit={...obj({...modelBodies.image,image:imageReference,images:{type:'array',items:imageReference,minItems:1,maxItems:10},mask:{type:'string',contentEncoding:'base64'}},['model','prompt']),additionalProperties:true,oneOf:[{required:['image']},{required:['images']}]};
const imageUpload={...obj({...modelBodies.image,image:{type:'string',contentEncoding:'binary'},'image[]':array({type:'string',contentEncoding:'binary'}),mask:{type:'string',contentEncoding:'binary'}},['model','prompt']),additionalProperties:true,oneOf:[{required:['image']},{required:['image[]']}]};
const imageTask=obj({id:uuid,object:{const:'image.task'},status:str,model:str,created_at:integer,delivered_at:{anyOf:[timestamp,{type:'null'}]},expires_at:integer,result:obj({data:array(obj({b64_json:{type:'string',contentEncoding:'base64'}},['b64_json']))},['data']),reason:str},['id','object','status','model','created_at','delivered_at']);
const imageHeaders={'X-TokenHub-Request-ID':{description:'Platform request ID for usage records and result retrieval.',schema:uuid}};
for(const [endpoint, edit, async] of [['edits',true,false],['generations/async',false,true],['edits/async',true,true]]){
 const body=edit?imageEdit:{...obj(modelBodies.image,['model','prompt']),additionalProperties:true};
 const op=add('post','/v1/images/'+endpoint,async?'Accept one durable image task':'Edit an image',{},body,'model');
 op.parameters=op.parameters.map(p=>p.$ref?.endsWith('IdempotencyKey')?{name:'Idempotency-Key',in:'header',required:false,schema:{type:'string',maxLength:150}}:p);
 if(edit)op.requestBody.content['multipart/form-data']={schema:imageUpload};
 if(async){
  op.description='Accepts one image request without streaming. HTTP 202 records delivery and returns a task ID. The platform verifies usage and settles in the background. The same key and idempotency key can be used to retrieve the original task.';
  delete op.responses['200'];
  op.responses['202']={description:'Image task accepted',headers:{...imageHeaders,Location:{schema:str},'Retry-After':{schema:integer}},content:json(imageTask)};
 }else{
  op.description='An admitted edit continues processing if the client disconnects. Fees are based on verified usage.';
  op.responses['200'].headers=imageHeaders;
  op.responses['200'].content={...json({}),'text/event-stream':{schema:str}};
 }
}
const imageStatus=add('get','/v1/images/tasks/{id}','Retrieve temporary results for an image request',imageTask,null,'model');
imageStatus.description='Use the original API Key and the task ID or X-TokenHub-Request-ID. Completed results contain private base64 images for the retention window. Polling does not rerun or charge the request.';
imageStatus.responses['410']={description:'Temporary result expired',content:json('APIError')};
imageStatus.responses['503']={description:'Result temporarily unavailable inside the retention window',content:json('APIError')};
const responsesSocket = add('get','/v1/responses','Open a Responses WebSocket connection',{},null,'model');
responsesSocket.description = 'Send flat JSON response.create events. Each inference turn checks budget, reserves credits and settles verified Responses usage. Closing the socket stops response delivery. Accepted turns continue processing and settle on verified usage. The latest completed response in a stream can supply context on this connection. Use the same event_id or idempotency_key and payload to retrieve a retained terminal response after reconnecting.';
delete responsesSocket.responses['200'];
responsesSocket.responses['101'] = {description:'WebSocket connection accepted'};
responsesSocket.responses['426'] = {description:'WebSocket upgrade required',content:json('APIError')};
responsesSocket['x-websocket-client-message'] = {
 ...obj({type:{const:'response.create'},model:str,input:{},previous_response_id:{type:['string','null']},
  idempotency_key:{...str,maxLength:120},event_id:{...str,maxLength:120},stream_id:{...str,maxLength:120},generate:bool},
 ['type','model']),additionalProperties:true,
};

const batchPath = '/v1/images/batches';
const batchStatus = obj({
 id:uuid,object:{const:'image.batch'},model:str,task_name:str,
 status:{enum:['queued','in_progress','completed','partial_failed','cancelled','failed']},
 created_at:integer,delivered_at:timestamp,item_count:integer,success_count:integer,fail_count:integer,cancelled_count:integer,
 estimate_atg:decimal,charged_atg:decimal,
});
const batchItem = obj({custom_id:str,request_id:uuid,status:str,reason:str,charged_atg:decimal});
const batchImageReference = obj({
 file_uri:{...str,format:'uri'},data:{...str,contentEncoding:'base64'},mime_type:str,
},[]);
batchImageReference.oneOf = [{required:['data']},{required:['file_uri']}];
const submitBatch = add('post',batchPath,'Accept an image batch and reserve all its items',{},obj({
 model:str,task_name:{...str,maxLength:80},size:str,quality:str,
 items:{...array(obj({
  custom_id:{...str,pattern:'^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$'},prompt:str,
  output_count:{type:'integer',minimum:1,maximum:10,default:1},
  reference_images:{...array(batchImageReference),maxItems:10},
 },['custom_id','prompt'])),minItems:1,maxItems:20},
},['model','items']),'model');
submitBatch.parameters = [modelIdempotency];
submitBatch.description = 'Acceptance freezes each item price and atomically reserves the whole batch. HTTP 202 records delivery. Items with reference images use image editing. Individual requests settle with verified usage and results are private to the submitting API key.';
delete submitBatch.responses['200'];
submitBatch.responses['202'] = {description:'Batch accepted',headers:{Location:{schema:str},'Retry-After':{schema:integer}},content:json(batchStatus)};
const batches = add('get',batchPath,'List this API key’s image batches',obj({
 object:{const:'list'},data:array(batchStatus),has_more:bool,next_cursor:str,
}),null,'model');
batches.parameters.push(query('cursor','The next cursor from the previous page'),{name:'limit',in:'query',schema:{type:'integer',minimum:1,maximum:50,default:20}});
add('get',batchPath+'/{id}','Read the status, estimate and settled charge of an image batch',batchStatus,null,'model');
add('get',batchPath+'/{id}/items','List original requests and charges inside an image batch',obj({
 object:{const:'list'},data:array(batchItem),has_more:{const:false},
}),null,'model');
const batchContent = add('get',batchPath+'/{id}/items/{custom_id}/content','Download one private image from a batch item',{},null,'model');
batchContent.parameters.push({name:'image_index',in:'query',schema:{...integer,default:0}});
const binaryFile = {schema:{type:'string',contentEncoding:'binary'}};
batchContent.responses['200'].content = Object.fromEntries(['image/png','image/jpeg','image/webp','image/gif'].map(type=>[type,binaryFile]));
batchContent.responses['410'] = {description:'The item result expired',content:json('APIError')};
const batchZip = add('get',batchPath+'/{id}/download','Download available batch images and a manifest as a ZIP',{},null,'model');
batchZip.responses['200'].content = {'application/zip':binaryFile};
batchZip.responses['410'] = {description:'The available results have expired',content:json('APIError')};

require('../backend/openapi/partner-contract.cjs')({ add, schemas, obj, ref, array, str, bool, uuid, integer, timestamp, decimal, priceDecimal });
add('get',batchPath+'/models','List callable public image models permitted for this API key',obj({object:{const:'list'},data:array(obj({id:str,object:{const:'model'},owned_by:str}))}),null,'model');
const videoSubmit = paths['/v1/videos'].post;
const videoGenerate = add('post','/v1/videos/generations','Submit a video generation task',{},videoSubmit.requestBody.content['application/json'].schema,'model');
videoGenerate.parameters = videoSubmit.parameters;
videoGenerate.requestBody = videoSubmit.requestBody;
videoGenerate.responses = videoSubmit.responses;
add('post','/v1/me/refunds/legs/{id}/responsible-destination','Customer explicitly authorizes the remaining refund through the current responsible operator','CommandResult','DestinationProposal');
add('get','/v1/videos/{id}','Query own original asynchronous task without resubmission',obj({id:str,object:{const:'video'},status:str,model:str,created_at:integer,delivered_at:{anyOf:[timestamp,{type:'null'}]},reason:str},['id','object','status','model','created_at']),null,'model');const download=add('get','/v1/videos/{id}/content','Download own completed private temporary video',{},null,'model');download.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}};
const hook=add('post','/v1/payments/webhooks/{merchantId}','Persist and verify original signed provider callback before recoverable receipt handling',{},null,'webhook');hook.description='Provider-specific raw request body and headers. Stripe HMAC, Alipay RSA2, WeChat RSA/AES-GCM are verified by configured real driver. Duplicate stable external fact IDs are idempotent. This is not a browser command and does not accept browser CSRF or synthetic success flags.';hook.requestBody={required:true,content:{'application/json':{schema:{}},'application/x-www-form-urlencoded':{schema:{type:'object',additionalProperties:true}}}};
const kvoucherHook=add('post','/v1/payments/webhooks/kvoucher/{operatorId}','Verify a KVoucher merchant webhook and record the order hint',{},null,'webhook');kvoucherHook.description='One URL per operator. Signature is HMAC-SHA256 over the raw body using the hex SHA-256 of the webhook secret registered for that operator. Live custom GKash payments require a signed order.payment_verified event and a matching provider lookup. Other voucher receipts require code retrieval. A return URL never proves payment. Each checkout freezes the actual MYR amount using the channel quote where available, otherwise the configured reference source. Verified receipts always retain the actual MYR amount. Missing, expired or mismatched quote relations require settlement confirmation and never imply full payment of the order.';kvoucherHook.requestBody={required:true,content:{'application/json':{schema:{}}}};
paths['/v1/operators/{operatorId}/takeovers'].get.responses['200'].content=json('Takeovers');
 require(path.join(root,'backend/openapi/operator-inputs.cjs'))({root,schemas,paths,add,obj,str,bool,integer,uuid,decimal,priceDecimal,ref,array,json});
paths['/v1/operators/{operatorId}/pricing'].get.description += ' Model rows expose can_edit_billing, current_billing, and billing (the profile being prepared). A pending billing and pricing publication appears as model_pricing. Its price books share a change_id. The operator sees only its own retail and direct supply price books. For platform staff with pricing and catalog permissions, values.billing_effective_at_required is true when the model is enabled or any operator has an enabled listing.';
paths['/v1/operators/{operatorId}/pricing'].post.description += ' model_pricing accepts one shared effective time for the selected price books and any billing profile change. Billing template changes additionally require catalog.manage on the platform operator. listing_batch updates the operator’s listings. authorization_batch updates grants to exact direct buyers. Each batch saves atomically, verifies each target version, and skips targets that already meet the requested state without a conflicting plan. Scheduled targets are checked and activated individually. Errors may identify the failed model_id and buyer_id.';
paths['/v1/operators/{operatorId}/pricing'].post.responses['409'].description += '. Listing and authorization can return public_model_disabled when the platform has not enabled the model or model_authorization_required when an upstream grant is missing.';
paths['/v1/operators/{operatorId}/procurement/{id}/checkout'].post.description += ' Payment ends 20 minutes after original order creation. The order can remain reserved for up to one hour from creation while the original payment is checked. The response order includes expires_at and hold_expires_at.';
paths['/v1/operators/{operatorId}/procurement/{id}/checkout'].post.responses['409'].description += '. Expired orders return order_expired.';
paths['/v1/operators/{operatorId}/payments/{id}/allocate'].post.responses['409'].description += '. payment_window_expired means payment or reservation expired. payment_timing_unverified means timely payment has yet to be verified. In either case the original receipt remains recorded for review.';
for (const pathname of ['/v1/auth/login', '/v1/auth/email/continue', '/v1/auth/registrations', '/v1/auth/registrations/resend', '/v1/auth/verify', '/v1/auth/password-resets', '/v1/auth/password-resets/resend', '/v1/auth/password-resets/complete', '/v1/auth/staff-password', '/v1/auth/staff-invitations/accept', '/v1/me/account/email-changes', '/v1/me/orders/quotes', '/v1/me/orders', '/v1/operators/{operatorId}/staff', '/v1/operators/{operatorId}/operators/{id}/invite_owner', '/v1/operators/{operatorId}/mail/test']) {
  paths[pathname].post.responses['503'].description += '. temporary_storage_unavailable indicates that the short-lived authentication or quote store cannot be reached.';
}
for (const pathname of ['/v1/operators/{operatorId}/staff', '/v1/operators/{operatorId}/operators/{id}/invite_owner']) {
  paths[pathname].post.responses['200'].description += '. An existing-account manual invitation includes its access_url during the 72-hour validity window and until acceptance.';
}
const officialModelRates={
  type:'object',additionalProperties:decimal,
  description:'Published USD per million tokens. Keys may include input, output, cache_read, cache_write, input_audio, output_audio and reasoning. Omitted dimensions have no published price.',
};
schemas.OfficialModelReference=obj({
  provider:str,provider_name:str,id:str,name:str,canonical_id:str,type:str,aliases:array(str),
  input_modalities:array(str),output_modalities:array(str),
  limits:obj({context:integer,input:integer,output:integer}),
  pricing:obj({currency:{const:'USD'},base:officialModelRates,tiers:array(obj({above_input_tokens:integer,rates:officialModelRates}))},['currency']),
  status:str,last_updated:str,source:{const:'models.dev'},source_url:{type:'string',format:'uri'},
  version:str,synced_at:timestamp,
},['provider','provider_name','id','name','input_modalities','output_modalities','limits','pricing','source','source_url','version','synced_at']);
schemas.OfficialModelReferencePage=obj({items:array(obj({
  value:str,label:str,defaults:obj({provider:str,model:str,official_model:ref('OfficialModelReference')}),
})),next_cursor:str},['items']);
const officialModelReferences=add('get','/v1/operators/{operatorId}/references/official-models',
  'Search up to 30 locally cached first-party model offers by model name or alias','OfficialModelReferencePage',
  null,'browser',{'x-required-permission':'catalog.manage','x-platform-only':true});
officialModelReferences.parameters.push(query('q','Model name, exact ID, or alias. At most 200 characters.'),
  query('provider','Optional models.dev provider ID. For Gemini, google or gemini selects Google.'));
Object.assign(schemas, browserResponseSchemas('supplier-connection-contracts.ts'));
Object.assign(schemas, browserResponseSchemas('model-pool-contracts.ts'));
add('get','/v1/public/model-pools','Published model pools in the current storefront',collection('ModelPoolOption'),null,'public');
add('get','/v1/me/model-pools','Published model pools available to this customer',collection('ModelPoolOption'));
const poolFilter={...query('pool_id','Select the pool. Model call names are unique within this pool.'),schema:uuid};
paths['/v1/public/models'].get.parameters.push(poolFilter);
paths['/v1/me/models'].get.parameters.push(poolFilter,{...query('key_id','Show models in this customer’s active Key’s pool and apply its model allowlist.'),schema:uuid});
modelReferences.parameters.push(poolFilter);
const poolPricingView=paths['/v1/operators/{operatorId}/pricing'].get;
poolPricingView.parameters.push(poolFilter,query('pool_cursor','Cursor for the next page of pool summaries.'),query('model_id','Open the pricing details of one model in the selected pool.'),
  {...query('price_summary','Include current price summaries for the selected pool’s page of models.'),schema:bool},
  {...query('buyer_id','Show prices charged to this direct buyer. Omit for the operator’s retail prices.'),schema:uuid},
  {...query('summary_only','Load the pool list without individual model price books.'),schema:bool});
Object.assign(schemas.PoolModelPriceSummary.properties.components,{
  maxItems:3,description:'Selected base rates in ATG per stated quantity. Open model details for all meters and context tiers.',
});
schemas.PoolPricingPage={...schemas.ResourcePage,properties:{
  ...schemas.ResourcePage.properties,items:array({allOf:[ref('Entity'),{properties:{values:{properties:{price_summary:ref('PoolModelPriceSummary')}}}}]}),
  pricing_pools:array(ref('PricingPool')),next_pool_cursor:str,
}};
poolPricingView.responses['200'].content=json('PoolPricingPage');
schemas.CreateModelKeyInput = {
  ...schemas.KeyInput,
  properties: {...schemas.KeyInput.properties,pool_id:{...uuid,description:'The published pool to bind to this new customer Key. The binding lasts for the lifetime of the Key.'}},
};
paths['/v1/me/keys'].post.requestBody.content=json('CreateModelKeyInput');
const setupAccess={'x-required-permission':'catalog.manage','x-platform-only':true};
const setupBase='/v1/operators/{operatorId}/';
const poolsPath=setupBase+'model-pools';
const poolPath=poolsPath+'/{poolId}';
const poolRead={'x-required-permissions-any':['catalog.manage','sales.manage']};
const poolSales={'x-required-permission':'sales.manage'};
const buyerFilter={...query('buyer_id','Include the grant to this direct child operator.'),schema:uuid};
const poolPage=add('get',poolsPath,'List the model pools visible to this operator',collection('ModelPool'),null,'browser',poolRead);
poolPage.parameters.push(poolFilter,buyerFilter,query('q','Search pool or model name.'),query('cursor','Next page cursor.'));
add('get',poolPath,'Read a visible pool’s description and publication state','ModelPool',null,'browser',poolRead).parameters.push(buyerFilter);
const poolName={...str,minLength:1,maxLength:200};
const poolDescription={...str,maxLength:1000,description:'Plain text displayed to customers when selecting a pool. An empty string clears it.'};
add('post',poolsPath,'Create or edit a pool’s name and description','ModelPool',obj({
  id:uuid,name:poolName,description:poolDescription,expected_version:integer,
},['name']),'browser',setupAccess);
const copyPool=add('post',poolPath+'/copy','Create a pool with the source pool’s current technical configuration','ModelPool',obj({
  name:poolName,description:poolDescription,
},['name']),'browser',{...setupAccess,description:'Copies non-archived models, capability and billing definitions, configured routes and their policies, and current official prices. New models and routes have independent IDs and use the existing supplier credentials. The new pool starts unlisted, without grants, commercial prices, future changes, or runtime history.'});
copyPool.parameters.find(parameter=>parameter.name==='poolId').schema=uuid;
add('delete',poolPath,'Remove an unused model pool','CommandResult',obj({expected_version:integer}),'browser',setupAccess);
const poolMembers=add('get',poolPath+'/models','Browse public model records and their technical configuration in one pool','ResourcePage',null,'browser',setupAccess);
const archiveFilter={...query('archived','Select archived public models. Defaults to current models.'),schema:{type:'boolean',default:false}};
poolMembers.parameters.push(query('q','Search by call name or record ID.'),query('cursor','Next page cursor.'),archiveFilter);
poolMembers.description='Rows include the capability mode, current capabilities, route capabilities and archive_version. Archive and restore use archive_version for optimistic concurrency.';
for(const [action,summary] of [['archive','Archive a public model, preserving its pool call name and billing history'],['restore','Restore the original public model in the disabled state']]){
  add('post',setupBase+'catalog/{id}/'+action,summary,'CommandResult',obj({expected_version:{...integer,description:'The archive_version returned by the catalog row.'}}),'browser',setupAccess);
}
const poolFlag={enabled:bool,expected_version:integer,effective_at:timestamp,evidence:str};
add('post',poolPath+'/listing','Publish or withdraw a pool for this operator','CommandResult',obj(poolFlag,['enabled','expected_version']),'browser',poolSales);
add('post',poolPath+'/authorization','Grant or withdraw access to a whole pool for one direct child','CommandResult',obj({...poolFlag,buyer_id:uuid},['buyer_id','enabled','expected_version']),'browser',poolSales);
paths[setupBase+'catalog'].get.parameters.push(poolFilter,archiveFilter);
paths[setupBase+'routes'].get.parameters.push(poolFilter,query('model_id','Select this exact public model record.'));
const supplierConnections=setupBase+'supplier-connections';
const supplierConnection=supplierConnections+'/{connectionId}';
add('get',supplierConnections,'List platform supplier connections including existing API credentials','SupplierConnectionList',null,'browser',setupAccess);
add('post',supplierConnections,'Create a connection or update its reviewed endpoint and credential','SupplierConnection',obj({
  id:str,name:str,base_url:str,adapter:str,credential_id:str,expected_version:integer,enabled:bool,api_key:{...str,writeOnly:true},
},['name','base_url']),'browser',setupAccess);
add('get',supplierConnection+'/delete-preview','Review the impact of deleting a supplier API key','SupplierConnectionDeletePreview',null,'browser',{
  ...setupAccess,description:'Counts linked supplier models, directory entries and routes, and shows how many configured and enabled routes remain for each affected public model. Pending requests or retained video results can block deletion. Uses the current key version and related configuration to create an opaque confirmation token.',
});
const deleteSupplierConnection=add('post',supplierConnection+'/delete','Delete a supplier API key and its linked models and routes','SupplierConnectionDeleteResult',obj({
  confirmation_token:{...str,minLength:1,description:'The confirmation token from the deletion preview for this exact credential.'},
}),'browser',{...setupAccess,description:'Deletes the reviewed API key, its model directory and supplier models, and routes linked to it in one transaction. Preserves public model records, other supplier keys and routes, and request and billing history.'});
deleteSupplierConnection.responses['409'].description='supplier_connection_delete_preview_changed requires reviewing a new preview. supplier_connection_delete_in_use indicates pending requests or retained video results still depend on the key. version_conflict indicates the idempotency key already belongs to a different command.';
add('get',supplierConnection+'/models','Read the inventory for this exact credential and endpoint','SupplierConnectionInventory',null,'browser',setupAccess);
add('post',supplierConnection+'/models','Add manually supplied upstream IDs to the connection inventory','SupplierConnectionInventory',obj({models:str,operation:str},['models']),'browser',setupAccess);
add('post',supplierConnection+'/discover','Read the upstream model directory with this credential','SupplierConnectionInventory',obj({}),'browser',setupAccess);
add('post',supplierConnection+'/verify','Run a billable probe of a selected upstream model and operation','SupplierConnectionModel',obj({model_id:str,operation:str,allow_media:bool},['model_id','operation']),'browser',setupAccess);
const modelSetupStatus={type:'string',enum:['created','existing']};
const idsPerBatch = items=>({...array(items), minItems:1, maxItems:200});
schemas.SupplierModelDirectoryItem=obj({...schemas.OfficialModelReference.properties,adapter:str,operations:array(str),streaming_operations:array(str)},[...schemas.OfficialModelReference.required,'operations','streaming_operations']);
schemas.SupplierModelDirectoryResponse=obj({companies:array(obj({id:str,name:str,model_count:integer})),items:array(ref('SupplierModelDirectoryItem')),source:{const:'models.dev'},source_url:str});
const directory=add('get',setupBase+'supplier-model-directory','Browse the locally synchronized manufacturer directory','SupplierModelDirectoryResponse',null,'browser',setupAccess);
directory.parameters.push(query('q','Search by model, manufacturer, or known alias.'),{name:'provider',in:'query',required:false,schema:array(str),style:'form',explode:true,description:'Selected manufacturer IDs. Repeat for multiple manufacturers.'});
const supplierBatchRow=obj({model:str,adapter:str,operations:array(str),streaming_operations:{...array(str),description:"Optional subset of selected operations that this supplier supports in streaming mode."},reference_provider:str,reference_model:str},['model','adapter','operations']);
schemas.SupplierModelBatchResult=obj({connection_id:str,items:array(obj({model:str,adapter:str,id:str,status:modelSetupStatus}))});
const supplierBatch=add('post',setupBase+'supplier-model-batches','Save a supplier connection and its selected models together','SupplierModelBatchResult',obj({connection_id:str,name:str,base_url:str,api_key:{...str,writeOnly:true},adapter:str,expected_version:integer,models:idsPerBatch(supplierBatchRow)},['models']),'browser',setupAccess);
supplierBatch.description='Select an existing connection or supply a new supplier name, API base URL and key. Each model has its own upstream ID, protocol and capabilities. This operation uses the local reference directory and does not require upstream model discovery.';
schemas.PublicModelBatchResult=obj({items:array(obj({id:str,call_name:str,status:{enum:['created','existing','archived']}}))});
add('post',setupBase+'public-model-batches','Add public models by call name within the selected pool','PublicModelBatchResult',obj({pool_id:uuid,model_ids:idsPerBatch(str)},['model_ids']),'browser',setupAccess);
paths[setupBase+'providers'].get.parameters.push(
  {name:'sort',in:'query',required:false,schema:{type:'string',enum:['name','supplier_name','provider','model'],default:'name'}},
  {name:'direction',in:'query',required:false,schema:{type:'string',enum:['asc','desc'],default:'asc'}}
);
 const document={openapi:'3.1.0',info:{title:'TokenHub API',version:'0.1.0',description:'Actual new application contract. Direct API paths start /v1 or, for Gemini generation, /v1beta/models. Browser reverse proxy paths start /api/v1 and strip /api before Gin. Customer and staff use HttpOnly tokenhub_session; model clients use a brand-bound API key in the chosen protocol’s authentication header. All money/ATG amounts are exact decimal strings. MONEY denotes the independently configured global settlement currency; actual original-currency transfers and supplier reference, reported and statement costs remain separate. Per-payment currency quotes prefer the payment provider and fall back to the configured Frankfurter source. These quotes determine only the payable amount for that order; assets, supplier costs and cross-currency profit are never converted. Domain ownership, permission and business state are enforced server-side. This contract covers all model endpoints and core browser flows; operator commands use explicit request schemas derived from the actual typed workflows and reviewed technical DTOs.'},servers:[{url:'/',description:'API origin; browser proxy prefixes /api'}],paths,components:{securitySchemes:{BrowserSession:{type:'apiKey',in:'cookie',name:'tokenhub_session',description:'HttpOnly, SameSite=Lax, Secure in production. Staff and customer contexts have independent kinds and exact operator permissions.'},ModelKey:{type:'http',scheme:'bearer',bearerFormat:'TokenHub API Key'}},parameters:{IdempotencyKey:{name:'Idempotency-Key',in:'header',required:true,description:'A stable UUID generated for one browser action. Retry the same action with the same key; a new deliberate action uses a new UUID.',schema:uuid},CSRF:{name:'X-CSRF-Token',in:'header',required:true,description:'csrf_token from authenticated /v1/auth/me or login response; same-origin required for browser writes.',schema:str}},schemas}};
function validateRefs(value,location='$'){if(!value||typeof value!=='object')return;if(typeof value.$ref==='string'){if(!value.$ref.startsWith('#/'))throw new Error(`External reference at ${location}`);let current=document;for(const part of value.$ref.slice(2).split('/').map(v=>v.replace(/~1/g,'/').replace(/~0/g,'~'))){if(!current||!Object.prototype.hasOwnProperty.call(current,part))throw new Error(`Unresolved ${value.$ref} at ${location}`);current=current[part];}}for(const[k,v]of Object.entries(value))validateRefs(v,location+'.'+k)}
document.components.securitySchemes.PartnerKey = {type:'http',scheme:'bearer',description:'Long-lived credential scoped to the issuing operator and brand.'};
document.components.securitySchemes.MessagesKey = {type:'apiKey',in:'header',name:'X-Api-Key',description:'Brand-bound TokenHub API key for Anthropic Messages clients.'};
document.components.securitySchemes.GeminiKey = {type:'apiKey',in:'header',name:'x-goog-api-key',description:'Brand-bound TokenHub API key for Gemini clients.'};
document.components.securitySchemes.ElevenLabsKey = {type:'apiKey',in:'header',name:'xi-api-key',description:'Brand-bound TokenHub API key for ElevenLabs clients.'};
validateRefs(document);
for(const[url,methods]of Object.entries(paths)){
 if(/[?#]/.test(url))throw new Error('Query and fragment must not appear in OpenAPI path '+url);
 const names=[...url.matchAll(/\{([^}]+)\}/g)].map(match=>match[1]);
 for(const[method,operation]of Object.entries(methods)){
  const parameters=(operation.parameters||[]).filter(parameter=>!parameter.$ref),seen=new Set();
  for(const parameter of parameters){const key=parameter.in+':'+parameter.name;if(seen.has(key))throw new Error('Duplicate parameter '+key+' on '+method+' '+url);seen.add(key);if(parameter.in==='path'&&(!names.includes(parameter.name)||parameter.required!==true))throw new Error('Invalid path parameter '+parameter.name+' on '+method+' '+url)}
  for(const name of names)if(!parameters.some(parameter=>parameter.in==='path'&&parameter.name===name))throw new Error('Undocumented path parameter '+name+' on '+method+' '+url);
 }
}
const destination=path.join(root,'backend/openapi/tokenhub.json'),generated=JSON.stringify(document,null,2)+'\n';
if(process.argv.includes('--check')){if(!fs.existsSync(destination)||fs.readFileSync(destination,'utf8')!==generated){console.error('OpenAPI contract is missing or stale. Run node scripts/refactor-openapi.cjs and review the diff.');process.exitCode=1;}else console.log(`Verified ${Object.keys(paths).length} paths, ${Object.keys(schemas).length} schemas and all references`);}else{fs.writeFileSync(destination,generated);console.log(`Wrote ${Object.keys(paths).length} paths and ${Object.keys(schemas).length} schemas`);}
