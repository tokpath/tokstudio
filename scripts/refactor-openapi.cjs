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
const sources = new Map();
function loadBrowserModule(filename) {
  if (sources.has(filename)) return sources.get(filename);
  const source = fs.readFileSync(path.join(root, 'web/lib', filename), 'utf8');
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  });
  const module = { exports: {} };
  // Load local schema dependencies from source without bundling or executing Next.
  vm.runInNewContext(outputText, { module, exports: module.exports,
    require: key => key.startsWith('./') ? loadBrowserModule(key.slice(2)+'.ts') : req(key) });
  sources.set(filename,module.exports);
  return module.exports;
}
function browserResponseSchemas(filename, prefix='') {
  const module={exports:loadBrowserModule(filename)};
  return Object.fromEntries(Object.entries(module.exports)
    .filter(([name]) => name.endsWith('Schema') || name === 'Decimal' || name === 'SignedDecimal')
    .map(([name, contract]) => [prefix+name.replace(/Schema$/, ''), schema(contract)]));
}
const schemas = browserResponseSchemas('contracts.ts');
const requestCharge = schemas.Request.properties.components.items.properties;
requestCharge.price_component.description = 'For a fallback charge, the price component used to bill this measurement.';
requestCharge.price_label.description = 'Display label of the price component used for a fallback charge.';
requestCharge.price_basis.description = 'The rate used when there is no priced cache write lifetime for this measurement.';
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
  parameters: {type:'object',properties:{tools:array({type:'object',additionalProperties:true})},additionalProperties:true},
};
const playgroundRequired = ['key_id','model','capability'];
const playgroundInput = obj({
  ...playgroundFields, file:{type:'string',contentEncoding:'base64'}, filename:str,
}, playgroundRequired);
Object.assign(schemas,{LoginInput:obj({kind:{enum:['customer','staff']},email:{type:'string',format:'email'},password:str},['email','password']),RegistrationInput:obj({email:{type:'string',format:'email'},password:ref('NewPassword'),display_name:str,invite_code:{type:'string',pattern:'^([0-9A-Za-z]{6})?$',description:'Six digits/Latin letters; case-insensitive. Empty or omitted means brand-direct registration.'},next:{type:'string',maxLength:2048,description:'Optional browser continuation to /workspace/models, /workspace/buy or /workspace/playground. The verification email contains the code only; the browser retains the continuation independently from registration attribution.'}},['email','password','display_name']),KeyInput:obj({name:str,model_ids:{anyOf:[array(str),{type:'null'}]},budget:obj({limit_atg:{anyOf:[decimal,{type:'null'}]},period:{enum:['lifetime','month','quarter','year']},timezone:str},['limit_atg','period']),rate_limit_rpm:{type:['integer','null'],minimum:1},concurrency_limit:{type:['integer','null'],minimum:1},version:integer},['name','model_ids','budget','rate_limit_rpm','concurrency_limit']),ReferencePage:obj({items:array(obj({value:str,label:str,defaults:{type:'object',additionalProperties:true}},['value','label'])),next_cursor:str},['items']),InvoiceInput:obj({issuer_id:uuid,lines:array(obj({order_id:uuid})),details:obj({title:str,tax_id:str,email:{type:'string',format:'email'},address:str},['title','tax_id','email'])},['lines','details']),PlaygroundInput:playgroundInput,VersionInput:obj({version:integer})});
const paths={};const commonError={'400':'Invalid input or missing idempotency key','401':'Authentication required','403':'Wrong tenant, permission, origin, CSRF or frozen action','404':'Not found in authenticated scope','409':'Business state, configuration, version, or unknown outcome requires review','410':'Temporary result expired or unavailable','429':'Request budget, rate, or concurrency limit','503':'Dependency or verified route unavailable'};
const json=s=>({'application/json':{schema:typeof s==='string'?ref(s):s}}),query=(name,description)=>({name,in:'query',required:false,description,schema:str});
function add(method,url,summary,response,body,security='browser',extra={}){
 const [pathname,search='']=url.split('?');
 if(!(pathname==='/partner/v1'||pathname==='/admin/v1'||pathname.startsWith('/v1/')||pathname.startsWith('/v1beta/models/'))||url.includes('#')||url.split('?').length>2)throw new Error('Invalid API operation URL '+url);
 const writes=!['get','head'].includes(method),parameters=[];
 for(const m of pathname.matchAll(/\{([^}]+)\}/g))parameters.push({name:m[1],in:'path',required:true,schema:str});
 for(const[name,value]of new URLSearchParams(search))parameters.push({name,in:'query',required:false,description:name==='target_operator_id'?'Exact selected operator target. Omission selects the current operator only where its domain authority permits; it never grants membership or access to the target workspace.':'Workflow query parameter.',schema:name.endsWith('_id')?uuid:/^\{[^}]+\}$/.test(value)?str:{type:'string',enum:[value]}});
 if(writes&&security!=='webhook'){parameters.push({$ref:'#/components/parameters/IdempotencyKey'});if(security==='browser')parameters.push({$ref:'#/components/parameters/CSRF'})}
 const operation={operationId:method+'_'+pathname.replace(/[^a-zA-Z0-9]+/g,'_'),summary,tags:[security==='model'?'Model API':pathname.includes('/operators/')?'Operator browser API':pathname.includes('/auth/')?'Authentication':'Customer browser API'],security:security==='public'?[]:security==='model'?[{ModelKey:[]}]:security==='webhook'?[]:[{BrowserSession:[]}],parameters,responses:{'200':{description:'Successful response',content:json(response||'CommandResult')},...Object.fromEntries(Object.entries(commonError).map(([status,description])=>[status,{description,content:json('APIError')}]))},...extra};
 if(body)operation.requestBody={required:true,content:json(body)};paths[pathname]??={};paths[pathname][method]=operation;return operation;
}
const timestamp={type:'string',format:'date-time'};
Object.assign(schemas,browserResponseSchemas('atg.ts','ATG'));
require('../backend/openapi/atg-contract.cjs')({add,schemas,obj,ref,array,str,bool,uuid,integer,timestamp,decimal,query});
add('get','/v1/public/context','Resolve brand, actual merchant, inherited theme and business availability','PublicContext',null,'public',{parameters:[query('invite_code','Optional explicit invitation; invalid invitation is not silently discarded.')]});
const publicModels=add('get','/v1/public/models','Available models in the current brand and operator context',collection('Model'),null,'public');
publicModels.parameters.push(query('featured','Set to 1 to request featured models.'));
const comparison=add('get','/v1/public/model-comparison','Compare one call name across available pools',collection('Model'),null,'public');
comparison.parameters.push({...query('model','Exact call name'),required:true});
add('post','/v1/auth/casdoor/start','Start browser-bound Casdoor sign-in',obj({url:str}),obj({kind:{enum:['staff','customer']},invitation:{...str,writeOnly:true},invite_code:str,next:str},['kind']),'public');
for (const [step,fields] of [['callback',['state','code','error']],['finish',['ticket']]]) {
  const op=add('get','/v1/auth/casdoor/'+step,'Casdoor single-use '+step,null,null,'public');
  op.parameters=fields.map(name=>query(name,'Ephemeral authentication parameter.'));
  delete op.responses['200'];
  op.responses['303']={description:'Continue on the initiating brand host or return to login.',headers:{Location:{schema:str}}};
}
add('post','/v1/auth/casdoor/email','Send a registration code or an existing storefront account link code after Casdoor sign-in','CasdoorEmail',obj({email:{type:'string',format:'email'}}),'public');
add('post','/v1/auth/casdoor/link','Confirm the original storefront email and link the existing customer to the pending Casdoor identity','Session',obj({verification_id:uuid,code:ref('EmailVerificationCode')}),'public');
add('get','/v1/auth/casdoor/staff-link','Read the pending staff identity for this browser on the management host','CasdoorStaffLink',null,'public');
add('post','/v1/auth/casdoor/staff-link','Link an active legacy staff account once using its existing password and the browser-bound Casdoor identity','Session',obj({link_id:{...str,pattern:'^[a-f0-9]{64}$'},email:{...str,format:'email'},password:{...str,writeOnly:true}}),'public');
add('post','/v1/auth/casdoor/register','Confirm email and operator for the browser-bound Casdoor identity','Session',obj({registration_id:uuid,code:ref('EmailVerificationCode'),display_name:str,operator_id:uuid,invite_code:str},['registration_id','code','display_name','operator_id']),'public');
for(const [action,body] of [['start',obj({invite_code:str,next:str},[])],['test',obj({ticket:str})],['finish',obj({code:str,state:str})]]){
  add('post','/v1/auth/google/'+action,'Google sign-in '+action,action==='finish'?{anyOf:[ref('LoginResult'),obj({kind:{const:'google_test'},message:str})]}:obj({url:str}),body,'public');
}
const publicLogo=add('get','/v1/branding/assets/{id}/content','Read the current brand or channel logo without exposing private object storage',{},null,'public');
publicLogo.parameters.push({name:'operator_id',in:'query',required:false,schema:uuid,description:'The actual channel operator within the resolved brand; omission selects the brand owner.'});
publicLogo.responses['200'].content=Object.fromEntries(['image/png','image/jpeg','image/webp'].map(type=>[type,{schema:{type:'string',contentEncoding:'binary'}}]));
const ownLogo=add('get','/v1/operators/{operatorId}/branding/assets/{id}/content','Read the published logo for an authenticated member of this workspace',{},null,'browser',{description:'Requires an active staff membership in the exact workspace, including read-only staff. Does not grant appearance editing or access to another operator. Supports OEM and channel headers on a shared login hostname.'});ownLogo.responses['200'].content=publicLogo.responses['200'].content;
add('post','/v1/auth/locale','Remember the signed-in customer or staff member’s display language',obj({locale:{enum:['zh','en','ja','ru','hi','ms','th']}}),obj({locale:{enum:['zh','en','ja','ru','hi','ms','th']}}));
add('post','/v1/auth/login','Detect the authenticated account; choose a workspace only if both credentials match','LoginResult','LoginInput','public');add('get','/v1/auth/me','Current independent customer or staff permission context','Session',null,'public');add('post','/v1/auth/staff-password','Change staff password and revoke other sessions','CommandResult',obj({current_password:str,new_password:ref('NewPassword')}));add('post','/v1/auth/logout','Revoke current browser session','CommandResult',obj({}));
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
add('get','/v1/me/credits','Available, held, ordinary, external and commission ATG','Credits');
for(const [r,n] of [['models','Model'],['keys','Key'],['requests','Request'],['notifications','Notification']]){
 const result=collection(n);
 if(r==='requests')result.properties.totals=obj({requests:integer,failed:integer,charged_atg:decimal});
 const op=add('get','/v1/me/'+r,'Authenticated own '+r,result);
 if(r==='requests')op.parameters.push(
   {...query('key_id','Own model Key.'),schema:uuid},query('model','Model name.'),
   {...query('from','Inclusive start.'),schema:timestamp},{...query('until','Exclusive end.'),schema:timestamp},
   {...query('status','Request state.'),schema:{enum:['pending','completed','failed']}},
   {...query('charge','Charging state.'),schema:{enum:['charged','uncharged','corrected']}},
   {...query('overview','Overview totals.'),schema:{enum:['1']}});
 if (['requests','notifications'].includes(r))op.parameters.push(query('cursor','Opaque next_cursor'),query('q','Bounded search.'));
}
add('get','/v1/me/referrals','Own invitation and two-hop qualification facts','Referral');add('post','/v1/me/keys','Create API key; the initial response contains the full secret','KeySecret','KeyInput');add('get','/v1/me/keys/{id}/secret','Read the stored API key so its owner can copy it again','KeyReveal');add('patch','/v1/me/keys/{id}','Change API key configuration; current budget usage is retained','Key','KeyInput');for(const action of['enable','disable','reset'])add('post',`/v1/me/keys/{id}/${action}`,action+' API key; already admitted requests keep settlement',action==='reset'?'KeySecret':'CommandResult','VersionInput');add('delete','/v1/me/keys/{id}','Delete API key without deleting financial history','CommandResult','VersionInput');
add('get','/v1/me/requests/{id}','Own usage, metering evidence, price components and final charge','Request');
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
previewFields.tool_calls=array(obj({id:str,name:str,arguments:str},['name','arguments']));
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
add('post','/v1/me/notifications/read-all','Mark every unread notice addressed to the signed-in customer as read','CommandResult',obj({}));add('post','/v1/me/notifications/{id}/read','Persist actual read evidence','CommandResult',obj({}));add('post','/v1/me/invoices','Invoice completed purchases once at their full paid amounts','CommandResult','InvoiceInput');add('post','/v1/me/invoices/{id}/replacement','Request replacement for the same orders on the voided original invoice','CommandResult',obj({details:schemas.InvoiceInput.properties.details},['details']));add('get','/v1/me/invoices/{id}/files','Read own application details, purchase orders and available private invoice files','InvoiceFiles');const file=add('get','/v1/me/invoices/{id}/files/{fileID}','Download authorized private invoice file',{});file.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}};add('post','/v1/me/account/email-changes','Begin verified email change','CommandResult',obj({current_password:str,new_email:{type:'string',format:'email'}}));add('get','/v1/me/account/closure','Read all real closure requirements',{});add('post','/v1/me/account/lifecycle/{action}','stop/resume/begin-close/complete-close with explicit customer evidence','CommandResult',obj({version:integer,evidence:str,waiver_evidence:str},['version']));add('post','/v1/me/account/waive-credits','Explicit ATG waiver only during closing; commission must be handled separately','CommandResult',obj({waiver_evidence:str,version:integer}));
const workspace=add('get','/v1/me/{resource}/workspace','Own account, credit sources or invoice workspace','ResourcePage');
workspace.parameters[0].schema={enum:['invoices','credit-sources','account']};
workspace.parameters.push(query('cursor','Opaque next_cursor'),query('q','Server-side search'),
 {...query('wallet','Credit movements by balance.'),schema:{enum:['ordinary_atg','external_atg']}},
 {...query('direction','Credit movement sign.'),schema:{enum:['in','out']}},
 {...query('record','Exact credit movement ID.'),schema:uuid});
