const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");
const source = path.join(__dirname,"..","plugin","ui","fingerprint");
const rpc = [], scoring = [];
let format, denied, polls;
const challenges = [292,300,332].map((expected_count,i)=>({id:String(i),expected_count,prompt:`Fixture challenge ${i}`}));
const ctx = vm.createContext({
  window:{axonhub:{
    async fetchChannel(id,key,body,background){
      rpc.push({id,key,body:JSON.parse(body),background});
      return {status:202,headers:{},body:JSON.stringify({jobID:String(rpc.length)})};
    },
    async pollChannelProbe(id){
      polls++;
      if(denied) return {status:200,headers:{},body:JSON.stringify({result:{status:403,apiFormat:format,body:'{"error":"denied"}'}})};
      const normalizedBody=JSON.stringify({choices:[{message:{content:"22, 101, 3"}}]});
      return {status:200,headers:{},body:JSON.stringify({result:{status:200,apiFormat:format,normalizedBody,body:"native"}})};
    },
    async fetch(url,init){
      scoring.push({url,init});
      const body=url.endsWith("/challenges")?{challenges}:{analysis:{decision:"partial",prediction:"test",prediction_name:"Fixture",results:[]},samples:[],built_at:"fixture"};
      return {status:200,headers:{},body:JSON.stringify(body)};
    }
  }},
  performance,console,setTimeout:cb=>{cb();return 0}
});
vm.runInContext(fs.readFileSync(path.join(source,"dataset.js"),"utf8").replace("export default ","const DATASET = "),ctx);
vm.runInContext(fs.readFileSync(path.join(source,"app.js"),"utf8").replace('import DATASET from "./dataset.js";',"").replace(/\nboot\(\);\s*$/,"\n"),ctx);
vm.runInContext("setStep=()=>{}",ctx);
const run=async ()=>{
 ctx.runCtx={channel:{id:"gid://axonhub/Channel/28"},key:"synthetic-user-key",model:"real-model",requestModel:"alias-model",apiFormat:format};
 return await vm.runInContext("runDubias(runCtx)",ctx);
};
(async()=>{
 for(format of ["openai/chat_completions","openai/responses","anthropic/messages","gemini/contents","gemini/interactions","ollama/chat","future/native-chat"]){
  denied=false;polls=0;rpc.length=0;scoring.length=0;
  const result=await run();
  assert.equal(result.ran,true);assert.equal(rpc.length,3);assert.equal(polls,3);
  assert(rpc.every(r=>r.id==="gid://axonhub/Channel/28"&&r.body.model==="alias-model"&&r.background&&r.body.stream===false));
  assert.equal(scoring.length,2);assert(scoring[0].url.endsWith("/challenges"));assert(scoring[1].url.endsWith("/analyze"));
  const submitted=JSON.parse(scoring[1].init.body);assert.equal(submitted.outputs.length,3);
  assert(!JSON.stringify(scoring).includes("synthetic-user-key"));assert(!JSON.stringify(scoring).includes("real-model"));
 }
 format="openai/responses";denied=true;polls=0;rpc.length=0;scoring.length=0;
 let result=await run();assert.equal(result.ran,false);assert.equal(rpc.length,1);assert.equal(polls,1);assert.equal(scoring.length,1);
 assert.equal(ctx.runCtx.accessDenied,true);
 console.log("Dubias uses the selected native channel for dynamically reported text protocols, exact model aliases and background polling; only sample text goes to scoring; 403 stops.");
})().catch(e=>{console.error(e);process.exitCode=1});
