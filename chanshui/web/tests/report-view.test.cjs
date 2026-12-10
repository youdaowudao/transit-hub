const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const ts = require("typescript");
const source = fs.readFileSync(path.join(__dirname,"../lib/report-view.ts"),"utf8");
const compiled = ts.transpileModule(source,{compilerOptions:{module:ts.ModuleKind.CommonJS}}).outputText;
const scope = {exports:{},URL};
vm.runInNewContext(compiled,scope);
const {reportHost,reportPath,parseReportID,probabilityVisible,fingerprintState,presentedTotal}=scope.exports;
test("hosts exclude prefixes, paths, queries and credentials",()=>{
 assert.equal(reportHost("https://gateway.example/v1"),"gateway.example");
 assert.equal(reportHost("https://name:secret@gateway.example:8443/sub/v1?q=1"),"gateway.example:8443");
 assert.equal(reportHost("http://[::1]:8770/v1"),"[::1]:8770");
 assert.equal(reportHost("invalid"),"未知站点");
});
test("share lookup accepts exact IDs and copied links",()=>{
 const id="a1".repeat(16);
 assert.equal(parseReportID(id.toUpperCase()),id);
 assert.equal(parseReportID("http://localhost:8770"+reportPath(id)),id);
 for(const text of ["", "1", "script:alert(1)",id+"x"])assert.equal(parseReportID(text),"");
});
test("hide displayed 0.0 percent without changing nonzero probabilities",()=>{
 for(const value of [0,0.00001,0.00049,-1,NaN,Infinity])assert.equal(probabilityVisible(value),false);
 for(const value of [0.00051,0.001,0.99999,1])assert.equal(probabilityVisible(value),true);
});

test("fingerprint state separates confirmed swaps from suspicion",()=>{
  assert.equal(fingerprintState("openai/gpt-6.1-sol","gpt","gpt-6.1-sol"), "unconfirmed");
  assert.equal(fingerprintState("openai/gpt-6.1-sol","gpt","gpt-6-sol"), "suspicious");
  assert.equal(fingerprintState("anthropic/claude-fable-5","claude","claude-fable-5"), "match");
  assert.equal(fingerprintState("deepseek-ai/DeepSeek-V4.1-Flash-1017","deepseek","DeepSeek-V4.1-Flash-1017",{prob:1}), "match");
  assert.equal(fingerprintState("deepseek-v4.1-flash-1017","deepseek","deepseek-flash"), "match");
  assert.equal(fingerprintState("deepseek-v4.1-flash-0910","deepseek","deepseek-flash"), "suspicious");
  assert.equal(fingerprintState("deepseek-flash","deepseek","deepseek-v4.1-flash-0910"), "suspicious");
  assert.equal(fingerprintState("deepseek-flash","deepseek","deepseek-v4.1-flash-1017"), "match");
  assert.equal(fingerprintState("deepseek-v4.1-flash","deepseek","deepseek-v4.1-flash-0910"), "match");
  assert.equal(fingerprintState("deepseek-v4-flash","deepseek","deepseek-flash"), "suspicious");
  assert.equal(fingerprintState("deepseek-flash","deepseek","deepseek-v4-pro"), "suspicious");
  assert.equal(fingerprintState("claude-opus-4-6","gpt","gpt-5.4"), "suspicious");
  assert.equal(fingerprintState("claude-opus-4-6","gpt","gpt-5.4",{prob:1}), "fake");
  assert.equal(fingerprintState("claude-opus-4-6","claude","claude-haiku-4-5",{prob:1}), "fake");
  assert.equal(fingerprintState("claude-opus-4-6","claude","claude-haiku-4-5",{prob:0.99}), "suspicious");
  // Behavioral attribution is a likeness hint, never a verdict.
  assert.equal(fingerprintState("gemini-4-carbon","gpt","gpt-5.4",{behavioral:true,prob:1}), "match");
  assert.equal(fingerprintState("claude-opus-4-6","claude","claude-opus-4-5"), "suspicious");
  assert.equal(fingerprintState("claude-fable-5-2","claude","claude-opus-5-5"), "suspicious");
  assert.equal(fingerprintState("gpt-6-astra","gpt","gpt-5.6-luna"), "suspicious");
  assert.equal(fingerprintState("gemini-3.1-pro","unknown",""), "match");
  assert.equal(fingerprintState("gpt-5.4","openai","gpt-5.4"), "match");
  const parts = [
    {key:"fingerprint", contribution:32, coefficient:32},
    {key:"iq", contribution:27},
  ];
  const fake = presentedTotal(85, parts, "fake");
  assert.equal(fake.score, 53);
  assert.equal(fake.parts[0].contribution, 0);
  assert.equal(fake.parts[1].contribution, 27);
  // Unconfirmed: the section keeps its share and the score is untouched.
  const suspicious = presentedTotal(85, parts, "suspicious");
  assert.equal(suspicious.score, 85);
  assert.equal(suspicious.parts[0].contribution, 32);
  const match = presentedTotal(85, parts, "match");
  assert.equal(match.score, 85);
});


