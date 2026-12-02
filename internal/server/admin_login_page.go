package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const adminLoginPage = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OpenAI Proxy · 管理登录</title>
<style>:root{font:14px system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;color:#172033;background:#f5f7fb}*{box-sizing:border-box}body{margin:0}main{max-width:420px;margin:10vh auto;padding:20px}.card{background:#fff;border:1px solid #dfe5ef;border-radius:14px;padding:24px;box-shadow:0 2px 8px #1720330d}h1{margin-top:0}.muted{color:#667085}.error{color:#b42318;min-height:20px}.field{display:grid;gap:7px;margin:14px 0}label{font-weight:600}input{width:100%;border:1px solid #cbd5e1;border-radius:8px;padding:10px;font:inherit}button{border:0;border-radius:8px;padding:10px 14px;cursor:pointer;background:#2563eb;color:#fff;font:inherit}button:disabled{opacity:.55;cursor:wait}</style></head>
<body><main><section class="card"><h1>OpenAI Proxy</h1><p class="muted">登录后管理上游秘钥池。</p><form id="loginForm"><div class="field"><label for="apiKey">管理员秘钥</label><input id="apiKey" type="password" autocomplete="current-password" required autofocus></div><button id="loginButton" type="submit">登录</button><p id="loginError" class="error"></p></form></section></main>
<script>const base=__ADMIN_BASE__,next=__ADMIN_NEXT__;async function login(event){event.preventDefault();const button=document.getElementById('loginButton'),error=document.getElementById('loginError');button.disabled=true;error.textContent='';try{const response=await fetch(base+'/api/login',{method:'POST',credentials:'same-origin',headers:{'Content-Type':'application/json'},body:JSON.stringify({api_key:document.getElementById('apiKey').value})});let data=null;try{data=await response.json()}catch(e){}if(!response.ok)throw new Error(data&&data.error&&data.error.message||'登录失败');location.replace(base+next+location.search)}catch(err){error.textContent=err.message}finally{button.disabled=false}}document.getElementById('loginForm').addEventListener('submit',login);</script></body></html>`

func (s *Server) writeAdminLoginPage(writer http.ResponseWriter, next string) {
	base, _ := json.Marshal(s.configSnapshot().Admin.Path)
	nextJSON, _ := json.Marshal(next)
	page := strings.ReplaceAll(adminLoginPage, "__ADMIN_BASE__", string(base))
	page = strings.ReplaceAll(page, "__ADMIN_NEXT__", string(nextJSON))
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, page)
}
