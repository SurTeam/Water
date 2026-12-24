'use strict';
(() => {
 const $=id=>document.getElementById(id), status=text=>{$('status').textContent=text;};
 const maxFrame=16*1024*1024, maxPending=16*1024*1024;
 const systemMono='ui-monospace, "SFMono-Regular", Menlo, Consolas, "Liberation Mono", monospace';
 const fontChoices=[
  {id:'default',label:'System default',ui:'system-ui, sans-serif',terminal:systemMono},
  {id:'monospace',label:'System monospace',ui:systemMono,terminal:systemMono},
  ...['Menlo','Monaco','SF Mono','Consolas','Cascadia Mono','Courier New','DejaVu Sans Mono','Liberation Mono','Ubuntu Mono','Noto Sans Mono','Droid Sans Mono'].map(name=>({id:name,label:name,ui:`"${name}", monospace`,terminal:`"${name}", monospace`,name}))
 ];
 const settingsKey='water.web.settings', serversKey='water.web.servers';
 let availableFonts=[],fontChoice=fontChoices[0];
 let socket, descriptor, requestID=0, requests=new Map(), panes=[], selected='', active=null;
 let generation=0, reconnectTimer, ctrl=false, retry=0, userClosed=false, connecting=false;
 let keyboardHidden=true, servers=[], controlsCollapsed=false;
 let workspaces=[],workspaceID='',closeTarget='',serverCloseShortcut='ctrl-alt-w',closeShortcutOverride=null;
 let e2eeSession=null, sendQueue=Promise.resolve();

 function closeShortcut(){return closeShortcutOverride??serverCloseShortcut;}
 function saveSettings(){try{localStorage.setItem(settingsKey,JSON.stringify({version:1,font:fontChoice.id,closeWorkspace:closeShortcutOverride}));$('settings-note').textContent='Saved in this browser for this website.';}catch{$('settings-note').textContent='Website storage is unavailable. Changes apply for this visit only.';}}
 function updateShortcut(){ $('close-workspace-shortcut').value=closeShortcut();$('close-workspace').title=`Close workspace (${closeShortcut()||'shortcut disabled'})`; }
 function requestCloseWorkspace(){
  if(document.querySelector('dialog[open]'))return;
  const workspace=workspaces.find(w=>w.id===workspaceID);if(!workspace)return;
  if(!(workspace.tabs||[]).length){command({type:'workspace.close',workspace_id:workspace.id}).catch(fail);return;}
  closeTarget=workspace.id;$('close-workspace-message').textContent=`Close ${workspace.title||'Workspace'} and all its tabs? Running processes will be stopped.`;$('close-workspace-dialog').showModal();
 }
 $('close-workspace').onclick=requestCloseWorkspace;
 $('close-workspace-cancel').onclick=()=>$('close-workspace-dialog').close();
 $('close-workspace-confirm').onclick=()=>{const id=closeTarget;$('close-workspace-dialog').close();if(id)command({type:'workspace.close',workspace_id:id}).catch(fail);};
 $('close-workspace-dialog').addEventListener('close',()=>{closeTarget='';restoreKeyboardFocus();});
 document.addEventListener('keydown',event=>{
  if(event.repeat||event.isComposing||document.querySelector('dialog[open]'))return;
  const parts=closeShortcut().toLowerCase().split('-'),key=parts.pop();
  if(!key||event.key.toLowerCase()!==key)return;
  if(event.ctrlKey!==parts.includes('ctrl')||event.altKey!==parts.includes('alt')||event.shiftKey!==parts.includes('shift')||event.metaKey!==parts.includes('cmd'))return;
  event.preventDefault();event.stopImmediatePropagation();requestCloseWorkspace();
 },true);
 $('close-workspace-shortcut').onchange=()=>{
  const value=$('close-workspace-shortcut').value.trim().toLowerCase();
  if(value&&!/^(?:(?:ctrl|alt|shift|cmd)-)+[a-z0-9]$/.test(value)){$('settings-note').textContent='Use modifiers and a letter or number, for example ctrl-alt-w, or leave empty to disable.';return;}
  closeShortcutOverride=value;saveSettings();updateShortcut();
 };
 $('close-workspace-reset').onclick=()=>{closeShortcutOverride=null;saveSettings();updateShortcut();};
 const decoder=new TextDecoder(), encoder=new TextEncoder();
 function fail(error){status(error instanceof Error?error.message:String(error));}
 function connectedLabel(){return e2eeSession?`Connected · ${e2eeSession.label}`:'Connected';}

 function parsePairingHash(hash){
  if(!hash)return null;
  const params=new URLSearchParams(hash.startsWith('#')?hash.slice(1):hash);
  const token=params.get('pair');
  const key=params.get('k')||'';
  if(!token || !/^[A-Za-z0-9_-]{43}$/.test(token))return null;
  if(key && !/^[A-Za-z0-9_-]{43}$/.test(key))return null;
  for(const k of params.keys()){
   if(k!=='pair' && k!=='k' && k!=='servers')return null;
  }
  return {token,key};
 }

 function parsePairingInput(raw){
  const text=raw.trim();
  if(!text)throw new Error('Enter a pairing code or link.');
  // Compact code: "<token>.<e2eeKey>" or bare "<token>" for the current origin.
  const dotMatch=/^([A-Za-z0-9_-]{43})(?:\.([A-Za-z0-9_-]{43}))?$/.exec(text);
  if(dotMatch){
   const target=new URL(location.origin+'/');
   const fragment=new URLSearchParams({pair:dotMatch[1]});
   if(dotMatch[2])fragment.set('k',dotMatch[2]);
   target.hash=fragment.toString();
   return target;
  }
  if(text.startsWith('pair=') || text.startsWith('#pair=')){
   const parsed=parsePairingHash(text);
   if(!parsed)throw new Error('Invalid pairing code.');
   const target=new URL(location.origin+'/');
   const fragment=new URLSearchParams({pair:parsed.token});
   if(parsed.key)fragment.set('k',parsed.key);
   target.hash=fragment.toString();
   return target;
  }
  return serverTarget(text.includes('://')?text:`http://${text}`,true);
 }

 function serverTarget(text,requireInvitation=false){
  let target;try{target=new URL(text);}catch{throw new Error('Enter an http:// or https:// server address.');}
  const parsed=parsePairingHash(target.hash);
  if(!['http:','https:'].includes(target.protocol)||target.username||target.password||target.pathname!=='/'||target.search||(target.hash&&!parsed)||(requireInvitation&&!parsed))throw new Error(requireInvitation?'This is not a Water pairing QR code or link.':'Use a server address or a Water pairing link.');
  return target;
 }
 function rememberServer(origin){servers=[origin,...servers.filter(value=>value!==origin)].slice(0,16);}
 function saveServers(){
  try{localStorage.setItem(serversKey,JSON.stringify({version:1,origins:servers}));}
  catch{$('server-note').textContent='Website storage is unavailable. Addresses are kept for this visit only.';}
 }
 function importServers(text){
  if(!text||text.length>8192)return;
  try{
   const saved=JSON.parse(text);
   if(saved.version!==1||!Array.isArray(saved.origins)||saved.origins.length>16)return;
   const valid=saved.origins.map(origin=>{if(typeof origin!=='string'||origin.length>512)throw new Error('Invalid address');const target=serverTarget(origin);if(target.origin!==origin)throw new Error('Invalid address');return origin;});
   for(const origin of valid.reverse())rememberServer(origin);
  }catch{}
 }
 function initServers(){
  try{importServers(localStorage.getItem(serversKey));}catch{}
  importServers(new URLSearchParams(location.hash.slice(1)).get('servers'));
  rememberServer(location.origin);saveServers();
  $('servers').replaceChildren();
  for(const origin of servers){const option=document.createElement('option');option.value=origin;option.textContent=origin;$('servers').append(option);}
  $('servers').value=location.origin;
 }
 function openServer(target){
  rememberServer(location.origin);rememberServer(target.origin);saveServers();
  const fragment=new URLSearchParams();
  const parsed=parsePairingHash(target.hash);
  if(parsed){
   fragment.set('pair',parsed.token);
   if(parsed.key)fragment.set('k',parsed.key);
  }
  fragment.set('servers',JSON.stringify({version:1,origins:servers}));
  target.hash=fragment.toString();
  // Same-origin hash navigation does not rerun boot or exchange the invitation.
  if(target.origin===location.origin){history.replaceState(null,'',target.href);location.reload();}
  else location.assign(target.href);
 }
 function updateKeyboardButton(){
  const label=keyboardHidden?'Show keyboard':'Hide keyboard';
  $('keyboard-toggle').textContent=label;$('keyboard-toggle').setAttribute('aria-label',label);
 }
 function setControlsCollapsed(collapsed,save=false){
  controlsCollapsed=collapsed;$('top-controls').hidden=collapsed;
  $('controls-toggle').textContent=collapsed?'▸':'▾';
  $('controls-toggle').setAttribute('aria-expanded',String(!collapsed));
  $('controls-toggle').setAttribute('aria-label',collapsed?'Expand controls':'Collapse controls');
  if(save)try{localStorage.setItem('water.web.controls',JSON.stringify({version:1,collapsed}));}catch{}
  requestAnimationFrame(resize);
 }
 function initControls(){
  try{const saved=JSON.parse(localStorage.getItem('water.web.controls')||'{}');controlsCollapsed=saved.version===1&&saved.collapsed===true;}catch{}
  setControlsCollapsed(controlsCollapsed);
 }
 $('controls-toggle').addEventListener('pointerdown',event=>event.preventDefault());
 $('controls-toggle').onclick=()=>setControlsCollapsed(!controlsCollapsed,true);
 function restoreKeyboardFocus(){if(active&&!keyboardHidden)active.term.focus();}
 function installedFont(name){
  const context=document.createElement('canvas').getContext('2d');
  if(!context)return false;
  const sample='mmmmmmmmmmWWWWWWWWWWiiiii0123456789';
  return ['monospace','serif','sans-serif'].some(fallback=>{
   context.font=`72px ${fallback}`;const baseline=context.measureText(sample).width;
   context.font=`72px "${name}", ${fallback}`;
   return Math.abs(context.measureText(sample).width-baseline)>.01;
  });
 }
 function applyFont(){
  document.documentElement.style.setProperty('--web-font',fontChoice.ui);
  if(active)active.term.options.fontFamily=fontChoice.terminal;
  Promise.resolve(document.fonts?.ready).then(()=>requestAnimationFrame(resize));
 }
 function initSettings(){
  availableFonts=fontChoices.filter(font=>!font.name || installedFont(font.name));
  for(const font of availableFonts){const option=document.createElement('option');option.value=font.id;option.textContent=font.label;$('font-family').append(option);}
  try{
   const saved=JSON.parse(localStorage.getItem(settingsKey)||'{}');
   fontChoice=availableFonts.find(font=>font.id===saved?.font)||fontChoices[0];
   if(typeof saved.closeWorkspace==='string')closeShortcutOverride=saved.closeWorkspace;
  }catch{
   $('settings-note').textContent='Website storage is unavailable or invalid. Changes still apply for this visit.';
  }
  $('font-family').value=fontChoice.id;applyFont();updateShortcut();
 }
 $('settings-open').onclick=()=>$('web-settings').showModal();
 $('font-family').onchange=()=>{
  fontChoice=availableFonts.find(font=>font.id===$('font-family').value)||fontChoices[0];
  applyFont();
  saveSettings();
 };
 $('web-settings').addEventListener('close',()=>{if(active&&!keyboardHidden)restoreKeyboardFocus();else $('settings-open').focus();});
 $('server-add').onclick=()=>$('server-dialog').showModal();
 $('server-close').onclick=()=>$('server-dialog').close();
 $('server-form').onsubmit=event=>{
  event.preventDefault();
  try{const value=$('server-address').value.trim();openServer(serverTarget(value.includes('://')?value:`http://${value}`));}
  catch(error){$('server-note').textContent=error.message;}
 };
 $('pair-code-form').onsubmit=event=>{
  event.preventDefault();
  try{
   const target=parsePairingInput($('pair-code').value);
   $('pair-code').value='';
   openServer(target);
  }catch(error){fail(error);}
 };
 $('servers').onchange=()=>{try{openServer(serverTarget($('servers').value));}catch(error){fail(error);}};
 $('scan-dismiss').onclick=()=>{$('scan-feedback').hidden=true;};
 function disconnect(){
  generation++; clearTimeout(reconnectTimer); connecting=false; e2eeSession=null; sendQueue=Promise.resolve();
  if(socket){socket.onclose=null;socket.close();socket=null;}
  for(const p of requests.values()){clearTimeout(p.timer);p.reject(new Error('Connection closed'));} requests.clear();
  if(active){active.term.dispose();active=null;}
 }
 function sendWireBytes(frameBytes){
  const ws=socket, sess=e2eeSession, gen=generation;
  sendQueue=sendQueue.then(async()=>{
   if(gen!==generation || !ws || ws.readyState!==WebSocket.OPEN)return;
   if(sess){ws.send(await sess.encryptRecord(frameBytes));}
   else{ws.send(frameBytes);}
  }).catch(error=>{fail(error);ws?.close();});
 }
 function rpc(method,params={}) {
  return new Promise((resolve,reject)=>{
   if(!socket || socket.readyState!==WebSocket.OPEN){reject(new Error('Not connected'));return;}
   if(requests.size>=64 || socket.bufferedAmount>1024*1024){reject(new Error('Connection is busy'));return;}
   const id=++requestID;
   const data=encoder.encode(JSON.stringify({build_variant:descriptor.build_variant,protocol_version:descriptor.protocol_version,request_id:id,method,params}));
   const frame=new Uint8Array(data.length+4); new DataView(frame.buffer).setUint32(0,data.length);frame.set(data,4);
   const timer=setTimeout(()=>{requests.delete(id);reject(new Error('Request timed out'));},10000);
   requests.set(id,{resolve,reject,timer});sendWireBytes(frame);
  });
 }
 async function command(command){
  const result=await rpc('command.dispatch',{command});
  if(result.status==='failed')throw new Error(result.error?.message||'Command failed');
  return result.result;
 }
 function input(data){
  if(!active || active.replaying)return;
  if(ctrl && data.length===1){data=String.fromCharCode(data.toUpperCase().charCodeAt(0)&31);ctrl=false;$('ctrl').setAttribute('aria-pressed','false');}
  command({type:'terminal.send_text',terminal_id:active.id,text:data}).catch(fail);
 }
 function output(slot,bytes){
  slot.pending+=bytes.length;
  if(slot.pending>maxPending){fail('Terminal output exceeded the buffer; reconnect to restore');socket?.close();return;}
  slot.term.write(bytes,()=>{slot.pending-=bytes.length;});
 }
 function event(id,seq,kind,bytes,columns,lines,code,isReplay=false){
  const slot=active;
  if(!slot || slot.id!==id)return;
  if(!slot.ready){
   slot.waitingBytes+=bytes?.length||0;
   if(slot.waiting.length>=256 || slot.waitingBytes>maxPending){fail('Terminal output backpressured; reconnecting');socket?.close();return;}
   slot.waiting.push([id,seq,kind,bytes,columns,lines,code]);return;
  }
  if(isReplay){
   // Server replay compacts/coalesces primary bursts, prepends evicted OSC state,
   // and appends alternate-screen snapshots, so replay seq values are monotonic
   // rather than strictly contiguous (+1).
   if(seq>slot.seq)slot.seq=seq;
  }else{
   if(seq<=slot.seq)return;
   if(slot.seq && seq!==slot.seq+1n){fail('Terminal sequence gap; reconnecting');socket?.close();return;}
   slot.seq=seq;
  }
  if(kind===1 && bytes)output(slot,bytes);
  else if(kind===2){
   slot.term.resize(columns,lines);
   // Another client can resize this PTY. Keep replay geometry, then refit
   // the foreground browser after queued output has finished rendering.
   slot.term.write('',()=>{if(active===slot && !slot.replaying)resize();});
  }
  else if(kind===3)status('Terminal exited'+(code===null?'':': '+code));
 }
 function binary(data){
  if(data.length<29)throw new Error('Invalid terminal frame');
  const v=new DataView(data.buffer,data.byteOffset,data.byteLength);
  const hex=Array.from(data.subarray(5,21),b=>b.toString(16).padStart(2,'0')).join('');
  const id=`${hex.slice(0,8)}-${hex.slice(8,12)}-${hex.slice(12,16)}-${hex.slice(16,20)}-${hex.slice(20)}`;
  const kind=data[4],seq=v.getBigUint64(21);
  if(kind===1 || kind===2){
   if(data.length<33)throw new Error('Invalid terminal geometry');
   event(id,seq,kind,data.subarray(33),v.getUint16(29),v.getUint16(31),null,false);
  }else if(kind===3){if(data.length<34)throw new Error('Invalid terminal exit');event(id,seq,kind,null,0,0,data[29]?v.getInt32(30):null,false);}
  else throw new Error('Unknown terminal event');
 }
 function frame(data){
  if(data[0]===0 && data[1]===87 && data[2]===84 && data[3]===52){binary(data);return;}
  const msg=JSON.parse(decoder.decode(data));
  if(msg.ok!==undefined){
   const p=requests.get(msg.request_id);if(!p)return;requests.delete(msg.request_id);clearTimeout(p.timer);
   if(msg.ok)p.resolve(msg.result);else p.reject(new Error(msg.error?.message||'Request failed'));
  }else if(msg.method==='push.snapshot')render(msg.params);
  else if(msg.method==='push.terminal_error' && active?.id===msg.params.terminal_id){active.ready=false;status(msg.params.message);}
 }
 function leaves(node,workspace,tab,result){
  if(!node)return;
  if(node.type==='split'){leaves(node.first,workspace,tab,result);leaves(node.second,workspace,tab,result);return;}
  const terminal=node.surface_state?.Terminal || node.terminal?.summary;
  if(terminal)result.push({id:terminal.terminal_id,pane:node.pane_id,workspace:workspace.id,tab:tab.id,label:`${workspace.title||'Workspace'} / ${tab.title||'Tab'} / ${terminal.title||terminal.process_name||'Terminal'}`});
 }
 function render(state){
  const next=[];
  workspaces=state.workspaces||[];
  if(!workspaces.some(w=>w.id===workspaceID))workspaceID=workspaces[0]?.id||'';
  const choices=$('workspaces');choices.replaceChildren();
  for(const workspace of workspaces){const option=document.createElement('option');option.value=workspace.id;option.textContent=workspace.title||'Workspace';choices.append(option);}
  choices.value=workspaceID;$('close-workspace').disabled=!workspaceID;$('new-tab').disabled=!workspaceID;
  for(const workspace of workspaces.filter(w=>w.id===workspaceID))for(const tab of workspace.tabs||[])leaves(tab.tree,workspace,tab,next);
  panes=next; const select=$('panes');select.replaceChildren();
  for(const pane of panes){const option=document.createElement('option');option.value=pane.id;option.textContent=pane.label;select.append(option);}
  if(!panes.some(p=>p.id===selected))selected=panes[0]?.id||'';
  select.value=selected;
  if(active?.id!==selected)attach(selected).catch(fail);
 }
 async function attach(id){
  const old=active;
  if(old){active=null;old.term.dispose();rpc('terminal.detach',{terminal_id:old.id}).catch(()=>{});}
  $('terminal').replaceChildren();
  if(!id){status(workspaceID?'Empty workspace. Create a tab.':'No workspaces. Create a workspace.');return;}
  const term=new Terminal({cursorBlink:true,fontSize:14,fontFamily:fontChoice.terminal,scrollback:2000,screenReaderMode:true,theme:{background:'#1e1e20',foreground:'#e4e4e4'}});
  const fit=new FitAddon.FitAddon();term.loadAddon(fit);term.open($('terminal'));
  term.textarea.addEventListener('focus',()=>{keyboardHidden=false;updateKeyboardButton();});
  const slot={id,term,fit,seq:0n,ready:false,replaying:true,pending:0,waiting:[],waitingBytes:0,sgrMouse:false};active=slot;
  if(term.parser){
   term.parser.registerCsiHandler({prefix:'?',final:'h'},params=>{for(let i=0;i<params.length;i++)if(params[i]===1006||params[i]===1016)slot.sgrMouse=true;return false;});
   term.parser.registerCsiHandler({prefix:'?',final:'l'},params=>{for(let i=0;i<params.length;i++)if(params[i]===1006||params[i]===1016)slot.sgrMouse=false;return false;});
   term.parser.registerEscHandler({final:'c'},()=>{slot.sgrMouse=false;return false;});
  }
  // Replay must not send terminal query replies or other input side effects.
  term.onData(data=>{if(active===slot && !slot.replaying)input(data);});
  const replay=await rpc('terminal.attach',{terminal_id:id});
  if(active!==slot)return;
  term.resize(replay.size.columns,replay.size.lines);
  if(replay.first_seq && BigInt(replay.first_seq)>1n)term.writeln('[Earlier terminal history is no longer retained]');
  slot.ready=true;
  for(const e of replay.replay||[]){
   if(typeof e.seq!=='string' || !/^\d+$/.test(e.seq))throw new Error('Invalid terminal sequence');
   const data=e.bytes?Uint8Array.from(atob(e.bytes),c=>c.charCodeAt(0)):null;
   event(id,BigInt(e.seq),e.type==='output'?1:e.type==='resize'?2:3,data,e.columns,e.lines,e.code,true);
  }
  if(typeof replay.last_seq==='string' && /^\d+$/.test(replay.last_seq)){
   const last=BigInt(replay.last_seq);
   if(last>slot.seq)slot.seq=last;
  }
  term.write('',()=>{if(active===slot){slot.replaying=false;status(connectedLabel());resize();}});
  const waiting=slot.waiting;slot.waiting=[];slot.waitingBytes=0;
  for(const args of waiting)event(...args,false);
 }
 function resize(){
  if(!active?.ready || active.replaying || document.hidden || !document.hasFocus())return;
  try{
   active.fit.fit();
   const size=`${active.term.cols}:${active.term.rows}`;
   if(size===active.sentSize)return;active.sentSize=size;
   command({type:'terminal.resize',terminal_id:active.id,columns:active.term.cols,lines:active.term.rows}).catch(fail);
  }catch(error){fail(error);}
 }
 async function focus(){
  if(!socket || socket.readyState!==WebSocket.OPEN)return;
  await rpc('session.focus',{focused:!document.hidden && document.hasFocus()});
  if(active)active.sentSize='';resize();
 }
 function paired(value){
  $('pairing-panel').hidden=value;
  for(const id of ['terminal-controls','terminal','keyboard-helpers','reconnect','logout'])$(id).hidden=!value;
 }
 async function exchangePairing(token,e2eeKey){
  status('Pairing…');
  const useE2EE=Boolean(e2eeKey && window.WaterE2EE);
  const result=await fetch('/api/pair',{method:'POST',credentials:'same-origin',headers:{'Content-Type':'application/json'},body:JSON.stringify({token,name:navigator.userAgent.slice(0,80),e2ee:useE2EE})});
  if(!result.ok)throw new Error('Pairing failed: '+await result.text());
  const body=await result.json().catch(()=>({}));
  if(body.e2ee && e2eeKey)await window.WaterE2EE.storeRootKey(location.origin,e2eeKey);
  else if(!body.e2ee && window.WaterE2EE)await window.WaterE2EE.clearRootKey(location.origin);
 }
 async function pairIfNeeded(token,e2eeKey){
  const existing=await fetch('/api/session',{credentials:'same-origin',cache:'no-store'});
  if(existing.status===401)await exchangePairing(token,e2eeKey);
  else if(existing.ok){
   const info=await existing.json().catch(()=>({}));
   if(info.e2ee && window.WaterE2EE && !(await window.WaterE2EE.hasRootKey(location.origin)) && e2eeKey)await window.WaterE2EE.storeRootKey(location.origin,e2eeKey);
  }else throw new Error('Server unavailable');
 }
 function scanStatus(text){setControlsCollapsed(false);$('scan-feedback').hidden=false;$('scan-message').textContent=text;}
 async function loadPhoto(file){
  const url=URL.createObjectURL(file);
  try{return await new Promise((resolve,reject)=>{
   const image=new Image(),timer=setTimeout(()=>reject(new Error('Photo loading timed out. Try a smaller JPEG or PNG.')),10000);
   image.onload=()=>{clearTimeout(timer);resolve(image);};
   image.onerror=()=>{clearTimeout(timer);reject(new Error('Could not read this photo. Try JPEG/PNG, or paste the pairing link or code.'));};
   image.src=url;
  });}finally{URL.revokeObjectURL(url);}
 }
 function decodePixels(pixels,remaining){
  return new Promise((resolve,reject)=>{
   const worker=new Worker('/qr-worker.js');
   const timer=setTimeout(()=>finish(new Error('QR decoding timed out. Try a closer, clearer photo.')),Math.max(1,Math.min(8000,remaining)));
   function finish(error,text){clearTimeout(timer);worker.terminate();error?reject(error):resolve(text);}
   worker.onmessage=event=>finish(event.data.error?new Error(event.data.error):null,event.data.text);
   worker.onerror=()=>finish(new Error('QR decoder could not start. Reload this page and try again.'));
   worker.postMessage({pixels:pixels.data.buffer,width:pixels.width,height:pixels.height},[pixels.data.buffer]);
  });
 }
 async function scanImage(input){
  const file=input.files?.[0];input.value='';if(!file)return;
  $('scan-qr').disabled=$('choose-qr').disabled=true;$('scan-dismiss').disabled=true;
  try{
   scanStatus('Reading photo on this device…');
   if(file.size>20*1024*1024)throw new Error('Choose an image smaller than 20 MB.');
   const image=await loadPhoto(file),width=image.naturalWidth,height=image.naturalHeight;
   if(!width||!height||width*height>64000000)throw new Error('This image is too large. Choose a smaller photo.');
   const deadline=Date.now()+15000;
   let text='';
   for(const [edge,crop] of [[1600,1],[2400,1],[2400,.5],[1000,1],[800,1]]){
    scanStatus('Looking for a QR code on this device…');
    if(Date.now()>deadline)throw new Error('QR decoding timed out. Try a closer, clearer photo.');
    const sourceWidth=width*crop,sourceHeight=height*crop,scale=Math.min(1,edge/Math.max(sourceWidth,sourceHeight));
    const canvas=document.createElement('canvas');canvas.width=Math.max(1,Math.round(sourceWidth*scale));canvas.height=Math.max(1,Math.round(sourceHeight*scale));
    const context=canvas.getContext('2d',{willReadFrequently:true});
    if(!context)throw new Error('This browser could not read the photo.');
    context.drawImage(image,(width-sourceWidth)/2,(height-sourceHeight)/2,sourceWidth,sourceHeight,0,0,canvas.width,canvas.height);
    const pixels=context.getImageData(0,0,canvas.width,canvas.height);
    try{text=await decodePixels(pixels,deadline-Date.now());}finally{canvas.width=canvas.height=1;}
    if(text)break;
   }
   if(!text)throw new Error('No QR code found. Move closer, keep the whole code in view, and try again. You can also paste the pairing code or link.');
   const target=serverTarget(text,true);
   scanStatus(`QR recognized. Opening ${target.origin}…`);openServer(target);
  }catch(error){scanStatus(error instanceof Error?error.message:String(error));}
  finally{$('scan-qr').disabled=$('choose-qr').disabled=false;$('scan-dismiss').disabled=false;}
 }
 async function connect(){
  disconnect();const current=generation;userClosed=false;connecting=true;status('Connecting…');
  const info=await fetch('/api/session',{credentials:'same-origin',cache:'no-store'});
  if(info.status===401){connecting=false;paired(false);status('Not paired. Scan a QR code or paste a pairing string to connect.');return;}
  if(!info.ok){connecting=false;throw new Error('Server unavailable');}
  const data=await info.json();if(current!==generation)return;
  const requireE2EE=Boolean(data.e2ee);
  const hasKey=requireE2EE && window.WaterE2EE && await window.WaterE2EE.hasRootKey(location.origin);
  if(requireE2EE && !hasKey){
   connecting=false;paired(false);
   status('Missing local E2EE key for this browser. Unpair or pair again with a new QR/code.');
   return;
  }
  paired(true);
  descriptor=data.server;serverCloseShortcut=data.shortcuts?.close_workspace??'ctrl-alt-w';updateShortcut();
  if(descriptor.api_signature!=='water-control/v6' || descriptor.protocol_version!==5){connecting=false;throw new Error('This Web client and server are incompatible');}
  const ws=new WebSocket(location.origin.replace(/^http/,'ws')+'/ws');ws.binaryType='arraybuffer';socket=ws;
  let wireBuffer=new Uint8Array(), plainBuffer=new Uint8Array(), processing=Promise.resolve();
  let handshakeResolve=null, handshakeReject=null, handshakeDone=!requireE2EE;
  let lastErrorText='';

  function appendBytes(dst,src){
   if(dst.length+src.length>maxFrame+1024*1024)throw new Error('Frame buffer limit exceeded');
   const joined=new Uint8Array(dst.length+src.length);joined.set(dst);joined.set(src,dst.length);return joined;
  }
  async function feedPlain(bytes){
   plainBuffer=appendBytes(plainBuffer,bytes);
   while(plainBuffer.length>=4){
    const length=new DataView(plainBuffer.buffer,plainBuffer.byteOffset,4).getUint32(0);
    if(length>maxFrame)throw new Error('Frame size limit exceeded');
    if(plainBuffer.length<length+4)break;
    const payload=plainBuffer.slice(4,length+4);plainBuffer=plainBuffer.slice(length+4);frame(payload);await Promise.resolve();
   }
  }

  ws.onmessage=e=>{
   processing=processing.then(async()=>{
    if(current!==generation)return;
    const incoming=new Uint8Array(e.data);
    if(!requireE2EE){
     await feedPlain(incoming);
     return;
    }
    wireBuffer=appendBytes(wireBuffer,incoming);
    while(wireBuffer.length>=4){
     const length=new DataView(wireBuffer.buffer,wireBuffer.byteOffset,4).getUint32(0);
     if(length>maxFrame+1024)throw new Error('Encrypted frame size limit exceeded');
     if(wireBuffer.length<length+4)break;
     const payload=wireBuffer.slice(4,length+4);wireBuffer=wireBuffer.slice(length+4);
     if(!handshakeDone){
      const reply=JSON.parse(decoder.decode(payload));
      if(reply.type!=='e2ee.hello' || reply.version!==2 || !reply.server_nonce)throw new Error('Invalid WTE2 handshake reply');
      handshakeDone=true;
      if(handshakeResolve){const r=handshakeResolve;handshakeResolve=handshakeReject=null;r(reply);}
     }else{
      const plain=await e2eeSession.decryptRecord(payload);
      await feedPlain(plain);
     }
    }
   }).catch(error=>{
    lastErrorText=error instanceof Error?error.message:String(error);
    if(handshakeReject){const r=handshakeReject;handshakeResolve=handshakeReject=null;r(error);}
    fail(error);ws.close();
   });
  };
  ws.onopen=async()=>{
   try{
    if(requireE2EE){
     const helloState=await window.WaterE2EE.createClientHello();
     if(current!==generation)return;
     const helloBytes=encoder.encode(JSON.stringify(helloState.message));
     const helloFrame=new Uint8Array(helloBytes.length+4);
     new DataView(helloFrame.buffer).setUint32(0,helloBytes.length);helloFrame.set(helloBytes,4);
     const replyPromise=new Promise((resolve,reject)=>{
      const timer=setTimeout(()=>reject(new Error('E2EE handshake timed out')),8000);
      handshakeResolve=v=>{clearTimeout(timer);resolve(v);};
      handshakeReject=err=>{clearTimeout(timer);reject(err);};
     });
     ws.send(helloFrame);
     const reply=await replyPromise;
     if(current!==generation)return;
     e2eeSession=await window.WaterE2EE.completeHandshake(location.origin,helloState,reply,data.server_id||'',data.device?.id||'');
    }
    await rpc('session.open',{role:'web',compact_snapshots:true,client:{build_variant:descriptor.build_variant,protocol_version:5,api_signature:'water-control/v6',capabilities:['terminal-stream/v1','window-selection/v1']}});
    if(current!==generation)return;connecting=false;retry=0;await focus();render(await rpc('state.dump'));
   }catch(error){
    connecting=false;lastErrorText=error instanceof Error?error.message:String(error);
    fail(error);ws.close();
   }
  };
  ws.onclose=()=>{
   connecting=false;
   if(current!==generation || userClosed)return;
   status(lastErrorText?`Disconnected (${lastErrorText}). Reconnecting…`:'Disconnected. Reconnecting…');
   reconnectTimer=setTimeout(()=>connect().catch(fail),Math.min(1000*2**retry++,15000));
  };
  ws.onerror=()=>status('Connection error');
 }
 async function boot(){
  const fragment=new URLSearchParams(location.hash.slice(1)),token=fragment.get('pair'),e2eeKey=fragment.get('k')||'';
  history.replaceState(null,'',location.pathname);
  if(token)await pairIfNeeded(token,e2eeKey);
  await connect();
 }
 $('scan-qr').onclick=()=>$('qr-camera').click();
 $('choose-qr').onclick=()=>$('qr-image').click();
 for(const id of ['qr-camera','qr-image'])$(id).onchange=()=>scanImage($(id));
 $('workspaces').onchange=()=>{workspaceID=$('workspaces').value;selected='';render({workspaces});};
 $('panes').onchange=()=>{selected=$('panes').value;attach(selected).catch(fail);};
 $('reconnect').onclick=()=>connect().catch(fail);
 $('logout').onclick=async()=>{try{const response=await fetch('/api/logout',{method:'POST'});if(!response.ok)throw new Error('Could not unpair');userClosed=true;if(window.WaterE2EE)await window.WaterE2EE.clearRootKey(location.origin);disconnect();paired(false);status('Unpaired. Scan a new QR code or paste a pairing string to reconnect.');}catch(error){fail(error);}};
 $('new-workspace').onclick=()=>command({type:'workspace.new'}).catch(fail);
 $('new-tab').onclick=()=>{if(workspaceID)command({type:'tab.new_in_workspace',workspace_id:workspaceID}).catch(fail);};
 $('split').onclick=()=>{const p=panes.find(p=>p.id===selected);if(p)command({type:'pane.split',pane_id:p.pane,direction:'right'}).catch(fail);};
 $('keyboard-toggle').onclick=()=>{
  if(!active)return;
  keyboardHidden=!keyboardHidden;
  if(keyboardHidden){ctrl=false;$('ctrl').setAttribute('aria-pressed','false');active.term.blur();}
  else active.term.focus();
  updateKeyboardButton();viewportChanged();
 };
 $('ctrl').onclick=()=>{ctrl=!ctrl;$('ctrl').setAttribute('aria-pressed',String(ctrl));restoreKeyboardFocus();};
 document.querySelectorAll('[data-key],#ctrl,#keyboard-toggle').forEach(button=>button.addEventListener('pointerdown',e=>e.preventDefault()));
 document.querySelectorAll('[data-key]').forEach(button=>{button.onclick=()=>{input(JSON.parse('"'+button.dataset.key+'"'));restoreKeyboardFocus();};});
 new ResizeObserver(()=>resize()).observe($('terminal'));
 window.addEventListener('focus',()=>focus().catch(fail));window.addEventListener('blur',()=>focus().catch(fail));
 document.addEventListener('visibilitychange',()=>{if(!document.hidden && !connecting && socket?.readyState!==WebSocket.OPEN)connect().catch(fail);else focus().catch(fail);});
 // Mobile keyboards can shrink/pan the visual viewport without changing
 // layout viewport units. Keep the whole flex layout inside the visible area.
 let viewportFrame=0;
 function syncViewport(){
  viewportFrame=0;
  const viewport=window.visualViewport,style=document.documentElement.style;
  style.setProperty('--viewport-height',`${viewport?.height ?? window.innerHeight}px`);
  style.setProperty('--viewport-top',`${viewport?.offsetTop ?? 0}px`);
  resize();
 }
 function viewportChanged(){if(!viewportFrame)viewportFrame=requestAnimationFrame(syncViewport);}
 window.addEventListener('resize',viewportChanged);
 if(window.visualViewport){
  window.visualViewport.addEventListener('resize',viewportChanged);
  window.visualViewport.addEventListener('scroll',viewportChanged);
 }
 function terminalCellAt(clientX,clientY){
  if(!active)return {col:1,row:1};
  const term=active.term;
  const host=term.element?.querySelector('.xterm-screen') || $('terminal');
  const rect=host.getBoundingClientRect();
  const cols=Math.max(1,term.cols||80), rows=Math.max(1,term.rows||24);
  const col=rect.width>0?Math.floor(((clientX-rect.left)/rect.width)*cols)+1:1;
  const row=rect.height>0?Math.floor(((clientY-rect.top)/rect.height)*rows)+1:1;
  return {col:Math.max(1,Math.min(cols,col)),row:Math.max(1,Math.min(rows,row))};
 }
 function sendRawInput(data){
  if(!active || active.replaying || !data)return;
  command({type:'terminal.send_text',terminal_id:active.id,text:data}).catch(fail);
 }
 function dispatchScroll(deltaLines,clientX,clientY){
  if(!active || active.replaying || !deltaLines)return;
  const slot=active, term=slot.term;
  const mouseMode=term.modes?.mouseTrackingMode||'none';
  if(mouseMode!=='none'){
   const {col,row}=terminalCellAt(clientX,clientY);
   const btn=deltaLines<0?64:65;
   const steps=Math.min(Math.abs(deltaLines),8);
   const seq=slot.sgrMouse
    ?`\x1b[<${btn};${col};${row}M`
    :`\x1b[M${String.fromCharCode(32+btn,32+Math.min(col,223),32+Math.min(row,223))}`;
   sendRawInput(seq.repeat(steps));
   return;
  }
  if(term.buffer?.active?.type==='alternate'){
   const appCursor=Boolean(term.modes?.applicationCursorKeysMode);
   const key=deltaLines<0?(appCursor?'\x1bOA':'\x1b[A'):(appCursor?'\x1bOB':'\x1b[B');
   const steps=Math.min(Math.abs(deltaLines),6);
   sendRawInput(key.repeat(steps));
   return;
  }
  term.scrollLines(deltaLines);
 }
 function initTerminalScroll(){
  const host=$('terminal');
  let tracking=false, dragging=false, touchId=null, startX=0, startY=0, prevY=0, lastX=0, lastY=0, lastTime=0;
  let pixelCarry=0, velocity=0, momentumFrame=0, wheelCarry=0;
  let tuiPending=0, tuiFrame=0, tuiX=0, tuiY=0;
  function lineHeight(){
   if(!active)return 20;
   const screen=active.term.element?.querySelector('.xterm-screen') || host;
   const rect=screen.getBoundingClientRect();
   return Math.max(12,rect.height/Math.max(1,active.term.rows||24));
  }
  function stopMomentum(){
   if(momentumFrame){cancelAnimationFrame(momentumFrame);momentumFrame=0;}
  }
  function flushTuiScroll(){
   tuiFrame=0;
   const lines=tuiPending;tuiPending=0;
   if(lines)dispatchScroll(lines,tuiX,tuiY);
  }
  function emitLines(lines,clientX,clientY){
   if(!active || active.replaying || !lines)return;
   const term=active.term;
   const isTui=(term.modes?.mouseTrackingMode||'none')!=='none' || term.buffer?.active?.type==='alternate';
   if(!isTui){
    term.scrollLines(lines);
    return;
   }
   tuiPending+=lines;tuiX=clientX;tuiY=clientY;
   if(!tuiFrame)tuiFrame=requestAnimationFrame(flushTuiScroll);
  }
  function stepPixels(dy,clientX,clientY){
   pixelCarry+=dy;
   const lh=lineHeight();
   const lines=Math.trunc(pixelCarry/lh);
   if(lines!==0){
    pixelCarry-=lines*lh;
    emitLines(lines,clientX,clientY);
   }
  }
  function findTouch(list){
   if(touchId===null)return list[0]||null;
   for(let i=0;i<list.length;i++)if(list[i].identifier===touchId)return list[i];
   return null;
  }
  // Use capture phase so xterm.js's bubble-phase touchstart/touchmove listeners
  // (which call stopPropagation) never swallow or fight continuous mobile drags.
  host.addEventListener('touchstart',e=>{
   stopMomentum();
   if(e.touches.length!==1){tracking=false;dragging=false;touchId=null;return;}
   const t=e.touches[0];
   tracking=true;dragging=false;touchId=t.identifier;
   startX=t.clientX;startY=t.clientY;
   prevY=t.clientY;lastX=t.clientX;lastY=t.clientY;
   lastTime=performance.now();pixelCarry=0;velocity=0;
  },{capture:true,passive:true});
  host.addEventListener('touchmove',e=>{
   if(!tracking || e.touches.length!==1){tracking=false;dragging=false;touchId=null;return;}
   const t=findTouch(e.touches);
   if(!t){tracking=false;dragging=false;touchId=null;return;}
   if(!dragging){
    const totalX=t.clientX-startX, totalY=t.clientY-startY;
    if(Math.abs(totalY)<4 && Math.abs(totalX)<4)return;
    if(Math.abs(totalX)>20 && Math.abs(totalY)<6)return;
    dragging=true;
   }
   e.preventDefault();
   e.stopPropagation();
   const now=performance.now();
   const dt=Math.max(1,now-lastTime);
   // Natural mobile scroll: dragging finger up (curY < prevY) scrolls down (newer).
   const dy=prevY-t.clientY;
   prevY=t.clientY;lastX=t.clientX;lastY=t.clientY;lastTime=now;
   if(dy!==0){
    velocity=velocity*0.55+(dy/dt)*0.45;
    stepPixels(dy,lastX,lastY);
   }
  },{capture:true,passive:false});
  function finishTouch(e){
   if(!tracking)return;
   const wasDragging=dragging;
   const shouldCoast=dragging && Math.abs(velocity)>0.12 && active;
   const slot=active;
   tracking=false;dragging=false;touchId=null;
   if(wasDragging)e.stopPropagation();
   if(!shouldCoast)return;
   let prevFrameTime=performance.now();
   function coast(now){
    momentumFrame=0;
    if(active!==slot || !active || active.replaying){velocity=0;return;}
    const dt=Math.min(48,Math.max(1,now-prevFrameTime));
    prevFrameTime=now;
    stepPixels(velocity*dt,lastX,lastY);
    velocity*=Math.pow(0.92,dt/16);
    if(Math.abs(velocity)>=0.08)momentumFrame=requestAnimationFrame(coast);
    else velocity=0;
   }
   momentumFrame=requestAnimationFrame(coast);
  }
  host.addEventListener('touchend',finishTouch,{capture:true,passive:true});
  host.addEventListener('touchcancel',()=>{tracking=false;dragging=false;touchId=null;velocity=0;stopMomentum();},{capture:true,passive:true});
  // Desktop wheel/trackpad forwarding for alternate-screen TUIs that do not enable mouse tracking.
  host.addEventListener('wheel',e=>{
   if(!active || active.replaying)return;
   const term=active.term;
   const mouseMode=term.modes?.mouseTrackingMode||'none';
   if(mouseMode!=='none' || term.buffer?.active?.type!=='alternate')return;
   e.preventDefault();
   const lh=lineHeight();
   const dy=e.deltaMode===1?e.deltaY*lh:e.deltaMode===2?e.deltaY*lh*(term.rows||24):e.deltaY;
   wheelCarry+=dy;
   const lines=Math.trunc(wheelCarry/lh);
   if(lines!==0){
    wheelCarry-=lines*lh;
    dispatchScroll(lines,e.clientX,e.clientY);
   }
  },{passive:false});
 }
 function initZoomGuard(){
  const block=e=>e.preventDefault();
  document.addEventListener('gesturestart',block,{passive:false});
  document.addEventListener('gesturechange',block,{passive:false});
  document.addEventListener('gestureend',block,{passive:false});
  document.addEventListener('touchstart',e=>{if(e.touches.length>1)e.preventDefault();},{passive:false});
  document.addEventListener('touchmove',e=>{if(e.touches.length>1)e.preventDefault();},{passive:false});
 }
 initSettings();
 initServers();
 initControls();
 initZoomGuard();
 initTerminalScroll();
 updateKeyboardButton();
 syncViewport();
 boot().catch(fail);
})();
