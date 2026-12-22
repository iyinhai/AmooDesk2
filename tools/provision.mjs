// Run locally as the enterprise operator. No administrative credential
// is installed in the app, stored in the workspace, or given to a paired phone.
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { randomBytes } from 'node:crypto';

const base = path.join(os.homedir(),'Amoo Desk 2');
const file = path.join(base,'.service.json');
const secret = () => randomBytes(32).toString('base64url');
function check(value, message){if(!value)throw new Error(message)}
const read=name=>JSON.parse(fs.readFileSync(name,'utf8'));
async function run(){
 check(!fs.existsSync(file),'这台 Mac 已配置，未覆盖现有授权');
 const b = read(path.join(os.homedir(),'.amoodesk-operator.json'));
 const site = b.site;
 const options={method:'POST',headers:{'Content-Type':'application/json'},redirect:'error'};
 const server=new URL(b.serverURL);
 const page=new URL(site);
 const domain=page.hostname.replace(/^app\./,'');
 check(b.appId&&b.masterKey,'管理员配置不完整');
 check(page.protocol==='https:'&&!page.username&&!page.password&&!page.hash&&!page.search&&site.endsWith('/')&&domain.includes('.'),'手机网页地址不可用');
 check(server.protocol==='https:'&&server.hostname.endsWith('.'+domain)&&!server.username&&!server.password&&!server.search&&!server.hash,'服务地址不可用');
 async function req(suffix,method,body,identity='admin'){
   const resp=await fetch(b.serverURL.replace(/\/$/,'')+suffix,{...options,method,signal:AbortSignal.timeout(15000),
     headers:{...options.headers,'X-Parse-Application-Id':b.appId,...(identity==='admin'?{'X-Parse-Master-Key':b.masterKey}:identity?{'X-Parse-Session-Token':identity}:{})},
     body:body===undefined?undefined:JSON.stringify(body)});
   return {ok:resp.ok,status:resp.status,obj:await resp.json().catch(()=>({}))};
 }
 const account=await req('/users','POST',{username:'amoodesk2-'+secret(),password:secret()},null);
 const id=account.obj.objectId,session=account.obj.sessionToken;
 check(account.ok&&id&&session,'创建专属设备授权失败');
 const name='AmooDesk2Inbox_'+randomBytes(8).toString('hex');
 const clp=Object.fromEntries(['get','update','find','count','create','delete','addField'].map(k=>[k,['get','update'].includes(k)?{[id]:true}:{}]));
 const fields=Object.fromEntries(['link','screen','order','answer','hello'].map(k=>[k,{type:'String'}]));
 const schema=await req('/schemas/'+name,'POST',{className:name,fields,classLevelPermissions:clp});
 check(schema.ok,'创建设备专属表失败');
 const actual=(await req('/schemas/'+name,'GET')).obj.classLevelPermissions;
 for (const [op,grant] of Object.entries(clp)){
   const perm=actual?.[op];
   check(perm&&Object.keys(perm).length===Object.keys(grant).length&&(!grant[id]||perm[id]===true),'表级权限不符，已停止');
 }
 const record=await req('/classes/'+name,'POST',{link:'',hello:'',screen:'',order:'',answer:''});
 check(record.ok&&record.obj.objectId,'创建收件记录失败');
 const route='/classes/'+name+'/'+record.obj.objectId;
 const guest=await req(route,'GET',undefined,null);
 const me=await req(route,'GET',undefined,session);
 const ok=await req(route,'PUT',{screen:''},session);
 check([400,401,403,404].includes(guest.status)&&me.ok&&me.obj.objectId===record.obj.objectId&&ok.ok,'授权校验失败');
 fs.mkdirSync(base,{recursive:true,mode:0o700});
 fs.writeFileSync(file,JSON.stringify({url:b.serverURL.replace(/\/$/,'')+route,app:b.appId,session,site}),{mode:0o600,flag:'wx'});
 console.log('已创建专属收件记录，匿名读取被拒绝。设备授权保存在本机用户目录。');
}
run().catch(e=>{console.error(/^[\u4e00-\u9fff]/.test(e.message)?e.message:'未完成配置，请检查管理员配置和网页部署信息');process.exitCode=1});
