// The operator RPC and the three model-key reads share public models and metering fields.
module.exports = function addPartnerContract({add, schemas, obj, ref, array, str, bool, uuid, integer, timestamp, decimal, priceDecimal}) {
  const nullable = schema => ({anyOf: [schema, {type: 'null'}]});
  const enumeration = (...values) => ({type: 'string', enum: values});
  const page = {limit: {type: 'integer', minimum: 1, maximum: 100, default: 50}, cursor: str};
  const interval = {from: timestamp, to: timestamp};
  const queryParams = fields => Object.entries(fields).map(([name, schema]) => ({name, in: 'query', required: false, schema}));
  const resultPage = item => obj({items: array(item), next_cursor: nullable(str)});
  const userId = {...str, minLength: 1, maxLength: 128};
  const email = {type: 'string', format: 'email'};
  const select = (properties = {}, required = []) => ({
    ...obj({customer_id: uuid, external_user_id: userId, ...properties}, required),
    oneOf: [{required: ['customer_id']}, {required: ['external_user_id']}],
  });
  const dictionary = {type: 'object', additionalProperties: str};
  schemas.OpenModelCapability = obj({
    capability: str, protocol: enumeration('openai','anthropic','gemini','elevenlabs'), method: enumeration('GET','POST'),
    path: str, transports: {...array(enumeration('sync','sse','ws','async','batch')), minItems: 1},
    auth_header: str, auth_scheme: enumeration('bearer','raw'), headers: dictionary, query: dictionary,
  });
  const capabilities = array(ref('OpenModelCapability'));
  const model = {id: str, object: {const: 'model'}, owned_by: str};
  const simple = obj({object: {const: 'list'}, data: array(obj(model))});
  const price = obj({component: str, label: str, amount_atg: priceDecimal, per: priceDecimal, unit: str, workday_windows: array(obj({start:str,end:str,multiplier:priceDecimal,amount_atg:priceDecimal},['start','end','amount_atg'])), context_tiers: array(obj({above_input_tokens:{type:'integer',minimum:1,maximum:Number.MAX_SAFE_INTEGER},amount_atg:priceDecimal},['above_input_tokens','amount_atg']))},
    ['component','amount_atg','per','unit']);
  const rich = obj({object: {const: 'list'}, data: array(obj({...model, name: str, capabilities, prices: array(price)})),
    as_of: timestamp, next_cursor: nullable(str)});
  add('get','/v1/models','Read the models permitted for the current model key',{oneOf: [simple, rich]},null,'model',{
    parameters: queryParams({view: enumeration('detail'), ...page}),
    description: 'Without query parameters this is the unpaginated model ID list. With view=detail, pages expose callable endpoints and current retail prices.',
  });
  add('get','/v1/balance','Read the account and current model key’s spendable ATG',
    obj({account_available_atg: decimal, key_available_atg: decimal, as_of: timestamp}),null,'model');
  const measurement = obj({component: str, unit: str, quantity: nullable(priceDecimal)});
  const usage = {
    model_request_id: uuid, model_id: str, operation: str, status: str, accepted_at: timestamp,
    completed_at: nullable(timestamp), charged_atg: nullable(decimal), corrected_charged_atg: nullable(decimal),
    net_charged_atg: nullable(decimal), measurements: nullable(array(measurement)),
  };
  schemas.OpenKeyUsage = obj(usage);
  add('get','/v1/usage','Read usage and settlement of the current logical model key',resultPage(ref('OpenKeyUsage')),null,'model',{
    parameters: queryParams({...interval, ...page}),
    description: 'Accepted time in [from,to) within the latest UTC calendar month. Pagination preserves the first page’s time window.',
  });

  const createCustomer = obj({external_user_id: userId, display_name: userId, email}, ['external_user_id']);
  schemas.PartnerCustomer = obj({customer_id: uuid, external_user_id: nullable(userId), display_name: str,
    email: nullable(email), email_verified: bool, status: enumeration('active','stopped','closing','closed'), created_at: timestamp});
  const customer = ref('PartnerCustomer');
  const created = obj({customer, created: bool});
  const period = enumeration('lifetime','month','quarter','year');
  const budgetFields = {limit_atg: nullable(decimal), period, timezone: str};
  const keyPolicy = {model_ids: nullable({...array(str), uniqueItems: true}), rate_limit_rpm: nullable({type:'integer',minimum:1}),
    concurrency_limit: nullable({type:'integer',minimum:1})};
  const keyFields = {id: uuid, name: str, status: enumeration('active','disabled'), ...keyPolicy,
    budget: obj({...budgetFields, spent_atg: decimal, held_atg: decimal, overage_atg: decimal, window_start: timestamp, window_end: nullable(timestamp)}),
    version: integer, created_at: timestamp};
  schemas.PartnerModelKey = obj(keyFields);
  const key = ref('PartnerModelKey');
  const issued = obj({key, secret: nullable(str)});
  const keySelect = select({key_id: uuid}, ['key_id']);
  const walletBalance = {balance_atg: decimal, held_atg: decimal, available_atg: decimal};
  schemas.PartnerWalletEntry = obj({entry_id: uuid, customer_id: uuid, transaction_id: nullable(str), type: str, source: str,
    reason: nullable(str), model_request_id: nullable(uuid), amount_atg: ref('SignedLedgerDecimal'), created_at: timestamp, after: obj(walletBalance)});
  const entry = ref('PartnerWalletEntry');
  const walletChange = select({transaction_id: userId, amount_atg: decimal}, ['transaction_id','amount_atg']);
  const failure = obj({code: str, message: str, retryable: bool, details: {type: 'object'}}, ['code','message','retryable']);
  const methods = {
    'model.list': [obj(page, []), obj({api_origin: nullable({type: 'string', format:'uri'}), as_of: timestamp,
      catalog_status: enumeration('ready','business_closed','endpoint_unavailable'),
      items: array(obj({model_id: str, name: str, capabilities})), next_cursor: nullable(str)})],
    'customer.create': [createCustomer, created],
    'customer.batchCreate': [obj({items: {...array(createCustomer), minItems:1, maxItems:100}}), obj({items: array({
      oneOf:[obj({index:integer, result:created}), obj({index:integer, error:failure})]})})],
    'customer.get': [select(), obj({customer})],
    'customer.bindExternalId': [obj({customer_id:uuid, external_user_id:userId}), obj({customer})],
    'key.create': [select({name: str, secret:{...str, minLength:24, maxLength:256, pattern:'^[!-~]+$', writeOnly:true},
      ...keyPolicy, budget: obj(budgetFields, [])}, ['name']), issued],
    'key.list': [select(page), resultPage(obj({...keyFields, secret:nullable(str)}))],
    'key.enable': [keySelect, obj({key})],
    'key.disable': [keySelect, obj({key})],
    'key.rotate': [keySelect, issued],
    'wallet.getBalance': [select(), obj({customer_id:uuid, ...walletBalance})],
    'wallet.credit': [walletChange, entry],
    'wallet.debit': [walletChange, entry],
    'wallet.getTransaction': [{...obj({transaction_id:userId, entry_id:uuid}, []), oneOf:[{required:['transaction_id']},{required:['entry_id']}]}, entry],
    'wallet.listTransactions': [select({...interval,...page}), resultPage(entry)],
    'usage.list': [select({...interval,...page,key_id:uuid}), resultPage(obj({...usage,customer_id:uuid,key_id:uuid}))],
  };
  const keyMethods = ['customer.create','customer.batchCreate','customer.bindExternalId','key.create','key.enable','key.disable','key.rotate'];
  const rpc = add('post','/partner/v1','Manage this operator’s direct customers, model keys and external ATG',
    obj({request_id:uuid, result:{anyOf:Object.values(methods).map(([,response])=>response)}}),
    {oneOf:Object.entries(methods).map(([method,[params]])=>obj({method:{const:method},params}))},'partner',{
      tags:['Operator management API'], security:[{PartnerKey:[]}], servers:[{url:'/api'}],
      parameters:[{in:'header', name:'Idempotency-Key', schema:uuid, required:false, description:'Required for '+keyMethods.join(', ')+'. Wallet changes use transaction_id.'}],
    });
  for (const [status,response] of Object.entries(rpc.responses)) {
    if (status !== '200') response.content = {'application/json':{schema:obj({request_id:uuid, error:failure})}};
  }
  rpc.responses['500'] = {description:'Internal error', content:rpc.responses['503'].content};

  const credential = obj({id:uuid,name:str,status:str,created_at:timestamp,updated_at:timestamp,revoked_at:nullable(timestamp)});
  const endpoint = '/v1/operators/{operatorId}/partner-keys';
  const owner = {'x-required-role':'owner', description:'Requires the active owner of a direct platform channel on its management host.'};
  add('get',endpoint,'List the operator’s management credentials',obj({items:array(credential),api_origin:str}),null,'browser',owner);
  add('post',endpoint,'Issue, rotate or revoke a management credential',obj({key:credential,secret:nullable(str)}),
    {oneOf:[obj({action:{const:'create'},name:str}),obj({action:enumeration('rotate','revoke'),key_id:uuid})]},'browser',owner);
};
