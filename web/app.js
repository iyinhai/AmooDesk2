'use strict'
const $=id=>document.getElementById(id), icon=n=>glyphs[n]||'', el=(tag,text,cls='')=>{const node=document.createElement(tag);node.className=cls;if(text!=null)node.textContent=text;return node}
const token=location.hash.slice(1)||sessionStorage.getItem('desk')
sessionStorage.setItem('desk',token||'');history.replaceState(null,'','/')
const state={jobs:[],engines:[],source:'adb',watch:'',devices:0}
let key='',sessions=[],view='chat',selectedTitle='',listBusy=false,histBusy=false,stamp=0,lastLines='',saving=false,toastTimer,lastState='',qrUntil=0,connected=false,queuedUntil=0,sendCount=0
const inboxState={ready:false,files:[],baseline:null,kind:'all',serial:0,busy:false,preview:0,unread:0,receiving:new Set(),received:new Set()}
const drafts=new Map()
let demoSince=0,needsWake=false
const demoChats=new Map()
const engine=id=>state.engines.find(e=>e.id===id)||{name:id}
const visibleJobs=()=>state.jobs.filter(j=>!demoSince||j.created>=demoSince&&j.source!=='Amoo')

const templates=[
 ['video','短视频口播','围绕「手机里的 AI 怎么让电脑干活」写一段 45 秒口播，开头用一句提问，结尾安排一个实操演示。'],
 ['file-description','课程大纲','设计一节 15 分钟的 AI 实操课，主题是让手机与电脑协作，按分钟列出讲解内容和学员练习。'],
 ['notes','会议纪要','请把我接下来提供的会议记录整理成一页纪要，按决定、负责人、截止时间来写。'],
 ['wand','文案润色','请保留下面这段话的事实和语气，删掉重复的表达，让它更适合口播。'],
]
function previewMode(){
 const on=!!demoSince
 document.body.classList.toggle('presenting',on)
 $('present').setAttribute('aria-pressed',on)
 $('listLabel').textContent=on?'常用指令':'最近对话'
 $('search').parentElement.hidden=on;$('reload').hidden=on
 resetInboxPrivacy()
}
function showEngines(){
 $('apps').replaceChildren()
 $('target').options.length=1
 for(const e of state.engines){
  const o=new Option(e.name,e.id);o.disabled=!e.available;$('target').append(o)
  const chip=btn(e.name,{codex:'brand-openai',workbuddy:'apps',doubao:'message-2',dsh:'terminal-2'}[e.id],()=>newJob(e.id,$('prompt').value),'tool')
  chip.classList.toggle('primaryApp',!e.handoff);chip.disabled=!e.available;chip.title=e.info;$('apps').append(chip)
 }
}