const referenceKinds=['branding-brands','models','scope-subjects','customers','credentials','supplier-models','cost-suppliers','cost-models','buyers','suppliers','recipients','contracts','routes','invoice-orders','official-models'];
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
  routing_version:integer,route_strategy:{enum:['priority','lowest_latency']},route_bindings:array(ref('RouteBindingInput')),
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
for(const kind of ['customer']){const op=add('get',`/v1/operators/{operatorId}/${kind}-context/{id}`,'Exact permission-scoped '+kind+' workspace','OperatorContext');op.parameters.push(query('section','One returned section to paginate'+(kind==='customer'?' or filter. Required with cursor or filters.':'')),query('cursor','Previous next_cursor for this section with the same filters'));if(kind==='customer')op.parameters.push(query('q','Case-insensitive literal search of visible section fields, up to 200 characters'),query('status','Status value offered by the section'),query('unit','Asset unit offered by the assets section'),{...query('from','Inclusive lower bound on the section date'),schema:{type:'string',format:'date-time'}},{...query('to','Exclusive upper bound on the section date'),schema:{type:'string',format:'date-time'}});}
const contractFile=add('get','/v1/operators/{operatorId}/contracts/{id}/content','Download a private cooperation contract visible to this supplier or associated buyer',{});contractFile.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}};
const evidenceFile=add('get','/v1/operators/{operatorId}/evidence/{id}/content','Download an uploaded payment receipt belonging to this operator',{},null,'browser',{'x-required-permission':'payments.manage'});
evidenceFile.parameters.find(param=>param.name==='id').schema=uuid;
evidenceFile.responses['200'].content=Object.fromEntries(['application/pdf','image/png','image/jpeg'].map(type=>[type,{schema:{type:'string',contentEncoding:'binary'}}]));
const resources=['overview','customers','pricing','ledger','operators','contracts','procurement-invoices','takeovers','exits','branding','domains','channel-themes','staff','restrictions','notifications','business-status','invoices','reports','exports','providers','catalog','routes','requests','jobs','mail','bifrost','supplier-costs'];
for(const resource of resources){const op=add('get',`/v1/operators/{operatorId}/${resource}`,'Read exact operator '+resource+' workspace','ResourcePage');op.description='Requires authenticated staff membership and the domain permission for this exact operator. Allowed operations, explicit typed fields and row actions are returned by the workspace; no generic writable table API exists.';op.parameters.push(query('cursor','Opaque page cursor'),query('q','Server-side search only when the response declares search_supported; matching occurs within the authorized scope before pagination.'),query('status','Exact business status only when the response declares status_supported; applied in the authorized scope before pagination.'),query('view','Only workspace-provided view values are accepted.'))}
const requestReview = paths['/v1/operators/{operatorId}/requests'].get;
paths['/v1/operators/{operatorId}/overview'].get.description += ' A reports.summary grant permits only active customer and listed pool counts. Pending business counts in the full overview follow the permissions of their source resource.';
const auditCursor = query('cursor', 'Use next_cursor from the same staff identity, operator and exact filters.');
const auditSupplier = { ...query('supplier', 'Exact supplier provider ID, up to 128 bytes.'), schema: { ...str, maxLength: 128 } };
const auditCurrency = { ...str, pattern: '^[A-Z]{2,12}$' };
requestReview['x-required-permission'] = 'platform.manage';
requestReview.description='Platform-wide call status and ATG charges. A charge correction returns ATG, requires payments.manage and does not alter purchase commissions or KOL qualification.';
requestReview.parameters = [
 ...requestReview.parameters.filter(p=>p.in==='path'), auditCursor,
 {...query('view','Call records.'),schema:{enum:['requests']}},
 {...query('status','Filter by request or metering state.'),schema:{enum:['accepted','executing','submitted','awaiting_usage','completed','failed','free','cancelled','metering_exception','estimated_usage','usage_unavailable','partial_usage','billed_failure']}},
 query('model','Filter on the public call name.'),
 {...query('record','Exact request ID, also resolves earlier months.'),schema:uuid},
 {...query('q','Same exact UUID lookup as record when record is omitted.'),schema:uuid},
 {...query('from','Inclusive start within one UTC calendar month of to.'),schema:timestamp},
 {...query('to','Exclusive end of time range.'),schema:timestamp},
];

