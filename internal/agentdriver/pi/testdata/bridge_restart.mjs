import bridge from './bridge.ts';
import {createServer,createConnection} from 'node:net';
import {lstatSync,readdirSync} from 'node:fs';
import {dirname} from 'node:path';
import assert from 'node:assert/strict';
// A second session_start (a session switch, a reload) replaces the control
// and content sockets without a moment where their paths are missing: wi
// reads a missing control socket as an inactive runtime.
const callbacks=new Map();
const eventPath=process.env.WI_AGENT_EVENT_SOCKET;
const controlPath=process.env.WI_AGENT_CONTROL_SOCKET;
const relay=createServer(socket=>{let data='';socket.on('data',chunk=>{data+=chunk;if(data.includes('\n')) socket.end('{"accepted":true}\n');});});
await new Promise(resolve=>relay.listen(eventPath,resolve));
const ctx={isIdle:()=>true,hasPendingMessages:()=>false,shutdown:()=>{},sessionManager:{buildSessionProjection:()=>({messages:[]}),getLeafId:()=>'leaf',getSessionId:()=>'session',getSessionFile:()=>'native'},ui:{notify:()=>{}}};
bridge({on:(name,fn)=>callbacks.set(name,fn),sendUserMessage:()=>{},events:{},getThinkingLevel:()=>"medium"});
await callbacks.get('session_start')({},ctx);
await new Promise(resolve=>setTimeout(resolve,60));
const isSocket=()=>{try{return lstatSync(controlPath).isSocket();}catch{return false;}};
assert.equal(isSocket(),true);
const first=lstatSync(controlPath).ino;
let missing=0;
const watch=setInterval(()=>{if(!isSocket()) missing++;},0);
await callbacks.get('session_start')({},ctx);
for(let i=0;i<100&&lstatSync(controlPath).ino===first;i++) await new Promise(resolve=>setTimeout(resolve,5));
clearInterval(watch);
assert.equal(missing,0,'the control socket went missing while it was replaced');
assert.notEqual(lstatSync(controlPath).ino,first,'the second session did not replace the socket');
async function exchange(path,value){return await new Promise((resolve,reject)=>{const socket=createConnection(path);let data='';socket.on('error',reject);socket.on('connect',()=>socket.write(JSON.stringify(value)+'\n'));socket.on('data',chunk=>{data+=chunk;if(data.includes('\n')){socket.destroy();resolve(JSON.parse(data.split('\n')[0]));}});});}
const value=await exchange(controlPath,{protocol_version:1,runtime_id:'owner',work_item_id:'item',id:'after-restart',type:'prompt',message:'work',require_idle:true});
assert.equal(value.accepted,true);
// At work now, it says so when it refuses, so that wi waits for the turn's end.
const busy=await exchange(controlPath,{protocol_version:1,runtime_id:'owner',work_item_id:'item',id:'while-busy',type:'prompt',message:'more',require_idle:true});
assert.equal(busy.accepted,false);assert.equal(busy.reason,'not_idle');
// No private name is left behind.
assert.deepEqual(readdirSync(dirname(controlPath)).filter(name=>name.startsWith('.')),[]);
callbacks.get('session_shutdown')({},ctx);
await new Promise(resolve=>setTimeout(resolve,60));relay.close();process.exit(0);
