const fs = require('node:fs');
const path = require('node:path');

// Go embeds these same schemas for authorization, validation and discovery.
// The browser-only owner commands are deliberately absent from the RPC union.
module.exports = function operationsContract({ document, add, schemas, obj, ref, array, str, bool, uuid, integer, timestamp, query }) {
  const directory = path.join(__dirname, '../internal/portal/adminspec');
  const methods = fs.readdirSync(directory).filter(name => name.endsWith('.json'))
    .flatMap(name => JSON.parse(fs.readFileSync(path.join(directory, name), 'utf8')))
    .sort((a, b) => a.id.localeCompare(b.id));
  const json = [], uploads = [], results = [];
  const unknown = { type: 'object', additionalProperties:true };
  const nullable = field => ({ anyOf: [field, {type:'null'}] });
  const binary = {type:'string',format:'binary'};
  for (const entry of methods) {
    const key = 'Operation' + entry.id;
    schemas[key] = {
      title:entry.method, description:entry.summary, examples:[entry.example],
      'x-errors':entry.errors, ...(entry.version_source?{'x-version-source':entry.version_source}:{}),
      'x-mode':entry.mode, 'x-scope':entry.scope, 'x-permission':entry.permission,
      'x-requires-idempotency':!['read','sensitive','quote','download'].includes(entry.mode),
      'x-external':Boolean(entry.remote || entry.mode==='external'), 'x-paid':Boolean(entry.paid),
      ...obj({method:{type:'string',const:entry.method},params:entry.input}),
    };
    if(entry.mode!=='upload')json.push(ref(key));
    if(entry.mode==='upload'||entry.method==='supply.register')uploads.push(ref(key));
    if(entry.mode!=='download'){
      schemas[key+'Result']={title:entry.method,...entry.output};
      schemas[key]['x-result']=ref(key+'Result');
      results.push(ref(key+'Result'));
    }
  }
  document.components.securitySchemes.OperationKey={
    type:'http',scheme:'bearer',bearerFormat:'tho_',
    description:'Issued by a staff owner for exactly one operator. No browser session or model Key is accepted.',
  };
  const rpc=add('post','/admin/v1','Run an operation in the issuing workspace',
    obj({request_id:uuid,result:{anyOf:results}}),{oneOf:json},'operations',{
      servers:[{url:'/api'}],tags:['Operations API'],security:[{OperationKey:[]}],
      description:'Use the internal management host or the test host. Discover granted methods with system.methods and system.describe. Every write and external action requires a UUID Idempotency-Key, except dry_run previews. Reuse the same UUID with the identical body for retries. Never send an operator_id. Times are UTC instants, decimal amounts are strings. Successful downloads return bytes.',
      parameters:[{name:'Idempotency-Key',in:'header',required:false,schema:uuid,description:'Required on write, upload, confirm, job, external, and non-preview invocations of preview-capable methods.'}],
    });
  rpc.requestBody.content['multipart/form-data']={
    schema:obj({request:{oneOf:uploads},file:{...binary,description:'One file. Maximum 10 MiB, subject to method-specific limits.'}}),
    encoding:{request:{contentType:'application/json'}},
  };
  const headers={'X-Request-ID':{description:'Request trace ID',schema:uuid}};
  for(const mime of ['application/octet-stream','application/pdf','text/csv','image/png','image/jpeg','image/webp']){
    rpc.responses['200'].content[mime]={schema:binary};
  }
  const failure=obj({code:str,message:str,retryable:bool,details:{}},['code','message','retryable']);
  rpc.responses['500']={description:'Unexpected server error'};
  for (const [status,r] of Object.entries(rpc.responses)){
    r.headers=headers;
    if(status!=='200')r.content={'application/json':{schema:obj({request_id:uuid,error:failure})}};
  }

  const base='/v1/operators/{operatorId}/';
  const allowed=array({type:'string',enum:methods.map(m=>m.method)});
  const key={id:uuid,status:{enum:['active','disabled','revoked']},version:integer};
  const entry=obj({...key,operator_id:uuid,membership_id:uuid,name:str,hint:str,methods:allowed,
    last_used_at:nullable(timestamp),created_at:timestamp,updated_at:timestamp});
  const audit=obj({id:uuid,operator_id:uuid,staff_id:uuid,tool_id:uuid,method:str,target:str,
    request_id:str,task_ref:str,result:str,created_at:timestamp,summary:unknown,source:str,command_id:uuid},
    ['id','operator_id','staff_id','method','request_id','result','summary','source','created_at']);
  schemas.OperationCredential=entry;
  schemas.OperatorActivity=audit;
  add('get',base+'operation-keys','List masked automation credentials and grantable methods',
    obj({items:array(ref('OperationCredential')),environment:str,operator_id:uuid,methods:array(unknown),api_enabled:bool}));
  add('get',base+'operation-keys/{id}','Inspect an automation credential and its recent activity',
    obj({key:ref('OperationCredential'),grantor:obj({id:uuid,name:str}),effective_methods:allowed,activity:array(ref('OperatorActivity'))}));
  const fields={name:{...str,minLength:1,maxLength:100},methods:{...allowed,minItems:1,uniqueItems:true}};
  const identity={key_id:uuid,expected_version:integer};
  add('post',base+'operation-keys','Manage automation credentials manually as an authenticated workspace owner',
    obj({key:obj(key),secret:nullable(str)}),{oneOf:[
      obj({action:{const:'create'},...fields}),obj({action:{const:'edit'},...identity,...fields}),
      obj({action:{enum:['rotate','enable','disable','revoke']},...identity}),
    ]});
  add('get',base+'operator-activity','Review staff and automation activities',
    obj({items:array(ref('OperatorActivity')),next_cursor:nullable(str),as_of:timestamp}),null,'browser',{
      parameters:[{name:'operatorId',in:'path',schema:uuid,required:true},
        ...['from','to','staff_id','tool_id','method','target','task_ref','result','request_id','source','cursor'].map(k=>query(k,'Filter by '+k))]});
  add('post',base+'operator-activity/{id}/delivery','Collect one invitation as its issuing owner',
    obj({email:str,access_url:str,initial_password:str},['email','access_url']),obj({}));
  const localized={type:'object',propertyNames:{enum:['zh','en','ja','ru','hi','ms','th']},additionalProperties:str,minProperties:1};
  add('post',base+'model-group-content','Edit localized group or pool names and pool descriptions',
    obj({id:str,version:integer,updated_locales:array(str),skipped_locales:array(str),review_locales:nullable(array(str))}),
    obj({kind:{enum:['group','pool','pool_name']},id:str,expected_version:integer,values:localized,replace:bool}));
  const preview=methods.find(m=>m.method==='export.preview');
  schemas.ResourcePage.properties.request_subjects=array(obj({operator_id:uuid,name:str}));
  const count=add('post',base+'exports/preview','Count export records without creating an export job',
    obj({...preview.output.properties,kind:str,from:timestamp,to:timestamp,record_count:integer,request_count:integer,movement_count:integer,row_count:integer,over_limit:bool,can_export:bool,limit:integer},
      ['kind','from','to','record_count','request_count','movement_count','row_count','over_limit','can_export','limit','locale']),preview.input);
  count.parameters=count.parameters.filter(p=>!p.$ref?.endsWith('IdempotencyKey'));
  return methods;
};
