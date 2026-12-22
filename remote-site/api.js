'use strict';
(() => {
 const codec = new TextEncoder(), plain = new TextDecoder();
 const pack = text => codec.encode(text);
 const read64 = text => Uint8Array.from(atob(text.replace(/_/g,'/').replace(/-/g,'+')), c=>c.charCodeAt(0));
 function encode64(bytes) {
   let s='';
   for(let i=0;i<bytes.length;i+=8192) s+=String.fromCharCode(...bytes.subarray(i,i+8192));
   return btoa(s).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');
 }
 const random = n => crypto.getRandomValues(new Uint8Array(n));
 const engine = crypto.subtle;
 const aes = bytes => engine.importKey('raw',bytes,'AES-GCM',false,['encrypt','decrypt']);
 async function seal(key,label,val) {
   const iv=random(12);
   const body=await engine.encrypt({name:'AES-GCM',iv,additionalData:pack(label)},key,pack(JSON.stringify(val)));
   return encode64(new Uint8Array([...iv,...new Uint8Array(body)]));
 }
 async function open(key,label,val) {
   const raw=read64(val);
   const body=await engine.decrypt({name:'AES-GCM',iv:raw.subarray(0,12),additionalData:pack(label)},key,raw.subarray(12));
   return JSON.parse(plain.decode(body));
 }
 const storeName='AmooDesk2.'+location.pathname.replace(/index\.html$/,'');
 let devices, vault, salt, stamp;
 async function unlock(create) {
   if(devices)return;
   const saved=localStorage.getItem(storeName);
   if(!create&&!saved)return;
   const previous=saved?JSON.parse(saved):null;
   const dialog=document.getElementById('unlock');
   dialog.querySelector('h2').textContent=previous?'解锁我的电脑':'设置手机配对密码';
   const input=dialog.querySelector('input');
   const form=dialog.querySelector('form');
   input.autocomplete=previous?'current-password':'new-password';
   const again=document.getElementById('repeatPassword');
   again.hidden=!!previous;again.disabled=!!previous;
   dialog.querySelector('small').textContent=previous?'输入本浏览器的配对密码。':'至少 8 位，只用于加密此浏览器的配对记录。请单独设置，勿使用账号密码。';
   dialog.showModal();
   await new Promise((resolve,reject)=>{
    dialog.oncancel=()=>reject(new Error('未解锁'));
    form.onsubmit=async e=>{
     e.preventDefault();
     if(!previous && input.value!==again.value){dialog.querySelector('small').textContent='两次输入不一致，请重新确认。';return}
     const pass=input.value;
     input.value=again.value='';
     form.querySelector('button').disabled=true;
     try {
       salt=previous?previous.salt:encode64(random(16));
       const base=await engine.importKey('raw',pack(pass),'PBKDF2',false,['deriveKey']);
       vault=await engine.deriveKey({name:'PBKDF2',salt:read64(salt),iterations:600000,hash:'SHA-256'},base,{name:'AES-GCM',length:256},false,['encrypt','decrypt']);
       devices=previous?await open(vault,storeName,previous.data):[];
       stamp=saved;
       dialog.close();resolve();
     } catch { dialog.querySelector('small').textContent='无法解锁，请核对密码。';input.focus() }
     finally {form.querySelector('button').disabled=false}
    }
   })
 }
 async function persist(next) {
   const value=next.length?JSON.stringify({salt,data:await seal(vault,storeName,next)}):null;
   if(localStorage.getItem(storeName)!==stamp)throw Error('配对已更改，请刷新页面');
   if(value)localStorage.setItem(storeName,value);else localStorage.removeItem(storeName);
   devices=next;stamp=value;
 }
 async function call(d,body) {
   const t=d.endpoint, u=new URL(t.url);
   if(u.protocol!=='https:'||!u.hostname.endsWith('.relay.invalid')||u.username||u.password||u.search||u.hash||!(/\/classes\/AmooDesk2Inbox[A-Za-z0-9_]*\/[A-Za-z0-9_-]+$/).test(u.pathname)) throw Error('无效服务');
   const resp=await fetch(u,{method:body?'PUT':'GET',body:body?JSON.stringify(body):undefined,cache:'no-store',credentials:'omit',redirect:'error',referrerPolicy:'no-referrer',signal:AbortSignal.timeout(15000),headers:{'Content-Type':'application/json','X-Parse-Application-Id':t.app,'X-Parse-Session-Token':t.session}});
   if(!resp.ok)throw Error('配对失效或服务不可用');
   const obj=await resp.json();
   if(!body&&obj.link!==d.id)throw Error('此电脑已撤销配对');
   return obj;
 }
 const wait=n=>new Promise(r=>setTimeout(r,n));
 async function pair(fragment) {
   if(!engine||window.top!==window.self||fragment.length>4096)throw Error('无效页面');
   const t=JSON.parse(plain.decode(read64(fragment)));
   if(!/^[a-zA-Z0-9_-]{32}$/.test(t.id)||Date.now()>=t.expires)throw Error('配对码过期');
   const row=await call(t);
   if(row.screen||row.hello)throw Error('此码已使用');
   await unlock(true);
   if(Date.now()>=t.expires)throw Error('配对码过期');
   const params={name:'ECDH',namedCurve:'P-256'};
   const key=await engine.generateKey(params,false,['deriveBits']);
   const peer=await engine.importKey('raw',read64(t.pub),params,false,[]);
   const pub=encode64(new Uint8Array(await engine.exportKey('raw',key.publicKey)));
   const shared=await engine.deriveBits({name:'ECDH',public:peer},key.privateKey,256);
   const material=await engine.importKey('raw',shared,'HKDF',false,['deriveBits']);
   const linkKey=new Uint8Array(await engine.deriveBits({name:'HKDF',hash:'SHA-256',salt:pack(t.id),info:pack('AmooDesk2/pair')},material,256));
   const hello=await seal(await aes(read64(t.secret)),t.id+'/hello',{pub});
   const before=await call(t);
   if(before.hello||before.screen)throw Error('此码已使用');
   await call(t,{hello});
   for(let i=0;i<16;i++){
     await wait(1400);
     const reply=await call(t);
     if(!reply.screen)continue;
     const s=await open(await aes(linkKey),t.id+'/status',reply.screen);
     if(s.id!==t.id)throw Error('未确认设备');
     const d={id:t.id,name:s.name,mode:s.mode,key:encode64(linkKey),endpoint:t.endpoint};
     await persist([d,...devices.filter(x=>x.endpoint.url!==t.endpoint.url)]);
     return {id:d.id};
   }
   throw Error('配对超时');
 }
 async function get(id) {
   const d=devices.find(x=>x.id===id);
   if(!d)throw Error('无配对');
   const row=await call(d), key=await aes(read64(d.key));
   const st=await open(key,id+'/status',row.screen);
   if(st.id!==id||st.mode!==d.mode)throw Error('请重新配对');
   const answers=row.answer?await open(key,id+'/answer',row.answer):[];
   const orders=row.order?await open(key,id+'/orders',row.order):[];
   return {st,answers,orders,d,key};
 }
 const locks=(name,run)=>navigator.locks?navigator.locks.request(storeName+name,run):run();
 window.desk={
   pair,
   async devices(){await unlock(false);return (devices||[]).map(({id,name,mode})=>({id,name,mode}))},
   async forget(id){await persist(devices.filter(d=>d.id!==id))},
   async state(id){
    const {st,orders,answers}=await get(id);
    const jobs=[...answers];
    for(const q of orders)if(!answers.some(a=>a.id===q.id))jobs.push({...q,status:q.expires>Date.now()?'queued':'expired'});
    return {...st,online:Math.abs(Date.now()-st.lastSeen)<55000,jobs};
   },
   async submit(id,task){
    return locks(id,async()=>{
     const {st,orders,answers,d,key}=await get(id);
     const current=Date.now();
     const queue=orders.filter(q=>q.expires>current&&!answers.some(a=>a.id===q.id));
     if(queue.length>=12)throw Error('待领取任务已满');
     if(!st.engines.includes(task.engine)||task.approved&&st.mode==='local'||task.write&&(!task.approved||st.mode!=='write'))throw Error('授权无效');
     const q={...task,id:encode64(random(24)),created:current,expires:current+24*3600000};
     queue.push(q);
     await call(d,{order:await seal(key,id+'/orders',queue)});
     return {id:q.id};
    });
   }
 };
})();