const supplierStatements = paths['/v1/operators/{operatorId}/supplier-costs'].get;
supplierStatements['x-required-permission'] = 'platform.manage';
supplierStatements.description='Manual supplier costs in their original currency and service period. These records are optional and independent of request billing and routing.';
supplierStatements.parameters=supplierStatements.parameters.filter(p=>p.in==='path').concat(auditCursor,
 {...query('record','Exact statement ID, independent of period.'),schema:uuid},auditSupplier,
 {...query('from','Inclusive start.'),schema:timestamp},{...query('to','Exclusive end.'),schema:timestamp},
 {...query('basis','Select bills by the last service instant before the exclusive period end.'),schema:{enum:['service']}},
 {...query('currency','Original currency.'),schema:auditCurrency});
paths['/v1/operators/{operatorId}/mail'].get.description='Platform or OEM only. Channels automatically use their brand’s email service and have no mail workspace.';
const invitation=add('get','/v1/operators/{operatorId}/customer-invitation','Read this channel\'s permanent customer invite code and its own verified brand registration URL','ChannelInvitation');invitation['x-required-permission']='customers.read';
const calls=add('get','/v1/operators/{operatorId}/reports/calls','Own customer calls, newest first. A record lookup includes retail billing details.','OperatorCalls');
calls['x-required-permission']='customers.read|payments.manage';
calls.description='OEM and channel only. Queries are scoped to the operator ID recorded on the request. The time window covers the last calendar month. An exact model request ID can look up older records.';
for(const [key,help] of Object.entries({customer:"Customer ID",key:"Key name, prefix or ID",key_id:"Exact key ID",pool:"Pool name or ID",pool_id:"Exact pool ID",model:"Model ID or call name",source:"api or playground",status:"Request status or metering category",q:"Model request ID",record:"Single record with pricing components",from:"Inclusive RFC3339 timestamp",to:"Exclusive RFC3339 timestamp",cursor:"Signed pagination cursor"}))calls.parameters.push(query(key,help));
const supplierQuality=add('get','/v1/operators/{operatorId}/reports/supplier-quality','Compare real upstream attempts by connection, route, model, operation and streaming mode','SupplierQuality');
supplierQuality['x-required-permission']='catalog.manage';
supplierQuality.description='Platform only. Rolling window by request acceptance, with individual attempted routes including retries. Duration percentiles are milliseconds. Missing measurements are null. No active supplier calls.';
supplierQuality.parameters.push({...query('period','Rolling observation window.'),schema:{type:'string',enum:['24h','7d','30d'],default:'7d'}});
const financeReport=add('get','/v1/operators/{operatorId}/reports/financial','Activity and original-currency movements for 1–366 days','FinancialReport',null,'browser',{parameters:[{name:'operatorId',in:'path',required:true,schema:str},{name:'from',in:'query',required:true,schema:{type:'string',format:'date-time'}},{name:'to',in:'query',required:true,schema:{type:'string',format:'date-time'}}]});
financeReport.parameters.push(
 {...query('subject_id','Limit to one authorized operator.'),schema:uuid},
 query('pool_id','Filter calls by pool ID.'),query('model_id','Filter calls by public model ID.'),
 {...query('currency','Filter movements by original currency.'),schema:auditCurrency},
 query('provider','Registered supplier costs only.'),{...query('offset','Start of next movement page.'),schema:integer});