test("V14 publishes stored final scores including zero and incomplete evidence only when normally finished",()=>{
 const {HUB_SCORING_VERSION_V14,visibleHubV14Score,isVerifiedHubScoringVersion,hasSavedPartialHubScore}=scope.exports;
 assert.ok(isVerifiedHubScoringVersion(HUB_SCORING_VERSION_V14));
 for(const score of [0,38,100]) {
   assert.ok(visibleHubV14Score(HUB_SCORING_VERSION_V14,score,true));
   assert.equal(visibleHubV14Score(HUB_SCORING_VERSION_V14,score,false),false);
 }
 assert.equal(visibleHubV14Score(HUB_SCORING_VERSION_V14,null,true),false);
 assert.equal(hasSavedPartialHubScore(HUB_SCORING_VERSION_V14,38,false),false);
 assert.equal(hasSavedPartialHubScore('2026-12-09-v13-hub',38,false),true);
});
test("V14 check labels distinguish failed delivery, valid negative, local aggregation, and reference",()=>{
 const {hubV14CheckState}=scope.exports;
 const label=(x,section='strictness')=>hubV14CheckState({name:'fixture',pass:false,...x},section).label;
 for(const status of [0,401,403,404,408,409,425,429,500,503]) assert.equal(label({status}),'验证失败');
 assert.equal(label({status:200,skipped:true}),'验证失败');
 assert.equal(label({status:400,pass:true}),'通过');
 assert.equal(label({status:200}),'未通过');
 assert.equal(label({status:0,name:'system_fingerprint'},'deepseek_official'),'未通过');
 assert.equal(label({status:0,name:'system_fingerprint',pass:true},'deepseek_official'),'通过');
 assert.equal(label({status:0,name:'system_fingerprint',skipped:true},'deepseek_official'),'验证失败');
 assert.equal(label({status:0,not_applicable:true,skipped:true}),'不适用');
 assert.equal(label({status:200,not_observable:true,skipped:true}),'仅供参考');
 assert.equal(label({status:429,not_observable:true,skipped:true}),'验证失败');
 assert.equal(label({status:0,soft:true,skipped:true}),'仅供参考');
});
test("V14 displays actual known requests and missing usage rather than asking for confirmation",()=>{
 const tr=(s,vars={})=>s.replace(/\{(\w+)\}/g,(_,k)=>vars[k]);
 const {hubV14UsageText}=scope.exports;
 assert.equal(hubV14UsageText({total_tokens:399131,requests:85,known_requests:81},tr),'已报告 399131 Token · 85 次请求 · 另有 4 次请求未提供完整用量');
 assert.equal(hubV14UsageText({requests:4,known_requests:0},tr),'未提供完整用量 · 4 次请求');
 assert.equal(hubV14UsageText({requests:1,known_requests:1,total_tokens:25},tr),'已报告 25 Token · 1 次请求');
 assert.equal(hubV14UsageText(undefined,tr),'本次未记录用量');
});

test("V14 channel aggregate does not treat execution rejection as a model capability verdict",()=>{
 const {deepseekChannelChips,kimiChannelChips,reportVerdict,HUB_SCORING_VERSION_V14,HUB_SCORING_VERSION_V13}=scope.exports;
 const v={scoring_version:HUB_SCORING_VERSION_V14,total:{score:50,parts:[{key:"deepseek_official",applicable:true,known:false,coefficient:100,contribution:50}]},
  deepseek_official:{status:"unofficial",reason:"old aggregate",checks:[{name:"logprobs",status:403,pass:false},{name:"usage_cache_fields",status:200,pass:false}]},
  kimi_kvv:{status:"failed",vendor_mode:"opensource_3p",checks:[{name:"param_bounds",status:401,pass:false},{name:"response_format",status:200,pass:false}]}};
 const ds=deepseekChannelChips(v),kimi=kimiChannelChips(v);
 assert.equal(ds.find(c=>c.key==="origin").value,"含验证失败");
 assert.equal(ds.find(c=>c.key==="logprobs").value,"验证失败");
 assert.equal(ds.find(c=>c.key==="cache_fields").value,"缺失");
 assert.equal(kimi.find(c=>c.key==="kvv").value,"含验证失败");
 assert.equal(kimi.find(c=>c.key==="bounds").value,"验证失败");
 assert.equal(kimi.find(c=>c.key==="schema").value,"异常");
 assert(!kimi.some(c=>c.key==="mode"));
 const findings=JSON.stringify(reportVerdict(v,"match").findings);
 assert(findings.includes("含验证失败"));
 assert(!findings.includes("判定为非官方渠道"));
 assert(!findings.includes("接口或模型偏离官方规范"));
 assert.equal(deepseekChannelChips({...v,scoring_version:HUB_SCORING_VERSION_V13}).find(c=>c.key==="origin").value,"非官方");
});
