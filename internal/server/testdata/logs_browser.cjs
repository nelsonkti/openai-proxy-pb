const {chromium}=require('playwright');
const assert=require('node:assert/strict');
(async()=>{
  const browser=await chromium.launch({channel:'chrome',headless:true});
  try{
    const page=await browser.newPage({extraHTTPHeaders:{'X-Admin-Key':'admin-secret'}}),errors=[];
    page.on('pageerror',error=>errors.push(error.message));page.setDefaultTimeout(7000);
    const open=path=>page.goto(process.argv[2]+'/admin/'+path),visible=selector=>page.locator(selector).waitFor({state:'visible'});
    const waitText=(selector,text)=>page.waitForFunction(([selector,text])=>document.querySelector(selector)?.textContent.includes(text),[selector,text]);
    await open('logs');await waitText('#ledgerPager','1–20 条，共 53');assert.equal(await page.locator('#ledgerRows tr').count(),20);
    await page.locator('#ledgerPager').getByText('下一页').click();await waitText('#ledgerPager','21–40');
    await page.click('#errorsTab');await waitText('#errorPager','共 200');await page.locator('#errorPager').getByText('下一页').click();await page.check('#autoRefresh');await waitText('#autoHint','暂停');
    await page.click('#billingTab');await waitText('#ledgerPager','21–40');await page.locator('#ledgerPager input').fill('3');await page.locator('#ledgerPager').getByText('跳转').click();await waitText('#ledgerPager','41–53');
    assert.equal(await page.locator('#ledgerRows tr').count(),13);assert.equal(await page.locator('#ledgerPager').getByText('下一页').isDisabled(),true);
    await page.selectOption('#ledgerPricing','unpriced');await page.locator('#ledgerFilters button').first().click();await waitText('#ledgerSummary','匹配 4 笔');await waitText('#ledgerRows','未计价');
    await page.locator('#ledgerRows button').first().click();await visible('#logDetail');await page.click('#detailRelated');await waitText('#errorPager','共 1 条');await page.locator('#logs button').click();await page.click('#detailRelated');await waitText('#ledgerPager','共 1 条');
    await page.fill('#ledgerRequest','not-in-ledger');await page.locator('#ledgerFilters button').first().click();await waitText('#ledgerPager','共 0 条');assert.equal(await page.locator('#ledgerTable').isHidden(),true);
    let costSyncs=0;
    await page.route('**/api/usage',async route=>{const response=await route.fetch();await route.fulfill({response,json:{...await response.json(),official_cost_configured:true}})});
    await page.route('**/api/usage/sync*',route=>{costSyncs++;return route.fulfill({status:500,body:'{}'})});
    await open('usage');await visible('#rows a');assert.equal(await page.locator('#requestLedger, #logDetail, #billingTitle, #syncButton, #billDetails').count(),0);
    await page.locator('#rows a').first().click();await waitText('#ledgerSummary','匹配 4 笔');assert.equal(await page.locator('#ledgerRange').inputValue(),'period');
    assert.equal(costSyncs,0);await page.unroute('**/api/usage');await page.unroute('**/api/usage/sync*');
    await page.route('**/api/usage/requests/page?*',route=>route.fulfill({status:500,body:'{}'}));await page.click('#ledgerRefresh');await visible('#ledgerRetry');assert.equal(await page.locator('#ledgerRows tr').count(),4);
    await page.unroute('**/api/usage/requests/page?*');await page.click('#ledgerRetry');await page.waitForFunction(()=>document.querySelector('#ledgerHint').textContent==='');
    let release,arrived;const slow=new Promise(resolve=>release=resolve),started=new Promise(resolve=>arrived=resolve);
    await page.route('**/api/usage/requests/page?*',async route=>{if(new URL(route.request().url()).searchParams.get('pricing')==='priced'){arrived();await slow}await route.continue()});
    await page.selectOption('#ledgerPricing','priced');await page.locator('#ledgerFilters button').first().click();await started;
    await page.selectOption('#ledgerPricing','unpriced');await page.locator('#ledgerFilters button').first().click();await page.waitForFunction(()=>document.querySelector('#ledgerHint').textContent==='');
    const delayed=page.waitForResponse(response=>response.url().includes('pricing=priced'));release();await (await delayed).finished();await waitText('#ledgerSummary','匹配 4 笔');await page.unroute('**/api/usage/requests/page?*');
    await open('logs?tab=errors');await waitText('#errorPager','共 200');await page.fill('#query','not-an-error');await waitText('#errorNotice','没有匹配错误');assert.equal(await page.locator('#errorTable').isHidden(),true);
    await page.click('#clearErrors');await page.route('**/api/logs',route=>route.fulfill({status:500,body:'{}'}));await page.click('#errorRefresh');await visible('#errorRetry');assert.equal(await page.locator('#logs tr').count(),20);
    await page.unroute('**/api/logs');await page.route('**/api/logs',route=>route.fulfill({json:[]}));await page.click('#errorRetry');await waitText('#errorNotice','当前没有错误记录');
    await page.setViewportSize({width:390,height:800});await page.click('#billingTab');await waitText('#ledgerPager','共 53 条');assert.equal(await page.locator('#ledgerPager input').isHidden(),true);
    assert.deepEqual(errors,[]);
  }finally{await browser.close()}
})().catch(error=>{console.error(error);process.exitCode=1});