const exportFile=add('get','/v1/operators/{operatorId}/exports/{id}/download','Download own private expiring CSV; financial files additionally require reports.view',{});exportFile.responses['200'].content={'text/csv':{schema:{type:'string'}}};exportFile['x-required-permission']='reports.export';
for (const [path, summary, parameters] of [
  ['/v1/me/statement', 'Download the signed-in customer’s ledger statement for up to 366 days', [query('from','Inclusive RFC 3339 timestamp'),query('to','Exclusive RFC 3339 timestamp')]],
]) {
  const voucher = add('get', path, summary, {}, null, 'browser', {parameters});
  voucher.responses['200'].content = {'text/csv':{schema:{type:'string'}}};
}
const modelBodies={chat:{model:str,messages:array({type:'object',additionalProperties:true}),stream:bool,max_completion_tokens:integer,tools:array({type:'object',additionalProperties:true})},responses:{model:str,input:{},stream:bool,max_output_tokens:integer},embeddings:{model:str,input:{anyOf:[str,array(str)]},encoding_format:{enum:['float','base64']}},image:{model:str,prompt:str,n:{type:'integer',minimum:1,maximum:10},size:str,quality:str,response_format:str,stream:bool,partial_images:integer},speech:{model:str,input:str,voice:str,response_format:str,stream:bool},transcription:{model:str,file:{type:'string',contentEncoding:'binary'},language:str,response_format:str},video:{model:str,prompt:str,seconds:str,size:str}};
for(const[url,kind,required]of[['chat/completions','chat',['model','messages']],['responses','responses',['model','input']],['embeddings','embeddings',['model','input']],['images/generations','image',['model','prompt']],['audio/speech','speech',['model','input','voice']],['audio/transcriptions','transcription',['model','file']],['videos','video',['model','prompt']]]){const s=obj(modelBodies[kind],required);s.additionalProperties=true;const op=add('post','/v1/'+url,'Execute verified '+kind+' capability',{},s,'model');op.description='OpenAI-shaped call for a capability this public model offers. Matching protocols preserve the payload apart from model and connection settings. Bifrost translates compatible requests automatically. Unsupported conversions fail before dispatch. Brand-bound Bearer API Key. Optional stable Idempotency-Key up to 150 characters: retrying identical content reuses one admitted request and charge; different content conflicts. No key means a new request. Billing uses reported counters, confirmed deliveries or a partial estimate for successful responses. Failure without usage releases the hold. Disconnecting stops response delivery. An admitted call continues until its usage is verified or the processing deadline is reached. Stream errors after headers are emitted as SSE error events. Temporary result retention is bounded.';op.parameters=op.parameters.map(x=>x.$ref?.endsWith('IdempotencyKey')?{name:'Idempotency-Key',in:'header',required:false,schema:{type:'string',maxLength:150}}:x);op.responses['200'].headers={'X-TokenHub-Request-ID':{description:'Platform request ID used by the customer usage and billing records.',schema:uuid}};op.responses['200'].content={'application/json':{schema:{}},'text/event-stream':{schema:{type:'string'},example:'data: {"choices":[{"delta":{"content":"..."}}]}\n\ndata: [DONE]\n\n'}};if(['speech','video'].includes(kind))op.responses['200'].content['application/octet-stream']={schema:{type:'string',contentEncoding:'binary'}};if(kind==='video')op.responses['202']={description:'One durable asynchronous task, never fabricated completed usage',content:json(obj({id:str,object:{const:'video'},status:str,model:str,created_at:integer,delivered_at:{anyOf:[timestamp,{type:'null'}]}}))};if(['transcription','video'].includes(kind))op.requestBody.content['multipart/form-data']={schema:s}}

