// ATG browser operations. Response objects come from the same Zod decoders as the UI.
module.exports = function addATG({add, schemas, obj, ref, array, str, bool, uuid, integer, timestamp, decimal, query}) {
 const currency={...str,pattern:'^[A-Z]{3}$', description:'Currency of this particular payment.'};
 const checkoutCurrency={...str,pattern:'^([A-Z]{3}|USDT)$', description:'ISO currency or USDT for a network-specific checkout.'};
 const rate={...decimal,description:'Decimal fraction. 0.85 means 85% of the base amount.'};
 const quantity={...decimal,description:'Positive quantity in ATG. 100 ATG have a service value of USD 1.'};
 const customer='/v1/me/atg/', staff='/v1/operators/{operatorId}/atg/';
 const permissions={
   inventory:'cooperation.manage',incoming:'cooperation.manage',
   settings:'payments.manage',kvoucher:'payments.manage','trial-price':'payments.manage',supplies:'payments.manage',reverse:'payments.manage',receive:'payments.manage',
   orders:'sales.manage',exceptions:'payments.manage',resolve:'payments.manage',supplement:'payments.manage',
   gifts:'marketing.manage',campaigns:'marketing.manage',commissions:'marketing.manage',policy:'marketing.manage',function:'marketing.manage',
   payouts:'withdrawals.manage',
 };
 function read(base,name,summary,result,paginated=false){
   const schema=paginated?obj({items:array(ref(result)),has_more:bool}):result;
   const op=add('get',base+name,summary,schema,null,'browser',base===staff?{'x-required-permission':permissions[name]}:{});
   if(paginated) op.parameters.push({...query('offset','Zero-based start of the next page of up to 30 rows.'),schema:{...integer,maximum:1000000}});
   if(name==='orders')op.parameters.push({...query('order_id','Exact order ID.'),schema:uuid},{...query('status','Current order state.'),schema:{enum:['pending','completed','closed','expired']}});
   if(name==='orders') op.parameters.push(
     {...query('payment_status','Payment state.'),schema:{enum:['paid','unpaid','confirming','exception','offline_pending']}},
     {...query('delivery_status','Delivery state.'),schema:{enum:['waiting','processing','delivered','supplemented','closed']}});
   if(base===staff&&['exceptions','payouts'].includes(name))op.parameters.push({...query('id','Exact record within this workspace.'),schema:uuid});
   if(base===staff&&['orders','campaigns','commissions','gifts','payouts'].includes(name))op.parameters.push(query('customer','Exact customer ID or email within the current operation.'));
   if(base===staff&&name==='exceptions')op.parameters.push(query('status','Use pending to select unresolved exceptions.'));
   if(base===staff&&name==='payouts')op.parameters.push(query('status','Requested payout state.'));
   if(base===staff&&['supplies','incoming'].includes(name))op.parameters.push(query('supply_id','Supply registration ID.'));
   if(base===staff&&name==='supplies')op.parameters.push(query('buyer_id','Direct buyer operator ID.'));
 }
 function write(section,summary,response,request){
   return add('post',staff+section,summary,response,request,'browser',{'x-required-permission':permissions[section]});
 }
 read(customer,'terms','Sale currencies, marginal tiers, available promotions and any open unpaid order','ATGTerms');
 for (const base of [customer,staff]){
   const views=['orders','commissions','payouts'];
   if(base===staff)views.push('incoming','receipts','events');
   const page = name=>obj({items:array(ref(name)),has_more:bool});
   const op=add('get',base+'history','Original transactions before cutover. Staff access depends on the selected view.',{
     anyOf:[page('ATGHistoricalOrder'),page('ATGHistoryFact'),ref('ATGHistoricalDetail')]
   });
   op.parameters.push({...query('view','Default orders. Incoming shows procurements as buyer.'),schema:{enum:views}},
     {...query('record','For orders and incoming, returns the order with its visible timeline. Other views remain paginated.'),schema:uuid},
     {...query('offset','Zero-based position in the filtered list.'),schema:integer});
 }
 for(const [id,label,schema] of [['orders','ATG purchases','ATGOrder'],['commissions','purchase commissions','ATGCommission'],['campaigns','KOL campaigns','ATGCampaign'],['payouts','commission transfers and payouts','ATGPayout']]){
   read(customer,id,'Own '+label,schema,true);
   read(staff,id,'Operator '+label,schema,true);
 }
 const quote=obj({method_id:{...str,description:'Enabled method returned by terms. Select the exact network when paying USDT.'},currency:checkoutCurrency,quantity,amount:decimal,campaign_id:str},['currency']);
 quote.oneOf=[{required:['quantity']},{required:['amount']}];
 add('post',customer+'quote','Preview by ATG quantity or payment amount. Valid for up to 120 seconds without reserving stock','ATGPreview',quote);
 add('post',customer+'orders','Reserve inventory including promised commissions for 15 minutes. A second unpaid checkout for this customer and operator returns 409 pending_order','ATGOrder',obj({token:str}));
 add('post',customer+'orders/{id}/gkash','Issue one GKash form for your unexpired KVoucher order. Send the last seen generation or zero. Never resubmit a signed form.',obj({
   order_id:uuid,generation:integer,expires_at:timestamp,gross:decimal,action:{type:'string',format:'uri'},fields:{type:'object',additionalProperties:str}
 }),obj({generation:{...integer,minimum:0}}));
 const hook=add('post','/v1/payments/kvoucher/notify/{operatorId}','Receive a signed KVoucher event. Payment is confirmed separately with the merchant API.',null,
   {type:'object',required:['event'],properties:{event_id:str,event:str,data:{type:'object'}}},'webhook',{
     security:[{KVoucherSignature:[]}],tags:['Merchant webhooks'],servers:[{url:'/api'}]
   });
 delete hook.responses['200'];
 hook.responses['204']={description:'Event processed or safely ignored.'};
 add('post',customer+'orders/{id}/close','Close an unpaid order and release inventory and activity capacity. A detected USDT transfer prevents cancellation','ATGOrder',obj({}));
 add('post',customer+'campaigns','Create or update one KOL concession','ATGCampaign',obj({
   id:uuid,version:integer,name:str,concession:rate,starts_at:timestamp,ends_at:timestamp,enabled:bool,
   per_customer:integer,max_uses:integer
 },['name','concession','starts_at','ends_at','enabled']));
 add('post',customer+'payout-quote','Convert commission ATG to a payout quote','ATGPayoutQuote',obj({quantity,currency}));
 add('post',customer+'payouts','Move commission into the service balance, or hold it for a quoted withdrawal','ATGPayout',{
   oneOf:[obj({quantity}),obj({quantity,token:str,destination:{...str,writeOnly:true,maxLength:1000}})]
 });
 read(staff,'inventory','Available ATG after sales reservations, with an estimated seven-day stock threshold','ATGStock');
 read(staff,'incoming','Inventory delivered by the parent operator','ATGSupply',true);
 read(staff,'supplies','Offline payments recorded and inventory delivered to direct buyers','ATGSupply',true);
 read(staff,'settings','Current sales rules','ATGSettings');
 read(staff,'policy','Purchase qualification and reward rules','ATGPolicy');
 read(staff,'gifts','Permanent grants and compensation','ATGGift',true);
 read(staff,'exceptions','Unmatched, late or duplicate payment reports','ATGException',true);
 write('trial-price','Preview a proposed marginal discount without saving it or reserving stock','ATGTrial',obj({
   currency:checkoutCurrency,quantity,tiers:array(obj({after_atg:decimal,rate}))
 }));
 write('kvoucher','Verify the merchant and register a signed callback. Enables MYR checkout without changing payout currencies. Keys are never returned.','ATGSettings',obj({
   version:integer,api_key:{...str,writeOnly:true,maxLength:512},api_secret:{...str,writeOnly:true,maxLength:1024}
 }));
 write('settings','Edit sales terms and withdrawal minimum','ATGSettings',obj({
   version:integer,currencies:array(currency),withdrawal_minimum:decimal,tiers:array(obj({after_atg:decimal,rate})),
   methods:array(obj({id:str,name:str,currencies:array(checkoutCurrency),instructions:str,provider:str,enabled:bool,
     address:{...str,description:'Public receiving address required only for usdt_trc20 or usdt_bep20. Use ["USDT"] for the method currencies.'}
   },['name','currencies','provider','enabled']))
 },['currencies','methods','version']));
 write('policy','Update referral and commission policy','ATGPolicy',obj({
   expected_version:integer,threshold_atg:{...decimal,description:'Cumulative paid ATG value. Zero disables automatic qualification.'},
   direct_rate:rate, indirect_rate:rate,invitee_atg:decimal,inviter_atg:decimal,kol_cross_activity_limit:integer,evidence:str
 },['expected_version']));
 write('function','Suspend, restore or terminate a customer’s promotional rights',{},obj({
   customer_id:uuid,status:{enum:['active','suspended','terminated']},evidence:str,release_blocked:bool
 },['customer_id','status','evidence']));
 const supply=write('supplies','Confirm one offline payment and deliver the agreed ATG quantity','ATGSupply',
   obj({buyer_id:uuid,currency,amount:decimal,quantity,received_at:timestamp,reference:str,note:str},['buyer_id','currency','amount','quantity','reference']));
 supply.requestBody.content['multipart/form-data']={schema:obj({
   data:{type:'string',contentMediaType:'application/json',contentSchema:supply.requestBody.content['application/json'].schema},
   file:{type:'string',format:'binary',description:'Optional proof up to 10 MiB. Use JSON without an attachment.'}
 })};
 const proof=add('get',staff+'supplies/{id}/proof','Read original proof as the selling operator',{},null,'browser',{'x-required-permission':permissions.supplies});
 proof.responses['200'].content=Object.fromEntries(['application/pdf','image/jpeg','image/png'].map(type=>[type,{schema:{type:'string',contentEncoding:'binary'}}]));
 write('reverse','Reverse an erroneous inventory delivery from available stock only','ATGSupply',obj({id:uuid,reason:str}));
 write('gifts','Fund a permanent gift or compensation from available inventory','ATGGift',
   obj({customer_id:uuid,kind:{enum:['gift','compensation']},reason:str,quantity}));
 write('receive','Record a payment against an ATG order, or preserve an exception without delivery','ATGReceipt',
   obj({order_id:uuid,reference:str,currency,amount:decimal,paid_at:timestamp,note:str},['order_id','reference','currency','amount','paid_at']));
 write('supplement','Deliver once against a verified on-time payment after reservation release, subject to current stock and eligibility','ATGReceipt',obj({id:uuid,reason:str}));
 write('resolve','Document the resolution of a payment exception','CommandResult',obj({id:uuid,reason:str}));
 write('payouts','Confirm a completed transfer or reject and release the commission hold','ATGPayout',
   obj({id:uuid,status:{enum:['paid','declined']},note:str}));
 add('get',staff+'payouts/{id}/destination','Read the destination of a pending payout for processing',
   obj({destination:str}),null,'browser',{'x-required-permission':permissions.payouts});
};
