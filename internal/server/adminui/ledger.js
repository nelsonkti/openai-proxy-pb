const usd=new Intl.NumberFormat('en-US',{style:'currency',currency:'USD',minimumFractionDigits:2,maximumFractionDigits:6});
function money(amount){return amount!==0&&Math.abs(amount)<0.000001?(amount<0?'−':'')+'< $0.000001':usd.format(amount)}
const logTime=new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false});
const pricingReasons={no_usage:'未返回用量',unknown_model:'无该模型费率',upstream_error:'非成功响应',unsupported_tier:'未收录该服务档位',long_context:'未收录该长上下文费率',usage_breakdown:'用量拆分不足'};
function quoteText(record){return record.estimated_nano_usd==null?'未计价：'+(pricingReasons[record.pricing_status]||record.pricing_status):money(record.estimated_nano_usd/1e9)}
function makeNode(tag,text){const node=document.createElement(tag);node.textContent=text;return node}
function logButton(text,handler){const button=makeNode('button',text);button.type='button';button.onclick=handler;return button}
function renderPager(host,page,size,total,go,resize){
  host.replaceChildren();const pages=Math.ceil(total/size),range=makeNode('span',total?'显示 '+((page-1)*size+1)+'–'+Math.min(page*size,total)+' 条，共 '+total+' 条':'共 0 条');range.className='pageRange';host.append(range);
  const sizes=document.createElement('select');sizes.setAttribute('aria-label','每页条数');for(const value of [20,50,100])sizes.add(new Option(value+' 条/页',value));sizes.value=size;sizes.onchange=()=>resize(Number(sizes.value));host.append(sizes);
  if(!pages)return;
  function pageButton(text,target,wide=false){const button=logButton(text,()=>go(target));button.disabled=target<1||target>pages||target===page;if(wide)button.className='widePage';host.append(button);return button}
  pageButton('上一页',page-1);let previous=0;
  for(const number of [...new Set([1,page-1,page,page+1,pages])].filter(number=>number>0&&number<=pages).sort((left,right)=>left-right)){
    if(number-previous>1){const dots=makeNode('span','…');dots.className='widePage';host.append(dots)}
    const button=pageButton(String(number),number,true);if(number===page)button.setAttribute('aria-current','page');previous=number;
  }
  host.append(makeNode('span','第 '+page+' / '+pages+' 页'));pageButton('下一页',page+1);
  if(pages>1){const jump=document.createElement('form');jump.className='widePage';const input=document.createElement('input');input.type='number';input.min=1;input.max=pages;input.required=true;input.setAttribute('aria-label','跳至页码');const submit=makeNode('button','跳转');jump.append(input,submit);jump.onsubmit=event=>{event.preventDefault();if(jump.reportValidity())go(Number(input.value))};host.append(jump)}
}
function showLogDetail(title,fields,requestID,target){
  $('detailTitle').textContent=title;$('detailFields').replaceChildren();for(const [name,value] of Object.entries(fields))$('detailFields').append(makeNode('dt',name),makeNode('dd',value??'—'));
  $('copyHint').textContent='';$('detailCopy').hidden=$('detailRelated').hidden=!requestID;
  $('detailCopy').onclick=async()=>{try{await navigator.clipboard.writeText(requestID);$('copyHint').textContent='已复制'}catch{$('copyHint').textContent='请在上方选择并复制请求 ID'}};
  const query=new URLSearchParams({tab:target,request_id:requestID||''});$('detailRelated').href=base+'/logs?'+query;$('detailRelated').textContent=target==='errors'?'查看对应错误':'查看对应计费';
  $('detailRelated').onclick=event=>{if(typeof openRelated==='function'){event.preventDefault();$('logDetail').close();openRelated(target,requestID)}};
  $('logDetail').showModal();
}
$('detailClose').onclick=()=>$('logDetail').close();
function ledgerDetails(record){showLogDetail('计费详情',{'请求 ID':record.request_id,'完成时间（北京）':logTime.format(record.completed_at_ms),'本地 Key':'#'+record.key_id,'模型':record.model||'未提供','HTTP':record.http_status,'输入 Token':record.prompt_tokens,'其中缓存':record.cached_tokens,'输出 Token':record.completion_tokens,'总 Token':record.total_tokens,'本地估算':quoteText(record)},record.request_id,'errors')}
const ledger={size:20,revision:0,result:null,scope:null,filters:null,retry:null};
function ledgerFilters(){return {range:$('ledgerRange').value,key:$('ledgerKey').value,pricing:$('ledgerPricing').value,request:$('ledgerRequest').value.trim()}}
function currentPeriodScope(key,usage){
  const period=usage.key_periods?.[key];if(!period)throw Error('找不到该 Key 的统计周期');
  const params=new URLSearchParams({key_id:key,snapshot:usage.ledger_snapshot,until_ms:Date.parse(period.next_reset_at)});
  const manual=Date.parse(period.manual_reset_at),legacyWarning=period.ledger_floor==null&&manual>0;
  params.set('from_ms',Math.max(Date.parse(period.period_start),legacyWarning?manual:0));if(period.ledger_floor!=null)params.set('after_id',period.ledger_floor);
  return {params,legacyWarning};
}
async function ledgerScope(filters){
  const params=new URLSearchParams();let expected=null,legacyWarning=false;
  if(filters.key)params.set('key_id',filters.key);if(filters.request)params.set('request_id',filters.request);if(filters.pricing)params.set('pricing',filters.pricing);
  if(filters.range==='period'){
    if(!filters.key)throw Error('查看当前周期需要填写本地 Key ID');
    const {usage}=await api('/api/usage'),scope=currentPeriodScope(filters.key,usage);scope.params.forEach((value,key)=>params.set(key,value));legacyWarning=scope.legacyWarning;
    if(!legacyWarning&&filters.pricing==='unpriced'&&!filters.request)expected=(usage.keys?.[filters.key]?.requests||0)-(usage.estimates_by_key?.[filters.key]?.priced_requests||0);
  }else if(filters.range!=='all'){params.set('from_ms',Date.now()-Number(filters.range)*86400000)}
  return {params,expected,legacyWarning};
}
async function loadLedger(page=1,fresh=false,filters=ledger.filters||ledgerFilters()){
  const revision=++ledger.revision;ledger.retry=()=>loadLedger(page,fresh,filters);$('ledgerRetry').hidden=true;$('ledgerHint').textContent='正在读取…';
  try{
    const scope=fresh||!ledger.scope?await ledgerScope(filters):ledger.scope;if(revision!==ledger.revision)return;
    const params=new URLSearchParams(scope.params);params.set('page',page);params.set('page_size',ledger.size);
    const result=await api('/api/usage/requests/page?'+params);if(revision!==ledger.revision)return;
    scope.params.set('snapshot',result.snapshot);Object.assign(ledger,{scope,result,filters});$('ledgerRows').replaceChildren();
    for(const record of result.requests){const row=$('ledgerRows').insertRow();for(const value of [logTime.format(record.completed_at_ms),'#'+record.key_id,record.model||'未提供',record.http_status,[record.prompt_tokens,record.cached_tokens,record.completion_tokens].join(' / ')])row.insertCell().textContent=value;
      const amount=row.insertCell();amount.textContent=quoteText(record);if(record.estimated_nano_usd==null)amount.className='amountMissing';row.insertCell().append(logButton('详情',()=>ledgerDetails(record)))}
    $('ledgerSummary').textContent='匹配 '+result.total+' 笔 · 已计价 '+result.priced+' 笔 · 未计价 '+(result.total-result.priced)+' 笔';
    const hints=[];if(!result.total)hints.push('此范围内没有匹配的计费明细，可调整条件或重置。');if(scope.expected>result.total)hints.push('有 '+(scope.expected-result.total)+' 笔历史汇总无逐笔明细。');if(scope.legacyWarning)hints.push('旧版清零边界仅精确到毫秒，无法确认历史差额。');$('ledgerHint').textContent=hints.join(' ');$('ledgerTable').hidden=!result.total;
    renderPager($('ledgerPager'),result.page,result.page_size,result.total,number=>loadLedger(number),size=>{ledger.size=size;loadLedger(1)});
  }catch(error){if(revision!==ledger.revision)return;$('ledgerHint').textContent='读取失败：'+error.message;$('ledgerRetry').hidden=false;if(String(error.message).startsWith('401 '))showLogin()}
}
function queryLedger(){return loadLedger(1,true,ledgerFilters())}
$('ledgerFilters').onsubmit=event=>{event.preventDefault();queryLedger()};$('ledgerReset').onclick=()=>{$('ledgerFilters').reset();queryLedger()};$('ledgerRetry').onclick=()=>ledger.retry?.();$('ledgerRefresh').onclick=()=>loadLedger(1,true);