const chat=paths['/v1/chat/completions'].post;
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
const inlineData = obj({mimeType:str,data:{...str,contentEncoding:'base64'}});
const geminiPart = {type:'object',properties:{text:str,inlineData,fileData:obj({mimeType:str,fileUri:str}),thought:bool,
  functionCall:{type:'object'},functionResponse:{type:'object'}},additionalProperties:true};
const geminiContent = obj({role:{enum:['user','model']},parts:array(geminiPart)},['parts']);
const geminiResponse = {...obj({candidates:array({...obj({content:geminiContent,finishReason:str,index:integer},[]),additionalProperties:true}),usageMetadata:{type:'object'}},[]),additionalProperties:true};
for (const method of ['generateContent','streamGenerateContent']) {
 const stream = method === 'streamGenerateContent';
 const modalities = stream ? ['TEXT'] : ['TEXT','IMAGE'];
 const generationConfig = {...obj({maxOutputTokens:integer,temperature:{type:'number'},topP:{type:'number'},stopSequences:array(str),
  candidateCount:integer,responseMimeType:str,responseModalities:array({type:'string',enum:modalities})},[]),additionalProperties:true};
 const geminiBody = {...obj({contents:array(geminiContent),systemInstruction:obj({parts:array(geminiText)},['parts']),
  generationConfig,tools:array({type:'object'}),toolConfig:{type:'object'}},['contents']),additionalProperties:true};
 const op = add('post','/v1beta/models/{model}:'+method,stream?'Generate text using the Gemini API (SSE)':'Generate text or generate and edit images using the Gemini API',geminiResponse,geminiBody,'model');
 op.security = [{GeminiKey:[]}];
 op.description = 'Supply the public model ID in the URL and the model key in x-goog-api-key. Match a published capability, protocol and transport together.'+
   (stream?' Use alt=sse for chat.':' For image-only models, request IMAGE output and include an image part with its MIME type for editing. Only use capabilities present in the directory.');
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
add('get','/v1/videos/{id}','Query own original asynchronous task without resubmission',obj({id:str,object:{const:'video'},status:str,model:str,created_at:integer,delivered_at:{anyOf:[timestamp,{type:'null'}]},reason:str},['id','object','status','model','created_at']),null,'model');const download=add('get','/v1/videos/{id}/content','Download own completed private temporary video',{},null,'model');download.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}};
paths['/v1/operators/{operatorId}/takeovers'].get.responses['200'].content=json('Takeovers');
 require(path.join(root,'backend/openapi/operator-inputs.cjs'))({root,schemas,paths,add,obj,str,bool,integer,uuid,decimal,priceDecimal,ref,array,json});
