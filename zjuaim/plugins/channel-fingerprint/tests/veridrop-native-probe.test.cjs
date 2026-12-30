const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");
const source = path.join(__dirname,"..","plugin","ui","fingerprint");
let format, denied, next, requests, external, canceled;
const ctx=vm.createContext({window:{axonhub:{
  async fetchChannel(id,key,body,background,pin){
    requests.push({id,key,body:JSON.parse(body),background,pin});
    return {status:202,body:JSON.stringify({jobID:"host-job"})};
  },
  async pollChannelProbe(){
    return {status:200,body:JSON.stringify({result:{status:denied?403:200,apiFormat:format,body:'{"object":"response"}',normalizedBody:'{"choices":[]}'}})};
  },
  async fetch(url,init){
    const body=JSON.parse(init.body); external.push(body);
    if(url.endsWith("/start"))return {status:200,body:JSON.stringify({job:"fixture-job-1234567890"})};
    if(body.cancel){canceled=true;return {status:200,body:'{"status":"canceled"}'};}
    if(next++===0)return {status:200,body:JSON.stringify({status:"probe",probe:{id:1,body:{model:"untrusted-alias",messages:[{role:"user",content:"fixture"}]}}})};
    assert.equal(body.reply.api_format,format); assert.equal(body.reply.raw,'{"object":"response"}');
    return {status:200,body:JSON.stringify({status:"done",report:{api_format:format,results:[],total_score:80,verdict:"passed"}})};
  }
}},performance,console,setTimeout:cb=>{cb();return 0}});
vm.runInContext(fs.readFileSync(path.join(source,"dataset.js"),"utf8").replace("export default ","const DATASET = "),ctx);
vm.runInContext(fs.readFileSync(path.join(source,"app.js"),"utf8").replace('import DATASET from "./dataset.js";',"").replace(/\nboot\(\);\s*$/,"\n"),ctx);
vm.runInContext("setStep=()=>{}",ctx);
async function run(){
 next=0;requests=[];external=[];canceled=false;
 ctx.runCtx={channel:{id:"gid://axonhub/Channel/1",baseURL:"https://secret-channel.test"},key:"synthetic-secret",model:"actual",requestModel:"mapped",apiFormat:format};
 const result=await vm.runInContext("runVeridrop(runCtx)",ctx);
 assert.equal(requests.length,1);assert.equal(requests[0].body.model,"mapped");
 assert.equal(requests[0].pin,format);assert.equal(requests[0].background,true);
 assert(!JSON.stringify(external).includes("synthetic-secret"));assert(!JSON.stringify(external).includes("secret-channel.test"));
 return result;
}
(async()=>{for(format of ["openai/responses","openai/chat_completions","anthropic/messages","gemini/contents","gemini/interactions","ollama/chat","future/text_generation"]){denied=false;assert.equal((await run()).ran,true);}
format="openai/responses";denied=true;assert.equal((await run()).ran,false);assert.equal(canceled,true);
console.log("Veridrop uses pinned selected channels, exact aliases and original evidence, never sends credentials or URL, and stops on 403.");
})().catch(e=>{console.error(e);process.exitCode=1});