document.querySelectorAll('[data-icon]').forEach(i=>i.innerHTML=icon(i.dataset.icon))
function toast(msg){
 if($('modal').open){let n=$('warning');if(!n){n=el('p','','sample');n.id='warning';$('modalBody').append(n)}n.textContent=msg;return}
 clearTimeout(toastTimer);$('toast').textContent=msg;$('toast').hidden=false;toastTimer=setTimeout(()=>$('toast').hidden=true,3500)
}
function click(id,fn){$(id).onclick=async e=>{try{await fn(e)}catch(e){toast(e.message)}}}
function btn(text,ic,fn,c='border'){
 const b=el('button',null,c);b.innerHTML=icon(ic);b.append(document.createTextNode(text))
 b.onclick=async()=>{b.disabled=true;try{await fn()}catch(e){toast(e.message)}finally{b.disabled=false}};return b
}
async function api(path,body={}){
 const headers={Authorization:'Bearer '+token,'Content-Type':'application/json'}
 const r=await fetch('/api/'+path,{headers,...(path==='state'?{}:{method:'POST',body:JSON.stringify(body)})})
 const v=await r.json();if(!r.ok)throw new Error(v.error||'连接失败');return v
}
async function copy(t){
 if(window.webkit?.messageHandlers?.copyText)window.webkit.messageHandlers.copyText.postMessage(t)
 else await navigator.clipboard.writeText(t)
 toast('已复制')
}
function modal(title,markup){
 $('modalTitle').textContent=title;$('modalBody').innerHTML=markup
 if(!$('modal').open)$('modal').showModal()
}
const dismiss=()=>$('modal').close()
click('close',dismiss)
$('modal').onclick=e=>{if(e.target===$('modal')){const rect=e.target.getBoundingClientRect();if(e.clientX<rect.left||e.clientX>rect.right||e.clientY<rect.top||e.clientY>rect.bottom)dismiss()}}
function info(ok,text){
 connected=ok;if(ok)needsWake=false;$('status').classList.toggle('connected',ok);$('status').textContent=text
 $('opening').textContent=ok?'接着手机上的对话，或把任务交给这台 Mac。':needsWake?'点亮手机后会自动重连。电脑任务仍可使用。':'连接手机后，可在这里使用 Amoo。电脑任务仍可使用。'
}
function drawList(){
 const root=$('list'),find=$('search').value.trim().toLowerCase()
 root.replaceChildren()
 if(demoSince){
  for(const [glyph,label,prompt] of templates){
   root.append(btn(label,glyph,()=>{selectChat();$('prompt').value=prompt;edit();$('prompt').focus()},'template'))
  }
  if(demoChats.size)root.append(el('h3','本次展示'))
  for(const [id,title] of demoChats)root.append(btn(title,'',()=>selectChat(id,title),''))
  return
 }
 let group='',now=new Date();now.setHours(0,0,0,0)
 for(const item of sessions){
  if(find&&!item.title.toLowerCase().includes(find))continue
  const t=item.updated<1e11?item.updated*1000:item.updated
  const label=!t?'其他会话':t>=now?'今天':t>=+now-86400000?'昨天':t>=+now-6*86400000?'近七天':'更早'
  if(group!==label&&!find){root.append(el('h3',label));group=label}
  const b=el('button',item.title,item.key===key&&view==='chat'?'active':'')
  b.title=item.title;b.onclick=()=>selectChat(item.key,item.title);root.append(b)
 }
 if(!root.childElementCount)root.append(el('p',find?'没有匹配的会话':listBusy?'正在读取会话…':connected?'暂无会话，试着新建一条。':'请解锁手机并检查无线调试，或点击左下角切换连接。'))
}
async function loadList(reset=false){
 if(listBusy&&!reset)return
 listBusy=true;const src=state.source;const call=++stamp;$('reload').disabled=true
 try{
  const items=await api('sessions')
  if(src!==state.source||call!==stamp)return
  sessions=(items||[]).sort((a,b)=>b.updated-a.updated)
  if($('note').dataset.connect==='1'&&!key){$('note').textContent='';$('note').dataset.connect=''}
  info(true,src==='adb'?'已连接 · ADB':'已连接 · StepLink')
  if(key&&!demoSince){const active=sessions.find(x=>x.key===key);if(active)selectedTitle=active.title}
  title()
 }catch(e){if(call===stamp){needsWake=e.message.includes('点亮手机');info(false,needsWake?'等待手机唤醒':'未连接 · 重试')
  if(!key&&!saving&&$('target').value==='amoo'){
   $('note').textContent=needsWake||demoSince?'':e.message;$('note').dataset.connect='1'
  }}}
 finally{if(call===stamp){listBusy=false;$('reload').disabled=false;drawList()}}
}
function title(){
 const tasks=view==='tasks',remote=view==='remote'
 $('chat').classList.toggle('home',!key)
 $('new').classList.toggle('active',!key&&view==='chat')
 $('machine').querySelector('span').textContent=state.machine||'Mac'

 $('chat').hidden=view!=='chat';$('tasks').hidden=!tasks;$('watch').hidden=view!=='chat';$('newJob').hidden=!tasks
 $('remote').hidden=!remote;$('remoteRefresh').hidden=!remote;$('remoteTab').classList.toggle('active',remote)
 if(!remote){hideRemoteCode();$('remoteTab').removeAttribute('aria-current')}
 $('taskTab').classList.toggle('active',tasks)
 $('title').textContent=remote?'远程派单':tasks?'电脑任务':key?selectedTitle||'Amoo 对话':'Amoo'
 $('subtitle').textContent=remote?'配对与权限':tasks?'在这台 Mac 上处理任务和查看结果':state.source==='adb'?'StepX Neo':'StepLink'
 const active=!!state.watch&&!demoSince
 $('watch').classList.toggle('on',active)
 $('watch').querySelector('span').textContent=active?'正在接收派单':'接收派单'
 const p=visibleJobs().filter(x=>x.status==='pending').length
 window.webkit?.messageHandlers?.pending?.postMessage(p);$('badge').hidden=!p;$('badge').textContent=p
 const pending=p&&!tasks, warning=demoSince?'':state.watchError
 $('banner').hidden=remote||(!pending&&!warning&&(!active||tasks))
 $('banner').classList.toggle('warn',!!pending||!!warning)
 $('banner').textContent=warning|| (pending?p+' 个任务待确认，点击查看 →':'正在接收「'+(sessions.find(x=>x.key===state.watch)?.title||'指定会话')+'」的新指令 · 点击管理')
 $('banner').onclick=pending?showTasks:watchDialog
 $('clients').textContent=state.lan?(state.devices?state.devices+' 已配对':'已开启'):''
 $('deviceName').textContent=state.source==='adb'?'StepX Neo':'StepLink'
 inboxHeading()
}
function selectChat(k='',t=''){
 if(view==='chat')drafts.set(key,$('prompt').value)
 view='chat';key=k;selectedTitle=t;lastLines='';queuedUntil=0
 $('note').dataset.connect='';$('note').dataset.wait='';$('prompt').value=drafts.get(k)||'';$('target').value='amoo';edit()
 $('intro').hidden=!!key;$('lines').hidden=!key;$('lines').replaceChildren()
 $('note').textContent=k?'正在读取会话…':''
 title();drawList()
 if(k)readHistory(true);else if(!demoSince)$('prompt').focus()
}
let histSeq=0
async function readHistory(force=false){
 if(view!=='chat'||!key||(histBusy&&!force))return
 const k=key,id=++histSeq;histBusy=true
 try{
  const rows=await api('history',{key:k})
  if(id!==histSeq||k!==key||view!=='chat')return
  if(!connected)info(true,state.source==='adb'?'已连接 · ADB':'已连接 · StepLink');const lines=rows||[]
  if(queuedUntil&&(lines.length>sendCount||lines.length>=100&&lastLines!==JSON.stringify(lines))&&lines.at(-1)?.role==='assistant')queuedUntil=0
  if(queuedUntil&&Date.now()>queuedUntil){queuedUntil=0;$('note').textContent='仍未收到回复，请检查手机。消息不会自动重发。'}
  else if(!queuedUntil&&($('note').textContent==='正在读取会话…'||$('note').dataset.wait==='yes')){$('note').textContent='';$('note').dataset.wait=''}
  const sig=JSON.stringify(lines);if(lastLines===sig)return
  const scroll=$('scroll'),stay=!lastLines||scroll.scrollHeight-scroll.scrollTop-scroll.clientHeight<110
  lastLines=sig
  const block=document.createDocumentFragment()
  for(const line of lines){
   const a=el('article',null,line.role==='user'?'user':'assistant'),head=el('b')
   if(line.role==='assistant')head.innerHTML='<img src="/mark.png" alt="">Amoo'
   else head.textContent='我'
   const tools=el('div',null,'row');tools.append(btn('复制','copy',()=>copy(line.text),'icon'))
   if(line.role==='assistant')tools.append(btn('交给电脑','device-laptop',()=>newJob('codex',line.text),'icon'))
   a.append(head)
   if(line.text?.trim())a.append(el('div',line.text,'prose'))
   addAttachments(a,k,line.files)
   if(line.text?.trim())a.append(tools)
   block.append(a)
  }
  if(!lines.length)block.append(el('p','这条会话暂时没有消息。'))
  $('lines').replaceChildren(block)
  if(stay)scroll.scrollTop=scroll.scrollHeight
 }catch(e){if(k===key&&id===histSeq){needsWake=e.message.includes('点亮手机');info(false,needsWake?'等待手机唤醒':'连接中断');$('note').textContent=e.message;$('note').dataset.wait='yes'}}
 finally{if(id===histSeq)histBusy=false}
}
function edit(){
 const t=$('target').value,amoo=t==='amoo'
 $('prompt').placeholder=amoo?'给 Amoo 发消息…':'交给这台 Mac 的 '+engine(t).name+'…'
 $('foot').textContent=amoo?'使用手机上的 Amoo 账号与额度':engine(t).info
 $('send').disabled=saving||!$('prompt').value.trim()
}
async function send(){
 const input=$('prompt'),prompt=input.value.trim(),target=$('target').value,k=key
 if(!prompt||saving)return
 saving=true;edit()
 try{
  if(target!=='amoo'){await api('jobs',{engine:target,prompt});input.value='';drafts.delete(k);showTasks();await sync();return}
  $('note').textContent='正在发送到手机…'
  const count=$('lines').querySelectorAll('article').length
  const d=await api('send',{key:k,prompt})
  drafts.delete(k)
  if(key===k&&view==='chat'){
   if(input.value.trim()===prompt)input.value=''
   if(!k){key=d.key;selectedTitle=prompt.slice(0,36);if(demoSince){demoChats.set(key,selectedTitle);drawList()};$('intro').hidden=true;$('lines').hidden=false;lastLines='';title()}
   sendCount=count;queuedUntil=Date.now()+120000
   $('note').textContent=d.queued?'消息已排队，等待手机处理…':'已提交，等待 Amoo 回复…';$('note').dataset.wait='yes'
   readHistory(true)
  }else toast('已提交给 Amoo')
  loadList()
 }catch(e){$('note').textContent=e.message;$('note').dataset.wait=''}
 finally{saving=false;edit()}
}
function watchDialog(){
 if(demoSince){
  modal('从手机派任务','<p>在手机的 Amoo 里新建一条对话，先发一句「你好」。随后在 Mac 选中这条对话，开始接收后就可以说：</p><div class="sample">DSH，帮我写三条课程标题<br>Codex，整理一份拍摄清单</div><p>退出展示模式会显示历史对话。对外演示时可以保留展示模式，选择「手机扫码」。</p>')
  $('modalBody').append(btn('手机扫码','qrcode',pair),btn('退出展示并选择会话','antenna-bars-5',async()=>{
   if(!demoSince)return
   await togglePresentation()
   if(demoSince)return
   await loadList(true)
   watchDialog()
  },'solid'))
  return
 }
 const current=state.watch,step=state.source==='adb'
 modal('从 Amoo 给 Mac 派任务','<p>选中手机上的一条 Amoo 对话，开始接收后，在那条对话里输入或说出指令。</p><div class="sample">DSH，帮我梳理这份方案<br>Codex，整理一份拍摄清单</div><p>只识别开启后发到这条对话的新用户消息，包括从 Mac 发出的消息。Amoo 也会收到原消息。每项任务都需要你在 Mac 确认。</p><small>Mac 新建的会话可能不显示在手机界面。建议先在手机上创建专用对话，再在这里选择。退出应用后接收自动停止。</small>')
 const body=$('modalBody')
 if(!step){body.append(el('p','派单监听需要切换到 ADB 直连。'));return}
 if(current){
  body.append(el('div','接收中 · '+(sessions.find(s=>s.key===current)?.title||'已选会话'),'sample'))
  body.append(btn('停止接收','player-stop',async()=>{await api('watch',{key:''});await sync();dismiss()},'solid'))
 }
 if(!sessions.length){body.append(el('p','请先连接手机并同步会话。'));return}
 const sel=el('select');sel.id='watchSelect';sel.append(new Option('选择手机上的对话…',''))
 for(const s of sessions)sel.append(new Option(s.title.slice(0,48),s.key))
 sel.value=key||current||''
 body.append(sel,btn(current?'切换会话':'开始接收','antenna-bars-5',async()=>{
  if(!sel.value)throw Error('请先选择一条手机会话')
  await api('watch',{key:sel.value});await sync();dismiss();toast('已开始接收新指令')
 },'solid'))
}
function devices(){
 modal('手机连接','<h3>StepX Neo 直连</h3><p>已配对过的手机，请打开开发者选项里的无线调试，连接同一 Wi-Fi 并解锁。也可以通过已授权的 USB 线连接。</p><button id="connect" class="solid">使用 ADB 直连并刷新</button><h3>StepLink 采集端</h3><small>已有采集端时可选。使用同网 HTTP，密钥只留在本次运行内。切换连接会停止接收派单，并撤回手机对话权限。</small><input id="ip" placeholder="手机 IPv4 地址" autocomplete="off"><input id="pairSecret" type="password" autocomplete="off" placeholder="局域网配对密钥"><button id="switch" class="border">连接 StepLink</button>')
 async function change(host='',token=''){
  if((state.watch||state.chatDevices)&&!confirm('切换会停止接收派单，已扫码的手机需要重新扫码才能使用 Amoo。继续吗？'))return
  await api('channel',{host,token});dismiss();await sync();sessions=[];drafts.clear();selectChat();$('search').value='';drawList();await loadList(true)
 }
 click('connect',()=>change());click('switch',()=>{if(!$('ip').value.trim())throw Error('请填写手机地址');return change($('ip').value.trim(),$('pairSecret').value)})
}
async function pair(choice){
 const personal=choice==='personal'||(typeof choice!=='string'&&!demoSince)
 const res=await api('lan',{action:personal?'personal':'tasks'});qrUntil=res.expires
 modal('手机扫码','<div class="segment"><button id="personal">我的手机</button><button id="tasksOnly">仅派任务</button></div><p id="scope"></p><img id="qr" alt="局域网配对二维码"><small id="remaining"></small><p class="lanNote">同一 Wi-Fi 下用浏览器打开。仅在可信私人网络使用，局域网 HTTP 传输未加密。切换只影响新码，关闭入口会断开所有手机。</p><div class="between" id="pairBtns"></div>')
 $('scope').textContent=personal?'允许使用你的 Amoo 账号对话、派任务和传文件。请只让自己的手机扫码。':'可以派任务、查看自己的结果及向 Mac 传文件，无法使用你的 Amoo 账号。'
 $(personal?'personal':'tasksOnly').classList.add('picked')
 click('personal',()=>pair('personal'));click('tasksOnly',()=>pair('tasks'))
 $('qr').src=res.qr;const b=$('pairBtns')
 b.append(btn('复制链接','copy',()=>copy(res.url)),btn('换一个码','refresh',()=>pair(personal?'personal':'tasks')),btn('关闭入口','x',async()=>{await api('stop-lan');dismiss();await sync()}))
 await sync()
}
function tick(){
 if($('remaining')){
  const t=Math.max(0,Math.ceil((qrUntil-Date.now())/1000))
  $('remaining').textContent=!state.lan?'入口已关闭':!state.pairing&&state.devices?'已配对 '+state.devices+' 台，含 '+(state.chatDevices||0)+' 台个人手机 · 添加手机请换码':t?t+' 秒后过期':'二维码已过期，请换码'
  $('qr').hidden=!t||!state.pairing
 }
}
function showTasks(){
 if(view==='chat')drafts.set(key,$('prompt').value)
 view='tasks';title();drawList();drawJobs()
}
function newJob(chosen='codex',preset=''){
 modal('新建电脑任务','<p>选择工具，填写你想交给 Mac 的工作。</p><select id="engine"></select><small id="toolInfo"></small><textarea id="desc" rows="5" maxlength="8000" placeholder="例如，写一份会议行动清单模板"></textarea>')
 for(const en of state.engines){const opt=new Option(en.name+(en.available?'':' · 暂不可用'),en.id);opt.disabled=!en.available;$('engine').append(opt)}
 $('engine').value=chosen;$('desc').value=preset
 const update=()=>{$('toolInfo').textContent=state.engines.find(e=>e.id===$('engine').value)?.info||''}
 $('engine').onchange=update;update()
 $('modalBody').append(btn('加入待确认','plus',async()=>{await api('jobs',{engine:$('engine').value,prompt:$('desc').value});dismiss();showTasks();await sync()},'solid'))
 $('desc').focus()
}
function drawJobs(){
 const root=$('jobs')
 const checked=new Set([...root.querySelectorAll('.job input:checked')].map(b=>b.dataset.job))
 root.replaceChildren()
 $('explain').textContent='Codex 和 DSH 在独立任务目录执行。WorkBuddy 和豆包工作由你粘贴后发送。'
 $('explain').className='tip'
 if(!visibleJobs().length){
  const box=el('div',null,'empty')
  box.append(el('h2','把任务交给这台 Mac'),el('p','从这里开始，或用同一 Wi-Fi 下的手机扫码。'))
  const choices=el('div',null,'primaryTools')
  for(const id of ['codex','dsh']){
   const e=engine(id),card=btn('',id==='codex'?'brand-openai':'terminal-2',()=>newJob(id),'launch')
   card.disabled=!e.available;card.title=e.info
   card.append(el('b',e.name),el('small',!e.available?'暂不可用':id==='codex'?'编写脚本、处理文件':'构思选题、撰写初稿'))
   choices.append(card)
  }
  box.append(choices)
  const links=el('div',null,'row')
  links.append(btn('Amoo 派单','antenna-bars-5',watchDialog),btn('手机扫码','qrcode',pair))
  box.append(links);root.append(box);return
 }
 const names={pending:'待确认',running:'执行中',failed:'未完成',done:'已完成',canceled:'已取消',handed:'已交接'}

 for(const j of visibleJobs()){
  const card=el('div',null,'job '+j.status),top=el('div',null,'between'),h=el('h3')
  h.innerHTML=icon('terminal-2');h.append(engine(j.engine).name)
  top.append(h,el('span',names[j.status]));card.append(top,el('small',j.source+' · '+new Date(j.created).toLocaleString('zh-CN')),el('div',j.prompt,'prose'))
  if(j.result)card.append(el('div',j.result,'prose answer'))
  const actions=el('div',null,'row')
  async function act(action,write=false){await api('action',{action,id:j.id,write});await sync()}
  if(j.status==='pending'){
   const handoff=engine(j.engine).handoff
   let box=null
   if(j.remoteApproved)card.append(el('small',j.write?'手机已授权写入此任务目录，等待执行。':'手机已授权只读，等待执行。'))
   else if(handoff)card.append(el('small','确认后将打开应用并覆盖剪贴板，请在应用内按 ⌘V 核对后发送。'))
   else{
    if(j.canWrite){
     box=el('input');box.type='checkbox';box.dataset.job=j.id;box.checked=checked.has(j.id)
     const l=el('label');l.append(box,'允许写入本任务目录');actions.append(l)
    }
    const permission=j.canWrite?'默认只读。':'此远程任务仅允许只读执行。'
    card.append(el('small',permission+(j.engine==='dsh'?'使用本机 DeepSeek Harness，单独创建临时会话。':'写入限制不等于读取隔离，请先核对指令。')))
   }
   actions.append(btn('拒绝','x',()=>act('cancel'),'border right'))
   if(!j.remoteApproved)actions.append(btn(handoff?'打开并复制':box?'确认运行':'确认只读运行','check',()=>act('approve',box?.checked===true),'solid'))
  }else if(j.status==='running'){
   actions.append(btn('停止','player-stop',()=>act('cancel')))
  }else{
   if(j.status==='done'){
    actions.append(btn('复制答复','copy',()=>copy(j.result)))
    const other=j.engine==='codex'?'dsh':'codex'
    if(engine(other).available)actions.append(btn('交给 '+engine(other).name,'arrow-right',()=>newJob(other,j.result)))
   }
   if(j.status==='done'&&j.conversation&&!demoSince&&state.source==='adb'){
    actions.append(btn('回到 Amoo','message-circle',()=>{
     if(drafts.get(j.conversation)&&!confirm('原对话有未发送草稿，要换成这次的结果吗？'))return
     selectChat(j.conversation,sessions.find(s=>s.key===j.conversation)?.title||'原对话')
     $('prompt').value='这是 Mac 上 '+engine(j.engine).name+' 的执行结果，请帮我核对：\n'+j.result
     edit();$('prompt').focus();toast('已放入输入框，检查后再发送')
    }))
   }
   if(j.status==='handed')actions.append(btn('复制任务','copy',()=>copy(j.prompt)))
   if(j.write)actions.append(btn('查看文件','folder-open',()=>act('open')))
   actions.append(btn('移除记录','trash',()=>{if(confirm('移除任务记录？工作目录中的文件会保留。'))return act('remove')},'icon right'))
  }
  card.append(actions);root.append(card)
 }
}
let syncing=false
async function sync(){
 if(syncing)return;syncing=true
 try{
  const s=await api('state'),sig=JSON.stringify(s.jobs)
  const init=!state.engines.length
  Object.assign(state,s);if(init){if(s.presentation){demoSince=Date.now();previewMode();drawList()};showEngines()};title();tick()
  if(!inboxState.ready){inboxState.ready=true;$('inboxTab').disabled=false;loadInbox()}
  if(sig!==lastState){lastState=sig;if(view==='tasks')drawJobs()}
 }catch(e){info(false,'本机服务不可用')}
 finally{syncing=false}
}
click('machine',()=>{
 modal('我的电脑','<div class="between sample"><b id="thisMac"></b><span>本机</span></div><p>和 Mac 在同一 Wi-Fi 时，可使用「手机扫码」。外出前，先用「远程派单」配对自己的手机。</p><h3>另一台 Mac</h3><p>在另一台 Mac 上安装 Amoo Desk 2 并单独配置中转服务，再扫描它的远程配对码。每台 Mac 单独保存自己的任务。</p>')
 $('thisMac').textContent=state.machine||'Mac'
 $('modalBody').append(btn('同一 Wi-Fi 扫码','qrcode',pair),btn('远程派单','cloud-lock',()=>{dismiss();showRemote()},'solid'))
})
async function togglePresentation(){
 if(saving)return toast('请等待发送结束')
 if(!demoSince&&state.watch&&!confirm('开启展示模式将停止接收当前会话的派单，继续吗？'))return
 if(demoSince&&!confirm('关闭展示模式后，手机会话、电脑任务和之前收到的文件将重新显示。确定关闭吗？'))return
 await api('presentation',{action:demoSince?'off':'on'});state.watch='';state.watchError=''
 demoSince=demoSince?0:Date.now()
 $('search').value='';$('prompt').value='';drafts.clear();demoChats.clear();key='';previewMode();selectChat();drawJobs()
 toast(demoSince?'已隐藏历史对话、任务和文件':'已显示所有会话')
}
click('present',togglePresentation)
click('new',()=>selectChat());click('reload',()=>loadList());click('taskTab',showTasks);click('newJob',()=>newJob());click('scan',pair);click('watch',watchDialog);click('guide',watchDialog);click('device',devices);click('send',send)
click('example',()=>{$('prompt').value='帮我写一段 60 秒的课程口播脚本，主题是「一部手机，两块屏幕」。用一个具体场景开头，结尾给出一个能马上动手试的操作。';edit();$('prompt').focus()})
$('prompt').oninput=edit;$('target').onchange=edit
$('prompt').onkeydown=e=>{if(e.key==='Enter'&&!e.isComposing&&e.keyCode!==229&&!e.shiftKey){e.preventDefault();send()}}
$('search').oninput=drawList
document.onkeydown=e=>{if(e.metaKey&&e.key==='n'&&!$('modal').open){e.preventDefault();selectChat()}}
setInterval(()=>{if(!document.hidden&&!connected&&!key&&!listBusy&&!saving&&state.source==='adb')loadList()},12000)
document.addEventListener('visibilitychange',()=>{if(!document.hidden&&!connected&&!listBusy)loadList()})
setInterval(sync,2300);setInterval(tick,1000)
setInterval(()=>{if(!document.hidden)readHistory()},3800)
previewMode();sync().then(()=>{if(state.engines.length)loadList()})

