const {chromium}=require('playwright');
const assert=require('node:assert/strict');
(async()=>{
  const browser=await chromium.launch({channel:'chrome',headless:true});
  try{
    const page=await browser.newPage({extraHTTPHeaders:{'X-Admin-Key':'admin-secret'}});
    const edit=()=>page.locator('#key-row-1').getByText('编辑').click();
    const open=async()=>{await edit();await page.check('#changeProxy')};
    const save=async()=>{const sent=page.waitForRequest(request=>request.method()==='PUT'&&request.url().endsWith('/keys/1'));await page.click('#saveButton');await page.locator('#drawerShade').waitFor({state:'hidden'});return (await sent).postDataJSON()};
    await page.goto(process.argv[2]+'/admin');await open();
    await page.fill('#proxy','http://127.0.0.1:7890');assert.equal((await save()).proxy_changed,true);
    await page.reload();await open();assert.equal(await page.inputValue('#proxy'),'http://127.0.0.1:7890');assert.equal((await save()).proxy_changed,false);
    await open();await page.fill('#proxy','');await page.selectOption('#strategy','failover');
    const pool='http://127.0.0.1:7890\nsocks5h://test:secret@localhost:1080';
    await page.fill('#proxies',pool);await save();await page.reload();await open();
    const stored=await page.inputValue('#proxies');assert.equal(await page.inputValue('#strategy'),'failover');assert.equal(stored.split('\n')[0],'http://127.0.0.1:7890');assert.match(stored,/localhost:1080/);assert.ok(!stored.includes('secret'));
    await page.selectOption('#strategy','round_robin');await save();
    await page.route('**/keys/1/proxy',route=>route.abort());await edit();await page.getByText('代理配置读取失败',{exact:false}).waitFor();assert.ok(await page.isDisabled('#changeProxy'));assert.equal((await save()).proxy_changed,false);
    await page.unroute('**/keys/1/proxy');await open();assert.equal(await page.inputValue('#strategy'),'round_robin');assert.equal(await page.inputValue('#proxies'),stored);
    await page.fill('#proxies','');await page.selectOption('#strategy','fixed');await save();await open();assert.equal(await page.inputValue('#proxies'),'');assert.equal(await page.inputValue('#proxy'),'');
  }finally{await browser.close()}
})().catch(error=>{console.error(error);process.exitCode=1});
