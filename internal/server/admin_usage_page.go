package server

var adminUsagePage = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OpenAI Proxy · 用量统计</title>
<style>
:root{font:14px system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;color:#172033;background:#f5f7fb}*{box-sizing:border-box}body{margin:0}body.authPending #login,body.authPending #app{visibility:hidden}.authLoading{position:fixed;inset:0;display:grid;place-items:center;color:#667085}.card{background:#fff;border:1px solid #dfe5ef;border-radius:14px;padding:20px;margin-bottom:16px;box-shadow:0 2px 8px #1720330d}.center{max-width:420px;margin:10vh auto}h1,h2,p{margin-top:0}.toolbar{display:flex;align-items:center;gap:10px;flex-wrap:wrap}.toolbar h1,.toolbar h2{flex:1;margin:0}.muted{color:#667085}.error{color:#b42318}.hidden{display:none!important}.notice{padding:11px 13px;border-radius:8px;background:#eff6ff;color:#1d4ed8;margin:12px 0}.warning{background:#fff7ed;color:#9a3412}.nav{display:flex;gap:8px;align-items:center}.nav a{color:#2563eb;text-decoration:none;padding:7px 9px;border-radius:7px}.nav a.active{background:#eff6ff;font-weight:600}.stats{display:grid;grid-template-columns:repeat(5,1fr);gap:12px}.stat{border:1px solid #e5eaf2;border-radius:10px;padding:14px}.stat strong{display:block;font-size:22px;margin-top:5px}.tableWrap{overflow-x:auto}table{border-collapse:collapse;width:100%;min-width:1100px}th,td{border-bottom:1px solid #edf0f5;padding:12px 10px;text-align:left;vertical-align:top}th{font-size:12px;color:#667085;white-space:nowrap}button{border:0;border-radius:8px;padding:9px 13px;cursor:pointer;background:#2563eb;color:#fff;font:inherit}button.secondary{background:#64748b}button.danger{background:#b42318}button:disabled{opacity:.55;cursor:wait}.actions{display:flex;gap:6px;flex-wrap:wrap}.subline{font-size:12px;color:#667085;margin-top:4px}@media(max-width:900px){main{padding:10px}.stats{grid-template-columns:repeat(2,1fr)}.card{padding:16px}}
.sectionHead,.resetBar{display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap}.sectionHead h2,.sectionHead p,.resetBar p{margin:0}.sectionHead p{margin-top:4px}.resetBar{margin:12px 0;padding:10px 0;border-block:1px solid #edf0f5}.resetBar .actions{gap:8px}.resetBar button:disabled,button.resetOne:disabled{cursor:not-allowed}button.quietDanger{color:#a32519;background:#fff;border:1px solid #ebc3bd}summary:focus-visible,button:focus-visible{outline:2px solid #2563eb;outline-offset:2px}
</style></head><body class="authPending"><div id="authLoading" class="authLoading">正在验证登录状态…</div><main>
<section id="login" class="card center"><h1>OpenAI Proxy</h1><p class="muted">登录后查看用量统计。</p><form onsubmit="login(event)"><input id="apiKey" type="password" autocomplete="current-password" required autofocus><button id="loginButton" type="submit">登录</button><p id="loginError" class="error"></p></form></section>
<div id="app" class="hidden"><section class="card"><div class="toolbar"><h1>用量统计</h1><nav class="nav"><a id="keysLink" href="#">秘钥池</a><a class="active" href="#">用量统计</a><a id="logsLink" href="#">运行日志</a></nav><button class="secondary" onclick="logout()">退出登录</button></div><p class="muted">每个 Key 可单独设置每月第几日清零，用量和本地估算费用从该日 00:00（北京时间）开始新周期。</p><div id="notice" class="notice hidden" role="status"></div></section>
<section class="stats"><div class="stat"><span class="muted">请求次数</span><strong id="requests">0</strong></div><div class="stat"><span class="muted">总 Token</span><strong id="tokens">0</strong></div><div class="stat"><span class="muted">输入 Token</span><strong id="prompt">0</strong></div><div class="stat"><span class="muted">输出 Token</span><strong id="completion">0</strong></div><div class="stat"><span class="muted">本地估算费用（USD）</span><strong id="localCost">—</strong><div class="subline" id="coverage"></div></div></section>
<section class="card"><details><summary>查看固定模型单价（USD / 百万 Token）</summary><p class="muted">下表是当前生效的本地标准费率。更新配置目录的 model_prices.json 并重启后，只影响新请求。</p><div class="tableWrap"><table><thead><tr><th>模型</th><th>输入</th><th>缓存输入</th><th>输出</th><th>缓存写入 30 分钟 / 12 小时</th><th>图像输入 / 缓存</th><th>长上下文</th></tr></thead><tbody id="priceRows"></tbody></table></div></details></section>
<section class="card"><div class="sectionHead"><h2>每个 Key 的统计</h2><span id="count" class="muted"></span></div><div class="resetBar"><p class="muted">清零只重置当前周期汇总，历史请求明细会保留。</p><div class="actions"><button id="resetSelected" class="quietDanger" onclick="resetSelected()" disabled>清零选中</button><button id="resetAll" class="quietDanger" onclick="resetAll()" disabled>全部清零</button></div></div><div id="resetNotice" class="notice hidden" role="status"></div>
<p id="estimateSummary"></p><div class="tableWrap"><table><thead><tr><th><input id="selectAll" aria-label="选择全部 Key" type="checkbox" onchange="toggleAll(this.checked)"></th><th>Key</th><th>请求</th><th>输入 Token</th><th>输出 Token</th><th>总 Token</th><th>本地 Token 估算（USD）</th><th>清零日</th><th>当前周期</th><th>下次清零</th><th>操作</th></tr></thead><tbody id="rows"></tbody></table></div></section>
</div></main>
<script>
const base=window.location.pathname.replace(/\/usage\/?$/,''),$=id=>document.getElementById(id);$('keysLink').href=base||'/admin';$('logsLink').href=(base||'/admin')+'/logs';let latest=null,selected=new Set();
async function api(path,opt={}){opt.credentials='same-origin';opt.headers=Object.assign({'Content-Type':'application/json'},opt.headers||{});const r=await fetch(base+path,opt);let data=null;try{data=await r.json()}catch(e){}if(!r.ok)throw new Error((r.status===401?'401 ':'')+(data&&data.error&&data.error.message||'请求失败（HTTP '+r.status+'）'));return data}
function showLogin(){$('authLoading').classList.add('hidden');$('app').classList.add('hidden');$('login').classList.remove('hidden');document.body.classList.remove('authPending','authenticated')}function showApp(){$('authLoading').classList.add('hidden');$('login').classList.add('hidden');$('app').classList.remove('hidden');document.body.classList.remove('authPending');document.body.classList.add('authenticated')}
async function login(e){e.preventDefault();$('loginButton').disabled=true;try{await api('/api/login',{method:'POST',body:JSON.stringify({api_key:$('apiKey').value})});showApp();await load()}catch(err){$('loginError').textContent=err.message;showLogin()}finally{$('loginButton').disabled=false}}
async function logout(){try{await api('/api/logout',{method:'POST'})}finally{location.reload()}}
const countUnits=[[1,''],[1e3,'k'],[1e6,'M'],[1e8,'亿'],[1e12,'万亿']];
const exactCount=new Intl.NumberFormat('zh-CN');
let resetting=false;
function compactCount(value){
  const count=Number(value||0);
  for(let index=countUnits.length-1;index>=1;index--){
    const [scale,suffix]=countUnits[index];if(count<scale)continue;
    const rounded=Math.round(count/scale*100)/100,next=countUnits[index+1];
    return next&&rounded*scale>=next[0]?'1'+next[1]:String(rounded)+suffix
  }
  return String(count)
}
function countMarkup(value){return '<span title="'+exactCount.format(value||0)+'">'+compactCount(value)+'</span>'}
function dt(v){if(!v)return '-';return new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',hour12:false}).format(new Date(v)).replace(/\//g,'-')}
function esc(v){return String(v||'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}
function estimateMarkup(id,estimate,requests){
  const priced=estimate?.priced_requests||0,missing=(requests||0)-priced;
  const amount=money((estimate?.nano_usd||0)/1e9);
  if(missing<=0)return amount;
  const scope=currentPeriodScope(id,latest),params=scope.params;params.set('period_key',id);
  if(!scope.legacyWarning)params.set('expected',missing);else params.set('legacy','1');
  return (priced?amount+' · ':'')+'<a href="'+esc(base+'/logs?'+params.toString())+'">'+missing+' 笔未计价</a>';
}
function renderPrices(prices){
  const rows=$('priceRows'),price=value=>value?money(value/1000):'—';rows.replaceChildren();
  for(const model of Object.keys(prices).sort()){
    const rates=prices[model],row=rows.insertRow();
    for(const value of [model,price(rates.input),price(rates.cached),price(rates.output),price(rates.write_30m)+' / '+price(rates.write_12h),price(rates.image_input)+' / '+price(rates.cached_image),rates.long_context_272k?'输入超 272k：输入及缓存 ×2，输出 ×1.5':'—'])row.insertCell().textContent=value;
  }
}
` + billingHelpersScript + `
function render(data){
  latest=data||{};const totals=latest.total||{};
  for(const [id,field] of Object.entries({requests:'requests',tokens:'total_tokens',prompt:'prompt_tokens',completion:'completion_tokens'}))$(id).innerHTML=countMarkup(totals[field]);
  const estimate=latest.local_estimate||{},priced=estimate.priced_requests||0,requests=totals.requests||0;
  $('localCost').textContent=requests&&!priced?'未计价':money((estimate.nano_usd||0)/1e9);
  $('coverage').textContent='已计价 '+priced+' / '+requests+' 笔';
  const keys=window.keys||[];$('count').textContent=keys.length+' 个 Key';
  $('estimateSummary').textContent=priced<requests?'点击 Key 的「未计价」笔数，查看本周期的请求和原因；只有历史汇总的用量无法补算。':'按本地固定单价估算，无需绑定官方 Key。';
  $('rows').innerHTML=keys.length?keys.map(key=>{
    const id=String(key.id),usage=(latest.keys||{})[id]||{},period=(latest.key_periods||{})[id]||{};
    const counts=[usage.requests,usage.prompt_tokens,usage.completion_tokens,usage.total_tokens].map(value=>'<td>'+countMarkup(value)+'</td>').join('');
    return '<tr><td><input type="checkbox" aria-label="选择 Key #'+key.id+'" '+(selected.has(key.id)?'checked':'')+' onchange="toggle('+key.id+',this.checked)"></td><td><strong>'+esc(key.name||'未命名 Key')+'</strong><div class="subline">'+esc(key.upstream_key||'')+'</div></td>'+counts+'<td>'+estimateMarkup(id,latest.estimates_by_key?.[id],usage.requests)+'</td><td>每月 '+(period.reset_day||key.usage_reset_day||1)+' 日</td><td>'+dt(period.period_start)+' 起</td><td>'+dt(period.next_reset_at)+'</td><td><button class="quietDanger resetOne" onclick="resetOne('+key.id+')">清零</button></td></tr>'
  }).join(''):'<tr><td colspan="11" class="muted">暂无 Key 统计</td></tr>';updateSelection()
}
function updateSelection(){
  const count=(window.keys||[]).length;
  $('selectAll').checked=count>0&&selected.size===count;$('selectAll').indeterminate=selected.size>0&&selected.size<count;$('selectAll').disabled=resetting||!count;
  $('resetSelected').textContent=selected.size?'清零选中（'+selected.size+'）':'清零选中';$('resetSelected').disabled=resetting||!selected.size;$('resetAll').disabled=resetting||!count;
  for(const button of $('rows').querySelectorAll('.resetOne'))button.disabled=resetting;
  for(const box of $('rows').querySelectorAll('input'))box.disabled=resetting;
}
function toggle(id,on){on?selected.add(id):selected.delete(id);updateSelection()}
function toggleAll(on){selected=new Set(on?(window.keys||[]).map(key=>key.id):[]);for(const box of $('rows').querySelectorAll('input'))box.checked=on;updateSelection()}
async function reset(ids,label,all=false){
  if(resetting||(!all&&!ids.length)||!confirm('确定'+label+'的本地用量？此操作不可撤销，历史请求明细会保留。'))return;
  resetting=true;updateSelection();
  try{const result=await api('/api/usage/reset',{method:'POST',body:JSON.stringify({key_ids:ids})});selected.clear();render(result.usage);notice('已'+label,false,'resetNotice')}
  catch(error){notice(error.message,true,'resetNotice')}
  finally{resetting=false;updateSelection()}
}
function resetOne(id){reset([id],'清零 Key #'+id)}function resetSelected(){reset(Array.from(selected),'清零选中的 '+selected.size+' 个 Key')}function resetAll(){reset([],'清零全部 '+(window.keys||[]).length+' 个 Key',true)}
function notice(text,bad,target='notice'){const element=$(target);element.className='notice'+(bad?' warning':'');element.textContent=text}
async function load(){try{const status=await api('/api/usage');window.keys=status.keys||[];renderPrices(status.model_rates_nano_usd_per_token||{});render(status.usage);showApp()}catch(error){if(String(error.message).includes('401'))showLogin();else {showApp();notice(error.message,true)}}}load();
</script></body></html>`
