package server

const adminLedgerSection = `<section class="card"><details id="requestLedger" ontoggle="if(this.open&&!ledgerLoaded)loadLedger()">
<summary>逐笔请求与计费明细</summary><p class="muted">按最新入账顺序展示本地账本。缓存 Token 已包含在输入中；未计价不等于零元。清零不删除历史明细。</p>
<button id="ledgerRefresh" onclick="loadLedger()">刷新</button> <span role="status" id="ledgerHint"></span>
<div class="tableWrap"><table><thead><tr><th>时间（北京）</th><th>本地 Key</th><th>模型</th><th>HTTP</th><th>输入</th><th>其中缓存</th><th>输出</th><th>本地估算（USD）</th><th>请求 ID</th></tr></thead><tbody id="ledgerRows"></tbody></table></div>
<button id="ledgerMore" hidden onclick="loadLedger(true)">加载更早记录</button></details></section>`

const adminLedgerScript = `const usd=new Intl.NumberFormat('en-US',{style:'currency',currency:'USD',minimumFractionDigits:2,maximumFractionDigits:6});
function money(amount){return amount!==0&&Math.abs(amount)<0.000001?(amount<0?'−':'')+'< $0.000001':usd.format(amount)}
const ledgerTime=new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false});
const pricingReasons={no_usage:'未返回用量',unknown_model:'无该模型费率',upstream_error:'非成功响应',unsupported_tier:'未收录该服务档位',long_context:'未收录该长上下文费率',usage_breakdown:'用量拆分不足'};
let ledgerLoaded=false,ledgerBusy=false,ledgerCursor=0;
async function loadLedger(older=false){
  if(ledgerBusy)return;ledgerBusy=true;$('ledgerMore').disabled=true;$('ledgerRefresh').disabled=true;$('ledgerHint').textContent='正在读取…';
  try{const result=await api('/api/usage/requests'+(older?'?before='+ledgerCursor:''));const records=result.requests;
    if(!older)$('ledgerRows').replaceChildren();
    for(const record of records){const row=$('ledgerRows').insertRow();
      const estimate=record.estimated_nano_usd==null?'未计价：'+(pricingReasons[record.pricing_status]||record.pricing_status):money(record.estimated_nano_usd/1e9);
      for(const value of [ledgerTime.format(record.completed_at_ms),'#'+record.key_id,record.model||'未提供',record.http_status,record.prompt_tokens,record.cached_tokens,record.completion_tokens,estimate,record.request_id||'—'])row.insertCell().textContent=value;
      ledgerCursor=record.id
    }
    ledgerLoaded=true;$('ledgerMore').hidden=records.length<50;$('ledgerHint').textContent=$('ledgerRows').rows.length?'已显示 '+$('ledgerRows').rows.length+' 笔':'暂无请求记录';
  }catch(error){$('ledgerHint').textContent='读取失败：'+error.message;if(String(error.message).startsWith('401 '))showLogin()}finally{ledgerBusy=false;$('ledgerMore').disabled=false;$('ledgerRefresh').disabled=false}
}`
