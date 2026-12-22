'use strict';
// Run from the shared project directory. All data, QR payloads and Parse rows
// are isolated fixtures. All browser traffic is fulfilled locally or rejected.
const { chromium } = require('playwright-core');
const { createECDH, createCipheriv, createDecipheriv, randomBytes, hkdfSync } = require('node:crypto');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const remote = resolve(process.argv[2] || 'remote-site');
const assets = new Map(Object.entries({
  'index.html':'text/html; charset=utf-8', 'style.css':'text/css', 'mark.png':'image/png',
  'config.js':'text/javascript', 'api.js':'text/javascript', 'ui.js':'text/javascript'
}).map(([file, contentType])=>[file,{body:readFileSync(resolve(file==='mark.png'?resolve(__dirname,'../web'):remote,file)), contentType}]));
const site = 'https://phone.invalid/remote/';
const bytes = val=>Buffer.from(val,'base64url');
const encoded = val=>Buffer.from(JSON.stringify(val)).toString('base64url');
function pack(key,label,data) {
  const iv=randomBytes(12), cipher=createCipheriv('aes-256-gcm',key,iv);
  cipher.setAAD(Buffer.from(label));
  return Buffer.concat([iv,cipher.update(JSON.stringify(data)),cipher.final(),cipher.getAuthTag()]).toString('base64url');
}
function unpack(key,label,data) {
  const raw=bytes(data), decipher=createDecipheriv('aes-256-gcm',key,raw.subarray(0,12));
  decipher.setAAD(Buffer.from(label));
  decipher.setAuthTag(raw.subarray(-16));
  return JSON.parse(Buffer.concat([decipher.update(raw.subarray(12,-16)),decipher.final()]));
}
function machine(suffix, mode, engine, online) {
  const name='测试 Mac '+suffix, id=randomBytes(24).toString('base64url');
  const secret=randomBytes(32), peer=createECDH('prime256v1'), pub=peer.generateKeys().toString('base64url');
  const endpoint={url:'https://mock-inbox.relay.invalid/parse/classes/AmooDesk2InboxTest/Row'+suffix, app:'sample', session:'fixture-'+suffix};
  const row={link:id}, submitted=[];
  const qr=encoded({id,pub,secret:secret.toString('base64url'),expires:Date.now()+120000,endpoint});
  let key;
  function receive(data) {
    if (data.hello) {
      assert.equal(row.hello,undefined);
      const hello=unpack(secret,id+'/hello',data.hello);
      const shared=peer.computeSecret(bytes(hello.pub));
      key=Buffer.from(hkdfSync('sha256',shared,id,'AmooDesk2/pair',32));
      row.hello=data.hello;
      row.screen=pack(key,id+'/status',{id,name,mode,engines:[engine],lastSeen:Date.now()-(online?0:120000)});
    } else {
      const orders=unpack(key,id+'/orders',data.order);
      assert.equal(orders.length,1);
      submitted.push(orders[0]);
      row.order=data.order;
    }
  }
  function respond(status,result) {
    assert.equal(submitted.length,1);
    row.answer=pack(key,id+'/answer',[{...submitted[0],status,result}]);
  }
  return {id,name,endpoint,qr,mode,engine,online,submitted,row,receive,respond};
}
async function run(browser,width,mode) {
  const a=machine('A',mode,'codex',true), b=machine('B','write','dsh',false);
  const macs=[a,b], failures=[], password=randomBytes(18).toString('base64url');
  const context=await browser.newContext({viewport:{width,height:844},deviceScaleFactor:2,isMobile:true,hasTouch:true,
    offline:true,serviceWorkers:'block',locale:'zh-CN'});
  let paused;
  await context.route('**/*',async route=>{
    const req=route.request(), url=req.url();
    try {
      if (url.startsWith(site)) {
        const file=url.slice(site.length)||'index.html';
        assert(assets.has(file),'unrecognized asset');
        return await route.fulfill(assets.get(file));
      }
      const device=macs.find(d=>d.endpoint.url===url);
      assert(device,'unrecognized URL blocked');
      const headers={'access-control-allow-origin':new URL(site).origin,'access-control-allow-methods':'GET, PUT, OPTIONS',
        'access-control-allow-headers':'X-Parse-Session-Token, X-Parse-Application-Id, Content-Type'};
      if(req.method()==='OPTIONS') return await route.fulfill({status:204,headers});
      assert.equal(req.headers()['x-parse-session-token'],device.endpoint.session);
      assert.equal(req.headers()['x-parse-application-id'],device.endpoint.app);
      assert(['GET','PUT'].includes(req.method()));
      if(req.method()==='PUT') device.receive(req.postDataJSON());
      const body=JSON.stringify(req.method()==='GET'?device.row:{updatedAt:new Date().toISOString()});
      if(paused?.device===device && paused.method===req.method()){
        const block=paused;
        paused=null;
        block.start();
        await block.wait;
      }
      await route.fulfill({headers,body,contentType:'application/json'});
    } catch(e) {failures.push(e);await route.abort().catch(()=>{});}
  });
  function blockNext(device,method){
    const start=Promise.withResolvers(), stop=Promise.withResolvers();
    paused={device, method, start:start.resolve,wait:stop.promise};
    return {began:()=>Promise.race([start.promise,new Promise((_,reject)=>setTimeout(()=>reject(Error('no '+method)),4000).unref())]),release:stop.resolve};
  }
  const page=await context.newPage();
  page.setDefaultTimeout(7000);
  page.on('pageerror', e=>failures.push(e));
  const l=s=>page.locator(s);
  async function unlock(first) {
    await l('#unlock[open]').waitFor();
    assert.equal(page.url(),site);
    assert.equal(await l('#repeatPassword').isVisible(),first);
    await l('#unlock input').first().fill(password);
    if(first)await l('#repeatPassword').fill(password);
    await l('#unlock button').click();
  }
  async function ready(m) {
    await l('#engines [data-engine="'+m.engine+'"]').waitFor();
    assert.equal(await l('#machine').textContent(),m.name);
    assert.equal(await l('#engines button').count(),1);
    assert.equal((await l('#presence').textContent()).startsWith(m.online?'在线':'离线'),true);
    assert.equal(await l('#approved').isVisible(),m.mode!=='local');
    assert.equal(await l('#approved').isChecked(),false);
    assert.equal(await l('#write').isChecked(),false);
    assert.equal(await l('#writeRow').isVisible(),false);
    assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);
  }
  async function choose(m,draft) {
    await l('#manage').click();
    assert.equal(await l('#deviceTitle').textContent(),'我的电脑');
    assert.equal(await l('#deviceList button').count(),2);
    for (const x of macs) {
      const row=l('#deviceList [data-id="'+x.id+'"]');
      assert.equal(await row.locator('b').textContent(),x.name);
      assert.equal(await row.locator('small').textContent(),({local:'仅 Mac 确认',read:'手机可确认只读任务',write:'手机可确认读写任务'})[x.mode]);
    }
    await l('#deviceList [data-id="'+m.id+'"]').click();
    await ready(m);
    assert.equal(await l('#prompt').inputValue(),draft);
  }
  async function authorize(m) {
    if(m.mode==='local')return;
    await l('#approved').check();
    assert.equal(await l('#writeRow').isVisible(),m.mode==='write');
    if(m.mode==='write')await l('#write').check();
  }
  async function send(m,prompt) {
    await authorize(m);
    await l('#review').click();
    assert.equal(await l('#toMachine').textContent(),m.name);
    assert.equal(await l('#toEngine').textContent(),m.engine==='codex'?'Codex':'DSH');
    assert.equal(await l('#toPrompt').textContent(),prompt);
    assert.equal(await l('#toAccess').textContent(),({local:'默认只读，由 Mac 确认',read:'只读',write:'可写入本任务独立目录'})[m.mode]);
    assert.equal(await l('#toApproval').textContent(),m.mode==='local'?'等待 Mac 确认':'手机确认，无需回到 Mac');
    assert.equal((await l('#consequence').textContent()).includes('电脑离线'),!m.online);
    assert.equal(m.submitted.length,0);
    const gate=blockNext(m,'PUT');
    await l('#send').click();
    await gate.began();
    assert(await l('#manage').isDisabled()&&await l('#deviceButton').isDisabled());
    gate.release();
    await l('#jobs [data-status="queued"]').waitFor();
    assert.equal(await l('#prompt').inputValue(),'');
    assert.equal(await l('#approved').isChecked(),false);
    assert.equal(await l('#writeRow').isVisible(),false);
    assert.equal(m.submitted.length,1);
    const {id,created,expires,...task}=m.submitted[0];
    assert.deepEqual(task,{engine:m.engine,prompt,approved:m.mode!=='local',write:m.mode==='write'});
    assert.equal(expires-created,86400000);
    assert.equal(await l('#jobs .prompt').textContent(),prompt);
  }
  try {
    await page.goto(site+'#'+a.qr);
    await unlock(true);
    await ready(a);
    await page.evaluate(qr=>location.hash=qr,b.qr);
    await ready(b);
    assert.equal(page.url(),site);
    assert.equal(await l('#deviceCount').textContent(),'2');
    await page.reload();
    await unlock(false);
    await ready(b);
    assert.deepEqual(await page.evaluate(()=>window.desk.devices()),[b,a].map(({id,name,mode})=>({id,name,mode})));
    const draftA='A 专属任务，整理示例标题', draftB='B 专属任务，保存示例草稿';
    await l('#prompt').fill(draftB);
    await authorize(b);
    const gate=blockNext(b,'GET');
    await l('#refresh').click();
    await gate.began();
    await choose(a,'');
    const stale=page.waitForResponse(r=>r.url()===b.endpoint.url&&r.request().method()==='GET');
    gate.release();
    await (await stale).finished();
    await page.evaluate(()=>new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r))));
    await ready(a);
    await l('#prompt').fill(draftA);
    await authorize(a);
    await choose(b,draftB);
    await send(b,draftB);
    assert.equal(a.submitted.length,0);
    await choose(a,draftA);
    assert.equal(await l('#jobs .job').count(),0);
    await send(a,draftA);
    assert.equal(b.submitted.length,1);
    assert.notEqual(a.submitted[0].id,b.submitted[0].id);
    a.respond(mode==='local'?'pending':'done',mode==='local'?'':'A 的只读结果');
    b.respond('done','B 的写入结果');
    await choose(b,'');
    assert.equal(await l('#jobs .prompt').textContent(),draftB);
    assert.equal(await l('#jobs .result').textContent(),'B 的写入结果');
    await choose(a,'');
    assert.equal(await l('#jobs .prompt').textContent(),draftA);
    assert.equal(await l('#jobs .status').textContent(),mode==='local'?'待 Mac 确认':'已完成');
    assert(!(await l('#jobs').textContent()).includes('B 的写入结果'));
    await l('#manage').click();
    await l('#forget').click();
    await l('#confirmRemove').click();
    await ready(b);
    await page.reload();
    await unlock(false);
    await ready(b);
    assert.deepEqual(await page.evaluate(()=>window.desk.devices()),[{id:b.id,name:b.name,mode:'write'}]);
    assert.equal(await l('#jobs .result').textContent(),'B 的写入结果');
    assert.equal(a.submitted.length,1);
    assert.equal(b.submitted.length,1);
    assert.deepEqual(failures,[]);
    console.log('PASS '+width+'px: '+mode+' + write, two pairs, vault reload, isolated drafts/permissions/orders/results, delayed refresh and removal');
  } catch(e) {
    console.error('State:',await page.evaluate(()=>['pairTitle','pairInfo','network','issue','machine','presence'].map(id=>document.getElementById(id)?.textContent)));
    throw failures[0]||e;
  } finally {await context.close();}
}
(async()=>{
  const browser=await chromium.launch({headless:true,executablePath:process.env.CHROME_PATH||'/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    args:['--disable-background-networking','--disable-component-update','--disable-sync','--no-first-run','--host-resolver-rules=MAP * ~NOTFOUND']});
  try {
    await run(browser,390,'local');
    await run(browser,320,'read');
  } finally {await browser.close();}
})().catch(err=>{console.error(err);process.exitCode=1});