paths['/v1/operators/{operatorId}/pricing'].get.description += ' Model rows expose can_edit_billing, current_billing, and billing (the profile being prepared). A pending billing and pricing publication appears as model_pricing. Its price books share a change_id. The operator sees only its own retail and direct supply price books. For platform staff with pricing and catalog permissions, values.billing_effective_at_required is true when the model is enabled or any operator has an enabled listing.';
paths['/v1/operators/{operatorId}/pricing'].post.description+=' Only the platform can publish a shared service price or adjust a pool multiplier. Other operators may list or authorize eligible pools within their granted scope.';
for (const pathname of ['/v1/auth/login', '/v1/auth/email/continue', '/v1/auth/registrations', '/v1/auth/registrations/resend', '/v1/auth/verify', '/v1/auth/password-resets', '/v1/auth/password-resets/resend', '/v1/auth/password-resets/complete', '/v1/auth/staff-password', '/v1/auth/staff-invitations/accept', '/v1/me/account/email-changes', '/v1/operators/{operatorId}/staff', '/v1/operators/{operatorId}/operators/{id}/invite_owner', '/v1/operators/{operatorId}/mail/test']) {
  paths[pathname].post.responses['503'].description += '. temporary_storage_unavailable indicates that the short-lived authentication store cannot be reached.';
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
add('post',setupBase+'catalog/{id}/availability','Open a routed model for use or close it without archiving', 'CommandResult', obj({
  enabled:bool,expected_version:{...integer,description:'Current version of the public model, not the archive version.'},
},['enabled','expected_version']),'browser',setupAccess);
const poolName={...str,minLength:1,maxLength:200};
const poolDescription={...str,maxLength:1000,description:'Plain text displayed to customers when selecting a pool. An empty string clears it.'};
add('post',poolsPath,'Create or edit a pool’s name and description','ModelPool',obj({
  id:uuid,name:poolName,description:poolDescription,group_name:{...str,maxLength:80},
  rename_group:{type:'boolean',default:false,description:'Rename the existing group for every member pool. Requires an existing pool and an unused, nonempty group_name. By default only this pool moves.'},
  forwarding:{enum:['auto','direct','standard'],deprecated:true,description:'Compatibility only. The effective policy is auto.'},expected_version:integer,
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
 const document={openapi:'3.1.0',info:{title:'TokenHub API',version:'0.1.0',description:'Model clients use a model Key under /v1 or /v1beta. Direct platform channels use their management Key at /api/partner/v1. The browser proxy strips /api for session operations. Monetary amounts and ATG quantities are exact decimal strings. USD 1 represents 100 ATG. The payment currency, exchange rate, marginal tiers and any KOL concession are locked at purchase. Model usage consumes ATG at the platform price and never debits operator inventory again. Domain ownership, permission and business state are enforced server-side. This contract covers all model endpoints and core browser flows; operator commands use explicit request schemas derived from the actual typed workflows and reviewed technical DTOs.'},servers:[{url:'/',description:'API origin; browser proxy prefixes /api'}],paths,components:{securitySchemes:{BrowserSession:{type:'apiKey',in:'cookie',name:'tokenhub_session',description:'HttpOnly, SameSite=Lax, Secure in production. Staff and customer contexts have independent kinds and exact operator permissions.'},ModelKey:{type:'http',scheme:'bearer',bearerFormat:'TokenHub API Key'}},parameters:{IdempotencyKey:{name:'Idempotency-Key',in:'header',required:true,description:'A stable UUID generated for one browser action. Retry the same action with the same key; a new deliberate action uses a new UUID.',schema:uuid},CSRF:{name:'X-CSRF-Token',in:'header',required:true,description:'csrf_token from authenticated /v1/auth/me or login response; same-origin required for browser writes.',schema:str}},schemas}};
function validateRefs(value,location='$'){if(!value||typeof value!=='object')return;if(typeof value.$ref==='string'){if(!value.$ref.startsWith('#/'))throw new Error(`External reference at ${location}`);let current=document;for(const part of value.$ref.slice(2).split('/').map(v=>v.replace(/~1/g,'/').replace(/~0/g,'~'))){if(!current||!Object.prototype.hasOwnProperty.call(current,part))throw new Error(`Unresolved ${value.$ref} at ${location}`);current=current[part];}}for(const[k,v]of Object.entries(value))validateRefs(v,location+'.'+k)}
document.components.securitySchemes.KVoucherSignature = {type:'apiKey',in:'header',name:'X-KVoucher-Signature',description:'sha256=<hex HMAC-SHA256 of the original request body using the operator webhook signing key derived from its secret>.'};
document.components.securitySchemes.PartnerKey = {type:'http',scheme:'bearer',description:'Long-lived credential scoped to the issuing operator and brand.'};
document.components.securitySchemes.MessagesKey = {type:'apiKey',in:'header',name:'X-Api-Key',description:'Brand-bound TokenHub API key for Anthropic Messages clients.'};
document.components.securitySchemes.GeminiKey = {type:'apiKey',in:'header',name:'x-goog-api-key',description:'Brand-bound TokenHub API key for Gemini clients.'};
document.components.securitySchemes.ElevenLabsKey = {type:'apiKey',in:'header',name:'xi-api-key',description:'Brand-bound TokenHub API key for ElevenLabs clients.'};
const adminMethods = require('../backend/openapi/operations-contract.cjs')({document,add,schemas,obj,ref,array,str,bool,uuid,integer,timestamp,query});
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
// Keep the hand-written task labels, derive their method links from the
// same stable ranges that drive permission selection and API discovery.
const handbookPath = path.join(root,'docs/product-spec/TokenHub平台运营API接入手册-v1.md');
const handbook = fs.readFileSync(handbookPath, 'utf8');
const indexed = new Set();
const publishedHandbook = handbook.replace(
  /^(\| [^|\n]+ <!-- (M\d{3})-(M\d{3}) --> \|) [^|\n]* \|$/gm,
  (_, label, first, last) => {
    const rows = adminMethods.filter(m => m.id >= first && m.id <= last);
    if (!rows.length || rows[0].id !== first || rows.at(-1).id !== last) throw Error('Unknown operation index range ' + first + '-' + last);
    for (const row of rows) {
      if (indexed.has(row.id)) throw Error('Duplicate operation in handbook ' + row.method);
      indexed.add(row.id);
    }
    return label + ' ' + rows.map(m => '`' + m.method + '`').join(' · ') + ' |';
  },
);
for (const row of adminMethods) {
  if (!indexed.has(row.id)) throw Error('Missing operation in handbook ' + row.method);
}
if (handbook !== publishedHandbook) {
  if (process.argv.includes('--check')) throw Error('Stale operations handbook. Run node scripts/refactor-openapi.cjs');
  fs.writeFileSync(handbookPath, publishedHandbook);
}
const destination=path.join(root,'backend/openapi/tokenhub.json'),generated=JSON.stringify(document,null,2)+'\n';
if(process.argv.includes('--check')){if(!fs.existsSync(destination)||fs.readFileSync(destination,'utf8')!==generated){console.error('OpenAPI contract is missing or stale. Run node scripts/refactor-openapi.cjs and review the diff.');process.exitCode=1;}else console.log(`Verified ${Object.keys(paths).length} paths, ${Object.keys(schemas).length} schemas and all references`);}else{fs.writeFileSync(destination,generated);console.log(`Wrote ${Object.keys(paths).length} paths and ${Object.keys(schemas).length} schemas`);}
