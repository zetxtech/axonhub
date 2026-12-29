const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");
const source = path.join(__dirname, "..", "plugin", "ui", "fingerprint");
const requests = [];
const events = [];
let fixture;
const ctx = vm.createContext({
  window: { axonhub: { fetchChannel: async (id, key, body) => {
    requests.push({id,key,body:JSON.parse(body)});
    return fixture;
  } } },
  performance, console
});
vm.runInContext(fs.readFileSync(path.join(source,"dataset.js"),"utf8").replace("export default ", "const DATASET = "),ctx);
vm.runInContext(fs.readFileSync(path.join(source,"app.js"),"utf8")
  .replace('import DATASET from "./dataset.js";',"").replace(/\nboot\(\);\s*$/,"\n"),ctx);
ctx.events=events;
vm.runInContext("setStep=(...args)=>events.push(args)",ctx);
const check=code=>vm.runInContext(code,ctx);
const clone=x=>JSON.parse(JSON.stringify(x));
(async()=>{
  const canonical=JSON.stringify({id:"chatcmpl_normalized",object:"chat.completion",model:"model-test",choices:[{message:{role:"assistant",content:"OK"}}],usage:{prompt_tokens:3,completion_tokens:1,total_tokens:4}});
  for(const [apiFormat,raw] of [
    ["openai/chat_completions",canonical],
    ["openai/responses",JSON.stringify({object:"response",id:"resp_native",model:"model-test",output:[],usage:{input_tokens:3,output_tokens:1,total_tokens:4}})],
    ["anthropic/messages",JSON.stringify({id:"msg_native",type:"message",model:"model-test",content:[],usage:{input_tokens:3,output_tokens:1}})],
    ["gemini/contents",JSON.stringify({candidates:[],usageMetadata:{promptTokenCount:3,candidatesTokenCount:1,totalTokenCount:4}})]
  ]){
    ctx.runCtx={channel:{id:"gid://axonhub/Channel/1",type:"provider",baseURL:"https://not-used.invalid"},key:"synthetic-key",model:"model-test",claim:"openai",tokenizerProbe:false,structureProbe:false,plan:{}};
    fixture={status:200,apiFormat,body:raw,normalizedBody:canonical,headers:{}};
    const report=clone(await check("runLocal(runCtx)"));
    assert.equal(report.aborted,false);
    assert.equal(report.evidence.find(x=>x.id==="billing").status,"pass");
    assert.equal(report.evidence.find(x=>x.id==="completeness").status,"info");
    assert.equal(report.samples.response,raw);
    const last=requests.at(-1);
    assert.equal(last.id,"gid://axonhub/Channel/1");
    assert.equal(last.body.model,"model-test");
    assert.equal(last.body.messages.length,1);
  }
  const n=requests.length;
  ctx.runCtx={channel:{id:"gid://axonhub/Channel/2",type:"openai_responses"},key:"synthetic-key",model:"model-test",claim:"openai",tokenizerProbe:true,structureProbe:true,plan:{tokenizer:true}};
  fixture={status:403,apiFormat:"openai/responses",body:'{"error":"denied"}',headers:{}};
  const denied=clone(await check("runLocal(runCtx)"));
  assert.equal(denied.accessDenied,true);assert.equal(denied.aborted,true);
  const subsequent=clone(await check("chatRequest(runCtx, 'model-test', {messages:[]})"));
  assert.equal(subsequent.code,"ACCESS_DENIED");
  assert.equal(requests.length,n+1);
  console.log("Four native protocol fixtures preserve raw wire evidence; probe RPC uses only the selected channel; 403 stops all further requests.");
})().catch(err=>{console.error(err);process.exitCode=1});
