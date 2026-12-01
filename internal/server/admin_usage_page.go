package server

var adminUsagePage = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OpenAI Proxy · 用量统计</title>
<style>
:root{font:14px system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;color:#172033;background:#f5f7fb}*{box-sizing:border-box}body{margin:0}body.authPending #login,body.authPending #app{visibility:hidden}.authLoading{position:fixed;inset:0;display:grid;place-items:center;color:#667085}.card{background:#fff;border:1px solid #dfe5ef;border-radius:14px;padding:20px;margin-bottom:16px;box-shadow:0 2px 8px #1720330d}.center{max-width:420px;margin:10vh auto}h1,h2,p{margin-top:0}.toolbar{display:flex;align-items:center;gap:10px;flex-wrap:wrap}.toolbar h1,.toolbar h2{flex:1;margin:0}.muted{color:#667085}.error{color:#b42318}.hidden{display:none!important}.notice{padding:11px 13px;border-radius:8px;background:#eff6ff;color:#1d4ed8;margin:12px 0}.warning{background:#fff7ed;color:#9a3412}.nav{display:flex;gap:8px;align-items:center}.nav a{color:#2563eb;text-decoration:none;padding:7px 9px;border-radius:7px}.nav a.active{background:#eff6ff;font-weight:600}.stats{display:grid;grid-template-columns:repeat(5,1fr);gap:12px}.stat{border:1px solid #e5eaf2;border-radius:10px;padding:14px}.stat strong{display:block;font-size:22px;margin-top:5px}.tableWrap{overflow-x:auto}table{border-collapse:collapse;width:100%;min-width:1100px}th,td{border-bottom:1px solid #edf0f5;padding:12px 10px;text-align:left;vertical-align:top}th{font-size:12px;color:#667085;white-space:nowrap}button{border:0;border-radius:8px;padding:9px 13px;cursor:pointer;background:#2563eb;color:#fff;font:inherit}button.secondary{background:#64748b}button.danger{background:#b42318}button:disabled{opacity:.55;cursor:wait}.actions{display:flex;gap:6px;flex-wrap:wrap}.subline{font-size:12px;color:#667085;margin-top:4px}@media(max-width:900px){main{padding:10px}.stats{grid-template-columns:repeat(2,1fr)}.card{padding:16px}}
</style></head><body class="authPending"><div id="authLoading" class="authLoading">正在验证登录状态…</div><main>
<section id="login" class="card center"><h1>OpenAI Proxy</h1><p class="muted">登录后查看用量统计。</p><form onsubmit="login(event)"><input id="apiKey" type="password" autocomplete="current-password" required autofocus><button id="loginButton" type="submit">登录</button><p id="loginError" class="error"></p></form></section>
<div id="app" class="hidden"><section class="card"><div class="toolbar"><h1>用量统计</h1><nav class="nav"><a id="keysLink" href="#">秘钥池</a><a class="active" href="#">用量统计</a><a id="logsLink" href="#">运行日志</a></nav><button class="secondary" onclick="logout()">退出登录</button></div><p class="muted">本地 Token 按每个 Key 的自定义周期统计；每月第几日 00:00（北京时间）自动开始新周期。官网费用仍按 OpenAI 官方自然月账单口径展示。</p></section>
<section class="stats"><div class="stat"><span class="muted">请求次数</span><strong id="requests">0</strong></div><div class="stat"><span class="muted">总 Token</span><strong id="tokens">0</strong></div><div class="stat"><span class="muted">输入 Token</span><strong id="prompt">0</strong></div><div class="stat"><span class="muted">输出 Token</span><strong id="completion">0</strong></div><div class="stat"><span class="muted">官网费用</span><strong id="cost">未同步</strong></div></section>
<section class="card"><div class="toolbar"><div><h2>周期与操作</h2><p id="periodHint" class="muted"></p></div><button class="secondary" id="syncButton" onclick="syncCosts()">同步官网费用</button><button class="danger" onclick="resetSelected()">清零选中</button><button class="danger" onclick="resetAll()">全部清零</button></div><div id="notice" class="notice">本地清零只影响本项目记录，不会删除 OpenAI 官网账单。</div></section>
<section class="card"><div class="toolbar"><h2>每个 Key 的统计</h2><span id="count" class="muted"></span></div><div class="tableWrap"><table><thead><tr><th><input id="selectAll" type="checkbox" onchange="toggleAll(this.checked)"></th><th>Key</th><th>请求</th><th>输入 Token</th><th>输出 Token</th><th>总 Token</th><th>官网费用</th><th>清零日</th><th>当前周期</th><th>下次清零</th><th>操作</th></tr></thead><tbody id="rows"></tbody></table></div></section></div></main>
<script>
const base=window.location.pathname.replace(/\/usage\/?$/,''),$=id=>document.getElementById(id);$('keysLink').href=base||'/admin';$('logsLink').href=(base||'/admin')+'/logs';let latest=null,selected=new Set();
async function api(path,opt={}){opt.credentials='same-origin';opt.headers=Object.assign({'Content-Type':'application/json'},opt.headers||{});const r=await fetch(base+path,opt);let data=null;try{data=await r.json()}catch(e){}if(!r.ok)throw new Error((r.status===401?'401 ':'')+(data&&data.error&&data.error.message||'请求失败（HTTP '+r.status+'）'));return data}
function showLogin(){$('authLoading').classList.add('hidden');$('app').classList.add('hidden');$('login').classList.remove('hidden');document.body.classList.remove('authPending','authenticated')}function showApp(){$('authLoading').classList.add('hidden');$('login').classList.add('hidden');$('app').classList.remove('hidden');document.body.classList.remove('authPending');document.body.classList.add('authenticated')}
async function login(e){e.preventDefault();$('loginButton').disabled=true;try{await api('/api/login',{method:'POST',body:JSON.stringify({api_key:$('apiKey').value})});showApp();await load()}catch(err){$('loginError').textContent=err.message;showLogin()}finally{$('loginButton').disabled=false}}
async function logout(){try{await api('/api/logout',{method:'POST'})}finally{location.reload()}}
const countUnits=[[1,''],[1e3,'k'],[1e6,'M'],[1e8,'亿'],[1e12,'万亿']];
const exactCount=new Intl.NumberFormat('zh-CN'), usd=new Intl.NumberFormat('en-US',{style:'currency',currency:'USD',minimumFractionDigits:2,maximumFractionDigits:6});
let billingConfigured=false,syncingCosts=false;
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
function money(amount){return amount!==0&&Math.abs(amount)<0.000001?(amount<0?'−':'')+'< $0.000001':usd.format(amount)}
function dt(v){if(!v)return '-';return new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',hour12:false}).format(new Date(v)).replace(/\//g,'-')}
function esc(v){return String(v||'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}
function keyCost(keyID){
  if(!latest.official_cost_synced_at)return billingConfigured?'未同步':'未配置账单';
  if(!keyID)return '未绑定 Key ID';
  const costs=latest.official_cost_by_key||{};
  return Object.hasOwn(costs,keyID)?money(costs[keyID]):'账单未匹配';
}
function render(data){
  latest=data||{};const totals=latest.total||{}, syncedAt=latest.official_cost_synced_at;
  for(const [id,field] of Object.entries({requests:'requests',tokens:'total_tokens',prompt:'prompt_tokens',completion:'completion_tokens'}))$(id).innerHTML=countMarkup(totals[field]);
  $('cost').textContent=syncedAt?money(latest.official_cost_usd):(billingConfigured?'未同步':'未配置账单');
  $('periodHint').textContent=(syncedAt?'组织账单最后同步：'+dt(syncedAt)+'（北京时间）。':'')+(billingConfigured?'打开此页会同步本月组织账单，也可手动刷新。单个 Key 请在秘钥池绑定同一组织的官方 Key ID；未匹配不是零费用。':'请在配置文件顶层或服务环境变量中设置 OPENAI_ADMIN_API_KEY，重启后同步官网费用。');
  $('syncButton').disabled=!billingConfigured||syncingCosts;
  if(latest.official_cost_error)notice('官网费用同步失败：'+latest.official_cost_error+'；本地 Token 统计不受影响。',true);
  const keys=window.keys||[];$('count').textContent=keys.length+' 个 Key';
  $('rows').innerHTML=keys.length?keys.map(key=>{
    const id=String(key.id),usage=(latest.keys||{})[id]||{},period=(latest.key_periods||{})[id]||{};
    const counts=[usage.requests,usage.prompt_tokens,usage.completion_tokens,usage.total_tokens].map(value=>'<td>'+countMarkup(value)+'</td>').join('');
    return '<tr><td><input type="checkbox" '+(selected.has(key.id)?'checked':'')+' onchange="toggle('+key.id+',this.checked)"></td><td><strong>'+esc(key.name||'未命名 Key')+'</strong><div class="subline">'+esc(key.upstream_key||'')+'</div></td>'+counts+'<td>'+esc(keyCost(key.openai_key_id))+'</td><td>每月 '+(period.reset_day||key.usage_reset_day||1)+' 日</td><td>'+dt(period.period_start)+' 起</td><td>'+dt(period.next_reset_at)+'</td><td><button class="danger" onclick="resetOne('+key.id+')">清零</button></td></tr>'
  }).join(''):'<tr><td colspan="11" class="muted">暂无 Key 统计</td></tr>'
}
function toggle(id,on){on?selected.add(id):selected.delete(id)}function toggleAll(on){(window.keys||[]).forEach(k=>on?selected.add(k.id):selected.delete(k.id));render(latest)}
async function reset(ids,label,allowEmpty=false){if(!ids.length&&!allowEmpty)return alert('请先选择 Key');if(!confirm('确定'+label+'？清零后不可恢复，官网账单不受影响。'))return;try{let d=await api('/api/usage/reset',{method:'POST',body:JSON.stringify({key_ids:ids})});selected.clear();render(d.usage);notice('已'+label)}catch(e){notice(e.message,true)}}function resetOne(id){reset([id],'清零该 Key')}function resetSelected(){reset(Array.from(selected),'清零选中 Key')}function resetAll(){reset([],'清零全部 Key',true)}
function notice(text,bad){$('notice').className='notice'+(bad?' warning':'');$('notice').textContent=text}
async function syncCosts(automatic=false){
  if(syncingCosts||!billingConfigured)return;
  syncingCosts=true;const button=$('syncButton');button.disabled=true;button.textContent='正在同步…';
  try{const result=await api('/api/usage/sync'+(automatic?'?auto=1':''),{method:'POST'});render(result.usage);if(!result.usage.official_cost_error)notice('官网费用已同步')}
  catch(error){notice('官网费用同步失败：'+error.message+'；本地 Token 统计不受影响。',true)}
  finally{syncingCosts=false;button.disabled=!billingConfigured;button.textContent='同步官网费用'}
}
async function load(){try{const status=await api('/api/usage');window.keys=status.keys||[];billingConfigured=status.official_cost_configured;render(status.usage);showApp();if(billingConfigured)syncCosts(true)}catch(error){if(String(error.message).includes('401'))showLogin();else {showApp();notice(error.message,true)}}}load();
</script></body></html>`