// 远程入口与局域网扫码分别管理。轮询只更新状态，不替换表单或抢走焦点。
const remoteUI={data:null,changed:false,busy:false,polling:false,seq:0,revealUntil:0,error:''}
const remoteModes=[...document.querySelectorAll('[name="remoteMode"]')]
function hideRemoteCode(){
 remoteUI.revealUntil=0
 $('remoteCode').hidden=true
 $('remoteCode').removeAttribute('src')
}
function showRemote(){
 if(view==='chat')drafts.set(key,$('prompt').value)
 if(view!=='remote')hideRemoteCode()
 view='remote'
 title();drawList()
 renderRemote()
 return requestRemote('state')
}
function remoteName(){
 return $('remoteName').value.trim()
}
function remoteAction(){
 return remoteModes.find(r=>r.checked)?.value||'local'
}
function remoteTimer(seconds){
 const pad=n=>String(n).padStart(2,'0')
 return pad(Math.floor(seconds/60))+':'+pad(seconds%60)
}
function renderRemote(){
 if(view!=='remote')return
 const {data:s,busy,error}=remoteUI
 const active=!!(s?.active||s?.paired),paired=!!s?.paired
 const waiting=active&&!paired
 const expires=Math.max(0,Math.ceil((Number(s?.expires||0)-Date.now())/1000))
 const qr=waiting&&expires&&s?.qr?.startsWith('data:image/png;base64,')?s.qr:''
 const concealed=!!demoSince&&remoteUI.revealUntil<=Date.now()
 const showQR=!!qr&&!concealed&&!document.hidden
 const issue=error||s?.error||(s&&!s.configured?'这个版本未配置远程服务。你仍可使用左侧的「手机扫码」。':'')
 const ready=!!s?.configured&&!error
 const set=(id,msg)=>{if($(id).textContent!==msg)$(id).textContent=msg}
 set('remoteError',issue);$('remoteError').hidden=!issue
 $('remoteTab').setAttribute('aria-current','page')
 const status=$('remoteStatus')
 const connected=paired&&s.online&&!issue
 status.classList.toggle('good',connected)
 status.classList.toggle('warn',!!issue)
 set('remoteStatus',issue?'连接异常':!s?'正在检查连接':paired?(connected?'已配对 · 在线':'已配对 · 暂未连接'):waiting?(qr?'等待扫码':'配对码已过期'):'尚未开启')
 $('remoteIndicator').hidden=!active
 $('remoteIndicator').textContent=paired?(connected?'在线':'已配对'):'待扫码'
 $('remoteRefresh').disabled=busy
 $('remoteName').disabled=busy||active||!ready
 $('remoteModes').disabled=busy||active||!ready
 $('remoteCreate').hidden=paired||!!(demoSince&&qr)
 $('remoteTasks').hidden=!paired
 $('remoteCreate').disabled=busy||!ready||!remoteName()
 $('remoteCreate').querySelector('span').textContent=busy?'正在处理…':waiting?'更换配对码':'生成远程配对码'
 $('remoteStop').hidden=!active
 $('remoteStop').disabled=busy
 set('remoteStop',paired?'关闭并撤销配对':'停止配对')
 $('remoteReveal').hidden=!demoSince||!qr
 $('remoteReveal').disabled=busy
 set('remoteReveal',showQR?'立即隐藏':'显示 30 秒')
 if(showQR){
  if($('remoteCode').getAttribute('src')!==qr)$('remoteCode').src=qr
  $('remoteCode').hidden=false
 }else hideRemoteCode()
 $('remoteSymbol').hidden=showQR
 const symbol=paired?'device-mobile':qr?'cloud-lock':waiting?'clock':'qrcode'
 if($('remoteSymbol').dataset.icon!==symbol){
  $('remoteSymbol').dataset.icon=symbol
  $('remoteSymbol').innerHTML=icon(symbol)
 }
 set('remoteStep',paired?'已配对的手机':'用自己的手机扫码')
 let headline='准备配对',detail='选好确认方式，生成一次性配对码，再用手机相机扫描。'
 if(!s){
  headline=issue?'无法读取配对状态':'正在读取配对状态'
  detail=issue?'请检查网络后刷新。':''
 }else if(paired){
  headline=connected?'手机已配对':'已保留手机配对'
  const last=s.lastSync?new Date(s.lastSync).toLocaleTimeString('zh-CN',{hour12:false,hour:'2-digit',minute:'2-digit',second:'2-digit'}):''
  detail=(last?'上次同步 '+last+'。':'')+'更换手机或调整权限前，请先撤销配对。'
 }else if(showQR){
  headline='有效期 '+remoteTimer(expires)
  detail='仅限本人扫码，请勿转发或公开展示。'
 }else if(qr){
  headline='展示模式已隐藏配对码'
  detail='远程配对码仅限本人使用。请先暂停投屏或录制。'
 }else if(waiting){
  headline='配对码已过期'
  detail='请更换配对码，或停止配对后调整权限。'
 }
 set('remoteHeadline',headline);set('remoteDetail',detail)
 let privacy='配对后，手机可以派任务和查看执行结果。配对码仅限本人使用。'
 if(remoteAction()==='read')privacy='手机批准后就会执行任务。只读限制写入，仍可能读取文件，请核对每条指令。'
 if(remoteAction()==='write')privacy='手机可以批准任务写入独立任务目录。仅限自己的手机配对，丢失后请立即撤销。'
 if(demoSince)privacy='展示模式下请勿向他人展示远程配对码。'+privacy
 set('remotePrivacy',privacy)
}
async function requestRemote(action,body={},manual=false){
 const updating=action!=='state'
 if(remoteUI.busy||(remoteUI.polling&&!manual&&!updating))return
 const seq=++remoteUI.seq
 remoteUI.busy=updating;remoteUI.polling=!updating
 if(updating)hideRemoteCode()
 renderRemote()
 try{
  const result=await api('remote-'+action,body)
  if(seq!==remoteUI.seq)return
  remoteUI.error=''
  remoteUI.data=result
  if(updating||result.active||result.paired||!remoteUI.changed){
   $('remoteName').value=(result.name||state.machine||'我的 Mac').slice(0,32)
   const mode=remoteModes.find(b=>b.value===result.mode)||remoteModes[0]
   mode.checked=true
  }
  if(updating)remoteUI.changed=false
  if(action==='stop')toast('已关闭远程派单')
  else if(manual&&view==='remote'&&!result.error&&result.configured)toast('已刷新配对状态')
 }catch(e){
  if(seq!==remoteUI.seq)return
  remoteUI.error=e.message||'暂时无法读取状态，请刷新重试。'
 }finally{
  if(seq===remoteUI.seq){remoteUI.busy=false;remoteUI.polling=false;renderRemote()}
 }
}
click('remoteTab',showRemote)
click('remoteTasks',showTasks)
click('remoteRefresh',()=>requestRemote('state',{},true))
click('remoteStop',async()=>{
 if(!confirm(remoteUI.data?.paired?'确定关闭远程派单并撤销手机配对？再次使用时需要重新扫码。':'确定停止配对？当前二维码与已建立的远程配对将失效。'))return
 await requestRemote('stop')
})
click('remoteCreate',async()=>{
 if(!remoteName()||remoteUI.data?.paired)return
 if(remoteUI.data?.active&&!confirm('更换后，之前的配对码将立即失效。继续吗？'))return
 await requestRemote('pair',{action:remoteAction(),prompt:remoteName()})
})
click('remoteReveal',()=>{
 if(remoteUI.revealUntil>Date.now())hideRemoteCode()
 else if(confirm('远程配对码仅限本人使用。确认当前没有投屏或录屏，再显示二维码。'))remoteUI.revealUntil=Date.now()+30000
 renderRemote()
})
$('remoteName').oninput=()=>{remoteUI.changed=true;renderRemote()}
$('remoteModes').onchange=()=>{remoteUI.changed=true;renderRemote()}
document.addEventListener('visibilitychange',()=>{
 if(view!=='remote')return
 if(document.hidden)hideRemoteCode()
 else requestRemote('state')
})
setInterval(()=>{if(view==='remote'&&!document.hidden)requestRemote('state')},5000)
setInterval(()=>{if(view==='remote'&&remoteUI.data?.active&&!remoteUI.data.paired)renderRemote()},1000)
// Local file inbox. Metadata can refresh independently of the active chat.
// Preview and attachment retrieval are always separate, explicit actions.
function inboxHeading(){
 const open=view==='inbox'
 $('inbox').hidden=!open
 $('inboxTab').classList.toggle('active',open)
 $('inboxRefresh').hidden=!open
 if(!open)return
 $('chat').hidden=true
 $('watch').hidden=true
 $('new').classList.remove('active')
 $('title').textContent='收到的文件'
 $('subtitle').textContent='仅保存在这台 Mac'
}
function updateFileBadge(count){
 inboxState.unread=count
 $('inboxBadge').hidden=!count
 $('inboxBadge').textContent=count||''
}
function resetInboxPrivacy(){
 const s=inboxState
 s.serial++
 s.files=[]
 s.baseline=null
 s.busy=false
 s.kind='all'
 s.received.clear()
 updateFileBadge(0)
 $('inboxList').replaceChildren()
 $('inboxCount').textContent=''
 $('inboxStatus').textContent=''
 $('inboxPrivacy').hidden=!demoSince
 $('inboxRefresh').disabled=false
 closeFilePreview()
 if(s.ready)loadInbox()
}
function showInbox(){
 if(view==='chat')drafts.set(key,$('prompt').value)
 view='inbox'
 updateFileBadge(0)
 title()
 drawList()
 drawInbox()
 loadInbox()
}
function readableSize(n){
 if(!Number.isFinite(n)||n<=0)return ''
 if(n<1024)return n+' B'
 return n<1048576?(n/1024).toFixed(1)+' KB':(n/1048576).toFixed(1)+' MB'
}
function fileInfo(file,metadata){
 const row=el('div',null,'fileItem')
 const kind=el('i',null,'fileKind'+(file.image?' imageKind':''))
 kind.innerHTML=icon(file.image?'photo':'file-description')
 const info=el('div',null,'fileInfo')
 const name=el('b',file.name||'未命名文件')
 name.title=name.textContent
 info.append(name,el('small',[readableSize(file.size),metadata].filter(Boolean).join(' · ')))
 row.append(kind,info)
 return row
}
function addAttachments(article,session,files){
 if(!Array.isArray(files))return
 for(const file of files){
  if(!file||typeof file!=='object')continue
  const ready=file.available&&file.id
  const desc=ready?(file.image?'手机图片':'手机文件'):'暂不可接收，请在手机网页用「传文件」发送'
  const row=fileInfo(file,desc)
  row.classList.add('chatFile')
  if(ready){
   const receive=el('button',null,'border receiveFile')
   receive.dataset.file=file.id
   receive.onclick=()=>receiveAttachment(session,file.id)
   drawReceiveButton(receive)
   row.append(receive)
  }
  article.append(row)
 }
}
function drawReceiveButton(button){
 const id=button.dataset.file,s=inboxState
 const busy=s.receiving.has(id),done=s.received.has(id)
 button.disabled=busy||done
 button.innerHTML=icon(done?'check':busy?'loader-2':'download')
 button.append(done?'已接收':busy?'正在接收…':'接收到 Mac')
}
async function receiveAttachment(session,id){
 const s=inboxState
 if(key!==session||view!=='chat'||s.receiving.has(id)||s.received.has(id))return
 const presentation=demoSince
 s.receiving.add(id)
 document.querySelectorAll('.receiveFile').forEach(drawReceiveButton)
 try{
  const received=await api('receive',{key:session,id})
  if(!received?.name||!received?.folder)throw Error('未收到文件保存确认，请核对收件箱。')
  if(presentation!==demoSince)return
  s.received.add(id)
  toast('附件已保存到「收到的文件」')
  loadInbox()
 }catch(e){if(presentation===demoSince)toast(e.message)}
 finally{
  s.receiving.delete(id)
  document.querySelectorAll('.receiveFile').forEach(drawReceiveButton)
 }
}
function drawInbox(){
 if(view!=='inbox')return
 const s=inboxState,root=$('inboxList')
 const files=s.files.filter(f=>s.kind==='all'||(s.kind==='image')===!!f.image)
 $('inboxPrivacy').hidden=!demoSince
 $('inboxCount').textContent=files.length||''
 for(const b of $('inboxFilters').children){
  const picked=b.dataset.kind===s.kind
  b.setAttribute('aria-pressed',String(picked))
  b.classList.toggle('picked',picked)
 }
 root.replaceChildren()
 if(!files.length){
  const empty=el('div',null,'inboxEmpty')
  const logo=el('i')
  logo.innerHTML=icon('inbox')
  empty.append(logo,el('h2',s.files.length?'没有这一类文件':demoSince?'本次展示还没有收到文件':'还没有收到文件'))
  empty.append(el('p',s.files.length?'选择「全部」查看其他文件。':'从手机接收的文件会出现在这里。'))
  root.append(empty)
  return
 }
 const list=el('div',null,'fileRows')
 for(const f of files){
  const t=new Date(f.created)
  const date=Number.isNaN(t.getTime())?'':t.toLocaleString('zh-CN',{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false})
  const row=fileInfo(f,date)
  if(f.image)row.append(btn('预览','preview',()=>previewFile(f),'fileAction previewFile'))
  row.append(btn('在访达中显示','folder-open',()=>api('reveal-file',{id:f.id}),'fileAction revealFile'))
  list.append(row)
 }
 root.append(list)
 root.append(el('small','仅列出最近 50 个文件。文件不会自动发送给模型。','inboxFoot'))
}
async function loadInbox(manual=false){
 const s=inboxState
 if(!s.ready||s.busy)return
 const serial=++s.serial
 s.busy=true
 $('inboxRefresh').disabled=true
 try{
  const response=await fetch('/api/inbox',{headers:{Authorization:'Bearer '+token},cache:'no-store',redirect:'error'})
  const data=await response.json()
  if(serial!==s.serial)return
  if(!response.ok||!Array.isArray(data.files))throw Error(data.error||'未能读取收件箱')
  const next=data.files.filter(f=>f?.id&&(!demoSince||f.created>=demoSince)).sort((a,b)=>b.created-a.created).slice(0,50)
  const count=s.baseline?next.filter(f=>!s.baseline.has(f.id)).length:0
  const changed=!s.baseline||JSON.stringify(next)!==JSON.stringify(s.files)
  s.baseline=new Set(next.map(f=>f.id))
  s.files=next
  $('inboxStatus').textContent=''
  if(count&&view!=='inbox'){
   updateFileBadge(s.unread+count)
   if(!$('modal').open&&!$('filePreview').open)toast('收到 '+count+' 个文件，请在左侧「收到的文件」中查看')
  }
  if(changed||manual)drawInbox()
  if(manual)toast('文件列表已刷新')
 }catch(e){
  if(serial===s.serial)$('inboxStatus').textContent='读取文件列表失败，请稍后刷新。'
 }finally{
  if(serial===s.serial){s.busy=false;$('inboxRefresh').disabled=false}
 }
}
function closeFilePreview(){
 inboxState.preview++
 $('filePreview').close()
 $('previewImage').removeAttribute('src')
 $('previewImage').hidden=true
 $('previewName').textContent='图片预览'
 $('previewHint').textContent=''
}
async function previewFile(file){
 const serial=++inboxState.preview
 const image=$('previewImage')
 $('previewName').textContent=file.name
 $('previewHint').textContent='正在读取图片…'
 image.hidden=true
 $('filePreview').showModal()
 try{
  const r=await fetch('/api/preview-file?id='+encodeURIComponent(file.id),{headers:{Authorization:'Bearer '+token},cache:'no-store',redirect:'error'})
  if(!r.ok)throw Error('暂时无法读取图片，请刷新文件列表。')
  const data=await r.blob()
  if(!/^image\/(jpeg|png|webp|gif)$/i.test(data.type))throw Error('无法预览此格式。')
  const url=await new Promise((resolve,reject)=>{
   const reader=new FileReader()
   reader.onload=()=>resolve(reader.result)
   reader.onerror=()=>reject(Error('读取图片失败'))
   reader.readAsDataURL(data)
  })
  if(serial!==inboxState.preview||!$('filePreview').open)return
  image.src=url
  await image.decode()
  if(serial!==inboxState.preview||!$('filePreview').open)return
  $('previewHint').textContent=''
  image.hidden=false
 }catch(e){if(serial===inboxState.preview)$('previewHint').textContent='无法预览这张图片，请在访达中查看。'}
}
click('inboxTab',showInbox)
click('inboxRefresh',()=>loadInbox(true))
click('inboxScan',pair)
click('closePreview',closeFilePreview)
$('filePreview').oncancel=e=>{e.preventDefault();closeFilePreview()}
$('filePreview').onclick=e=>{if(e.target===$('filePreview'))closeFilePreview()}
for(const b of $('inboxFilters').children)b.onclick=()=>{inboxState.kind=b.dataset.kind;drawInbox()}
setInterval(()=>{if(!document.hidden&&(view==='inbox'||state.lan))loadInbox()},5000)
