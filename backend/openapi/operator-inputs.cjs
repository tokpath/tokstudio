// Explicit technical DTOs and field-to-schema conversion for domain commands.
// Reviewed alongside internal/portal handlers; no raw arbitrary command envelope.
module.exports=function({root,schemas,paths,add,obj,str,bool,integer,uuid,decimal,priceDecimal,ref,array,json}){
 const fs=require('node:fs'),path=require('node:path'),time={type:'string',format:'date-time'};
 const operations=['chat','responses','embedding','image_generation','image_edit','speech','transcription','video_generation'];
 schemas.PublicCapability=obj({operation:{enum:operations}},['operation']);
 schemas.SupplierCapability=obj({operation:{enum:operations},streaming:bool},['operation']);
 schemas.BillingVariant=obj({id:str,name:str,size:str,quality:str},['id','name']);
 const cacheWrite={type:'array',uniqueItems:true,maxItems:5,items:{type:'string',enum:['all','5m','30m','1h','12h']},description:'Optional on input token meters. Use "all" for a unified write rate and select any desired lifetime rates independently. Omit or use [] to bill writes at the regular input rate.'};
 const noCacheWrite={properties:{cache_write:{maxItems:0}}};
 schemas.BillingItem={...obj({modality:{enum:['all','text','image','audio','video']},template:{enum:['tokens','images','megapixels','characters','seconds']},variants:array(ref('BillingVariant')),cache_write:cacheWrite},['modality','template']),if:{properties:{template:{const:'tokens'}}},else:noCacheWrite};
 schemas.BillingProfile=obj({input:{anyOf:[array(ref('BillingItem')),{type:'null'}]},output:{anyOf:[array({allOf:[ref('BillingItem'),noCacheWrite]}),{type:'null'}]}},[]);
 schemas.PublicModelInput=obj({id:str,identity:str,display_name:str,enabled:bool,pool_id:uuid,call_name:str,forwarding:{enum:['auto','inherit','direct','standard'],deprecated:true,description:'Compatibility only. Each eligible route uses automatic wire selection.'},capability_mode:{enum:['route','manual']},capabilities:array(ref('PublicCapability'))},['id']);
 schemas.RouteBindingInput=obj({id:str,supplier_model_id:str,enabled:bool},['supplier_model_id','enabled']);
 schemas.RouteConfiguration=obj({route:obj({public_model_id:str,strategy:{enum:['priority','lowest_latency']},bindings:array(ref('RouteBindingInput'))},['public_model_id','bindings']),expected_version:integer},['route','expected_version']);
 const supplierBaseURL={description:'Optional API Base URL for metered supplier models. Omit it or leave it empty to use the official endpoint for the selected protocol. Gemini uses /v1beta when no version is supplied. ElevenLabs accepts a base URL with or without /v1.',anyOf:[{type:'string',format:'uri'},{const:''}]};
 schemas.SupplierModelWrite=obj({supplier_model:obj({id:str,credential_id:str,provider_id:str,provider:{enum:['openai','anthropic','gemini','openrouter','elevenlabs']},model:str,enabled:bool,base_url:supplierBaseURL,native_protocols:{type:'array',uniqueItems:true,items:{type:'string',enum:['openai_chat','openai_responses','anthropic_messages','gemini_generate_content']}},capabilities:array(ref('SupplierCapability'))},['id','credential_id','provider','model','enabled','capabilities']),expected_version:integer},['supplier_model','expected_version']);
 schemas.PriceScope=obj({kind:{const:'retail'},seller_id:uuid},['kind']);
 const componentRates={...array(obj({key:str,unit:str,per:priceDecimal,rate:priceDecimal},['key','unit','per','rate'])),description:'Omit a cache-write price component to leave it unpriced. A rate of 0 is an explicit price. Confirmed writes use the matching lifetime price when present. Unmatched writes use the unified price, the highest configured lifetime price for this meter, or its regular input price, in that order. When the write quantity cannot be confirmed, regular input pricing applies.'};
 const contextTier = obj({above_input_tokens:{...integer,minimum:1,maximum:Number.MAX_SAFE_INTEGER}, rates:{type:'object',additionalProperties:priceDecimal}}, ['above_input_tokens','rates']);
 const workdayWindow=obj({start:str,end:str,multiplier:priceDecimal,rates:{type:'object',additionalProperties:priceDecimal}},['start','end','rates']);
 schemas.PriceRule=obj({mode:{enum:['manual']},components:componentRates,workday_windows:{...array(workdayWindow),maxItems:8,description:'Monday to Friday UTC+8, ordered non-overlapping intervals [start,end). Absolute token rates. Mutually exclusive with context tiers.'},context_tiers:{...array(contextTier),description:'Manual prices only. The highest threshold strictly below total input tokens sets the rates for the entire request. Each override uses the base token component’s unit and divisor. Missing entries use their base rates.'},multiplier:priceDecimal},['mode']);
 schemas.PriceVersion=obj({id:uuid,scope:ref('PriceScope'),model_id:str,layer:{enum:['regular','promotion']},effective_at:time,ends_at:{anyOf:[time,{type:'null'}]},rule:ref('PriceRule'),},['scope','model_id','layer','rule']);
 const modelPricingBook=obj({
  id:uuid, scope:ref('PriceScope'), layer:{enum:['regular','promotion']},
  model_id:{...str,description:'If supplied, must match the top-level model_id.'},
  effective_at:{...time,description:'If supplied, must match the top-level effective_at.'},
  ends_at:{anyOf:[time,{type:'null'}]}, rule:ref('PriceRule'),
 },['scope','layer','rule']);
 const modelPricing={
  ...obj({action:{const:'model_pricing'},model_id:str,expected_version:{...integer,minimum:1},
   operations:{...array({enum:operations}),minItems:1,maxItems:operations.length,uniqueItems:true},
   billing:ref('BillingProfile'),price:modelPricingBook,
   prices:{...array(modelPricingBook),minItems:1,maxItems:1,description:'A single platform-wide price book.'},
   effective_at:{...time,description:'Shared effective time. Required if any selected price book or the billing change requires scheduling.'},evidence:str,
  },['action','model_id','expected_version']),
  anyOf:[{required:['billing']},{required:['price']},{required:['prices']}],
  not:{required:['price','prices']},
  dependentRequired:{billing:['operations'],operations:['billing']},
  description:'Publish the platform price, the billing template, or both at one effective time. Only platform staff can publish service prices.',
 };
 const modelFlagBatch=(action, buyer)=>obj({action:{const:action},enabled:bool,
  targets:{...array(obj({model_id:str,expected_version:integer,...(buyer?{buyer_id:uuid}:{})})),minItems:1,maxItems:200,
   description:buyer?'One entry per distinct model and direct buyer pair, using the current version of that authorization. A batch supports up to 50 buyers.':'One entry per distinct model, using the current version of the operator’s own listing.'},
  effective_at:{...time,description:'One effective time for all changes. Required for a change to an existing or pending record.'},evidence:str,
 },['action','enabled','targets']);
 schemas.CatalogWrite=obj({model:ref('PublicModelInput'),expected_version:integer,effective_at:time},['model','expected_version']);
 schemas.PricingWrite={oneOf:[
  modelPricing,
  obj({
   action:{const:'pool_pricing'},pool_id:uuid,expected_version:integer,
   targets:{...array(obj({multiplier:{...priceDecimal,description:'Positive multiple of each model’s official price.'}})),minItems:1,maxItems:1},
   effective_at:time,
  },['action','pool_id','expected_version','targets']),
  obj({
   action:{const:'inherit_pool_pricing'},model_id:str,expected_version:integer,
   targets:{...array(obj({})),minItems:1,maxItems:1},effective_at:time,
  },['action','model_id','expected_version','targets']),
  obj({action:{const:'billing'},model_id:str,operation:{enum:operations},billing:ref('BillingProfile'),expected_version:integer,effective_at:{...time,description:'Required when the model is enabled or any operator has an enabled listing. Omit to save immediately on a disabled model without an enabled listing.'}},['action','model_id','operation','billing','expected_version']),
  obj({action:{const:'price'},price:ref('PriceVersion')},['action','price']),
  obj({action:{const:'listing'},model_id:str,enabled:bool,expected_version:integer,effective_at:time,evidence:str},['action','model_id','enabled','expected_version']),
  obj({action:{const:'authorization'},model_id:str,buyer_id:uuid,enabled:bool,expected_version:integer,effective_at:time,evidence:str},['action','model_id','buyer_id','enabled','expected_version']),
  modelFlagBatch('listing_batch',false),
  modelFlagBatch('authorization_batch',true),
  obj({action:{const:'pool_authorization_batch'},enabled:bool,
   targets:{...array(obj({pool_id:uuid,buyer_id:uuid,expected_version:{...integer,minimum:0}},['pool_id','buyer_id','expected_version'])),minItems:1,maxItems:200},
   effective_at:time,evidence:str,
  },['action','enabled','targets']),
 ]};
 function leaf(f,resource){const key=f.name.split('.').at(-1);let s;if(key==='expected_version'||key==='version'||f.kind==='integer')s={...integer};else if(f.kind==='decimal')s={...decimal};else if((f.kind==='boolean'||f.kind==='hidden'&&typeof f.default_value==='boolean'))s={...bool};else if(f.kind==='csv')s=array(str);else if(f.kind==='file')s={type:'string',format:'binary'};else if(f.kind==='datetime')s={...time};else if(key==='initial_password')s={...ref('NewPassword')};else if(f.kind==='email')s={type:'string',format:'email'};else if(f.kind==='select')s={type:'string',enum:(f.options||[]).map(o=>o.value)};else s={...str};if(key==='action'&&f.default_value!==undefined)s={const:f.default_value};if(key==='party_kind'&&f.default_value!==undefined)s={const:f.default_value};if(key==='target_operator_id')s={...uuid};if(/(^|\.)values\./.test(f.name))s={type:['string','null'],...(/\.(primary_color|background_color|text_color)$/.test(f.name)?{pattern:'^#[0-9a-fA-F]{6}$'}:{})};s.description=f.label+(f.help?' — '+f.help:'');if(f.kind==='password'||/secret|private_key|api_v3_key|credentials.*api_key/.test(f.name))s.writeOnly=true;return s}
 function insert(node,parts,value,required){const key=parts[0];if(/^\d+$/.test(key)){node.type='array';delete node.properties;delete node.required;delete node.additionalProperties;node.items??=obj({},[]);if(required)node.minItems=1;insert(node.items,parts.slice(1),value,required);return}node.properties??={};node.required??=[];if(required&&!node.required.includes(key))node.required.push(key);if(parts.length===1){node.properties[key]=value;return}node.properties[key]??=obj({},[]);insert(node.properties[key],parts.slice(1),value,required)}
 function permissionMap(file,name){const source=fs.readFileSync(path.join(root,file),'utf8'),start=source.indexOf('func '+name+'(');if(start<0)throw new Error('Permission source function missing: '+name);const end=source.indexOf('\nfunc ',start+1),body=source.slice(start,end<0?undefined:end);return new Map([...body.matchAll(/case\s+([^:]+):\s*return\s+"([^"]*)"/g)].flatMap(match=>[...match[1].matchAll(/"([^"]+)"/g)].map(key=>[key[1],match[2]])))}
 function conditionShape(node){delete node.additionalProperties;for(const child of Object.values(node.properties||{}))conditionShape(child);if(node.items)conditionShape(node.items);return node}
 const permissions=permissionMap('backend/internal/portal/resources.go','permissionFor'),mutationPermissions=permissionMap('backend/internal/portal/presentation.go','operationPermission');
 const ops=JSON.parse(fs.readFileSync(path.join(root,'backend/openapi/operator-operations.json'),'utf8'));const grouped=new Map();
 for(const o of ops){
  const expected=o.resource==='domains' && ['enable','disable'].includes(o.name) ? 'domains.manage' : o.resource==='requests' && o.name==='correct_charge' ? 'payments.manage' : mutationPermissions.get(o.resource)||permissions.get(o.resource);
  if(!expected||o.permission!==expected)throw new Error('Stale permission metadata for '+o.resource+'/'+o.name+': expected '+expected);
  const inputs=o.fields.filter(field=>field.kind!=='read_only');
  let body=obj({},[]);
  if(inputs.some(f=>f.kind==='json')){
   body=ref(o.resource==='catalog'?'CatalogWrite':o.resource==='routes'?'RouteConfiguration':o.resource==='providers'?'SupplierModelWrite':'PricingWrite');
  }else{
   for(const f of inputs){
    const value=leaf(f,o.resource);
    if(f.visible_when){
     value['x-visible-when']=f.visible_when;
     value['x-required-when-visible']=!!f.required;
    }
    insert(body,f.name.split('.'),value,!!f.required&&!f.visible_when);
    if(f.required&&f.visible_when&&inputs.some(candidate=>candidate.name===f.visible_when.field)){
     const match={},required={};
     insert(match,f.visible_when.field.split('.'),{enum:f.visible_when.values},true);
     insert(required,f.name.split('.'),{},true);
     body.allOf??=[];
     body.allOf.push({if:f.visible_when.not?{not:conditionShape(match)}:conditionShape(match),then:conditionShape(required)});
    }
   }
   if(o.include_version)insert(body,['version'],integer,true);
  }
  if(o.resource==='marketing'&&o.name==='grant_kol')body.properties.evidence.pattern='\\S';
  if(o.resource==='bifrost' && body.properties.interval_hours){
   Object.assign(body.properties.interval_hours,{minimum:1,maximum:720});
  }
  if(o.resource==='invoices'&&['register','reject','void'].includes(o.name)){body.properties.state={type:'string',const:{register:'issued',reject:'rejected',void:'voided'}[o.name]};}
  if(o.resource==='supplier-costs'){body.properties.currency.pattern='^[A-Za-z]{2,12}$';body.properties.currency.description+=' normalized to uppercase and retained as the statement currency.';}
  const name='Operator_'+o.resource.replace(/-/g,'_')+'_'+o.name+(o.variant?'_'+o.variant:'');if(schemas[name]&&JSON.stringify(schemas[name])!==JSON.stringify(body))throw new Error('Conflicting workflow schemas: '+name+'; use an explicit variant for distinct create/revise fields.');schemas[name]=body;const k=o.method.toLowerCase()+' '+o.path.split('?')[0],item=grouped.get(k)||{operation:o,names:[],multipart:false};
  if(!item.names.some(n=>JSON.stringify(schemas[n])===JSON.stringify(body)))item.names.push(name);item.multipart||=o.fields.some(f=>f.kind==='file');grouped.set(k,item);
 }
 for(const[k,item]of grouped){const o=item.operation,body=item.names.length===1?ref(item.names[0]):{oneOf:item.names.map(ref)},op=add(o.method.toLowerCase(),o.path,o.label,'CommandResult',body);op.description=(o.description||'')+(o.confirmation?' Required explicit review: '+o.confirmation:'')+' Requires '+o.permission+'. Exact target authority and allowed current state are enforced; actor identity is always taken from authenticated staff session.';op['x-required-permission']=o.permission;if(item.multipart)op.requestBody.content={'multipart/form-data':{schema:body}}}
 const kolGrant=paths['/v1/operators/{operatorId}/marketing/customers/{id}/kol-qualification'].post;
 for(const parameter of kolGrant.parameters.filter(p=>p.in==='path'))parameter.schema=uuid;
 schemas.TakeoverInput=obj({channel_id:uuid,evidence:str},['channel_id']);
 add('post',`/v1/operators/{operatorId}/takeovers`,'Begin drain and complete reviewable channel takeover snapshot','Takeover','TakeoverInput');for(const[action,body]of Object.entries({refresh:obj({}),execute:obj({expected_snapshot:str}),cancel:obj({evidence:str})}))add('post',`/v1/operators/{operatorId}/takeovers/{id}/${action}`,'Takeover '+action+' preserving customer rights; counterparties settle outside this system','Takeover',body)
 const upload=add('post','/v1/operators/{operatorId}/invoices/{id}/files','Upload actual private invoice before marking issued','CommandResult');upload.requestBody={required:true,content:{'multipart/form-data':{schema:obj({file:{type:'string',format:'binary'}})}}};add('delete','/v1/operators/{operatorId}/invoices/{id}/files/{fileID}','Remove a mistaken private invoice file before the result is registered','CommandResult');for(const resource of['invoices','procurement-invoices']){add('get',`/v1/operators/{operatorId}/${resource}/{id}/files`,'Read authorized application details, purchase orders and available private invoice files','InvoiceFiles');const file=add('get',`/v1/operators/{operatorId}/${resource}/{id}/files/{fileID}`,'Download authorized original private invoice file',{});file.responses['200'].content={'application/octet-stream':{schema:{type:'string',contentEncoding:'binary'}}}}
};
