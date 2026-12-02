const errorList={rows:null,page:1,size:20,revision:0,pending:false,related:'',failed:false};
let activeTab='billing';
function autoEligible(){return activeTab==='errors'&&errorList.page===1&&!$('logDetail').open&&!document.hidden}
function autoHint(){$('autoHint').textContent=$('autoRefresh').checked&&!autoEligible()?'自动刷新已暂停，返回错误首页并关闭详情后恢复。':''}
function errorKey(item){return item.key_id?'#'+item.key_id+(item.key_name?' · '+item.key_name:''):'未分配或无法确定'}
function errorDetails(item){showLogDetail('错误详情',{'上游 Key':errorKey(item),'模型':item.model||'—','请求 ID':item.request_id,'时间（北京）':logTime.format(new Date(item.at)),'HTTP':item.status,'方法':item.method,'请求路径':item.path,'错误内容':item.hint||item.message,...(item.hint?{'上游原文':item.message}:{})},item.request_id,'billing');autoHint()}
function renderErrors(){
  if(!errorList.rows)return;const query=$('query').value.trim().toLowerCase(),status=$('statusFilter').value,path=$('pathFilter').value.trim().toLowerCase();
  const rows=errorList.rows.filter(item=>(!errorList.related||item.request_id===errorList.related)&&(!query||[errorKey(item),item.model,item.request_id,item.method,item.path,item.message,item.hint].join(' ').toLowerCase().includes(query))&&(!path||String(item.path||'').toLowerCase().includes(path))&&(!status||String(item.status||'').startsWith(status)));
  const page=errorList.page=Math.min(errorList.page,Math.max(1,Math.ceil(rows.length/errorList.size))),start=(page-1)*errorList.size;
  $('logs').replaceChildren();for(const item of rows.slice(start,start+errorList.size)){const row=$('logs').insertRow();for(const value of [logTime.format(new Date(item.at)),errorKey(item),item.status||'—',item.method||'—',item.path||'—'])row.insertCell().textContent=value;
    const summary=row.insertCell();summary.className='errSummary';summary.textContent=item.hint||item.message;row.insertCell().append(logButton('详情',()=>errorDetails(item)));row.onclick=event=>{if(!event.target.closest('button'))errorDetails(item)}}
  $('errorTable').hidden=!rows.length;if(!errorList.failed)$('errorNotice').textContent=rows.length?'':query||path||status||errorList.related?'最近 200 条中没有匹配错误，可清空筛选。':'当前没有错误记录。';
  renderPager($('errorPager'),page,errorList.size,rows.length,number=>{errorList.page=number;renderErrors()},size=>{errorList.size=size;errorList.page=1;renderErrors()});autoHint();
}
async function loadLogs(automatic=false){
  if(automatic&&(errorList.pending||!autoEligible()))return;const revision=++errorList.revision;errorList.pending=true;
  if(!automatic)$('errorNotice').textContent='正在读取…';
  try{const rows=await api('/api/logs');if(revision!==errorList.revision||automatic&&!autoEligible())return;
    Object.assign(errorList,{rows,page:1,failed:false});$('errorRetry').hidden=true;renderErrors();
  }catch(error){if(revision!==errorList.revision)return;errorList.failed=true;$('errorNotice').textContent='读取失败：'+error.message;$('errorRetry').hidden=false;if(String(error.message).startsWith('401 '))showLogin()}
  finally{if(revision===errorList.revision)errorList.pending=false}
}
function selectTab(tab,load=true){activeTab=tab;const errors=tab==='errors';$('errorsPanel').hidden=!errors;$('requestLedger').hidden=errors;$('billingTab').setAttribute('aria-pressed',!errors);$('errorsTab').setAttribute('aria-pressed',errors);autoHint();
  if(load){if(errors&&!errorList.rows&&!errorList.pending)loadLogs();if(!errors&&!ledger.result)queryLedger()}}
function openRelated(tab,id){selectTab(tab,false);if(tab==='errors'){$('errorFilters').reset();$('query').value=id;errorList.related=id;errorList.page=1;loadLogs()}else{$('ledgerFilters').reset();$('ledgerRange').value='all';$('ledgerRequest').value=id;queryLedger()}}
$('billingTab').onclick=()=>selectTab('billing');$('errorsTab').onclick=()=>selectTab('errors');
$('errorRefresh').onclick=$('errorRetry').onclick=()=>loadLogs();$('autoRefresh').onchange=autoHint;$('logDetail').addEventListener('close',autoHint);
$('errorFilters').oninput=()=>{if($('query').value!==errorList.related)errorList.related='';errorList.page=1;renderErrors()};$('errorFilters').onsubmit=event=>event.preventDefault();
$('clearErrors').onclick=()=>{$('errorFilters').reset();errorList.related='';errorList.page=1;renderErrors()};
setInterval(()=>{if($('autoRefresh').checked)loadLogs(true)},10000);
const initialLogQuery=new URLSearchParams(location.search),initialTab=initialLogQuery.get('tab')==='errors'?'errors':'billing';
if(initialLogQuery.get('request_id'))openRelated(initialTab,initialLogQuery.get('request_id'));
else if(initialTab==='billing'&&initialLogQuery.get('period_key')){
  $('ledgerRange').value='period';$('ledgerKey').value=initialLogQuery.get('period_key');$('ledgerPricing').value='unpriced';selectTab('billing',false);
  if(initialLogQuery.has('snapshot')&&initialLogQuery.has('from_ms')&&initialLogQuery.has('until_ms')){
    const params=new URLSearchParams({pricing:'unpriced',key_id:$('ledgerKey').value});for(const field of ['snapshot','after_id','from_ms','until_ms'])if(initialLogQuery.has(field))params.set(field,initialLogQuery.get(field));
    ledger.scope={params,expected:Number(initialLogQuery.get('expected')),legacyWarning:initialLogQuery.has('legacy')};loadLedger();
  }else queryLedger();
}else selectTab(initialTab);
