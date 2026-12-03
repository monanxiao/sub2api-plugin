"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const http = require("node:http");
const { spawn } = require("node:child_process");
const { startHTTPProxy } = require("../login-worker/test/support/proxy-fixture.cjs");
const { totp } = require("../login-worker/lib/totp.cjs");
const root = path.resolve(__dirname, "..");
const browsers = path.join(root, ".tools/browsers");
const dir = fs.mkdtempSync(path.join(root, ".merged-e2e-"));
const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
const direct = process.argv.includes("--direct");
const proxyID = direct ? null : 5;
const { version } = require("../manifest.source.json");
const iqAccounts = [
  { id: 42, name: "rate-limited management fixture", platform: "openai", type: "oauth", status: "active",
    schedulable: true, rate_limit_reset_at: "2099-01-01T00:00:00Z" },
  { id: 43, name: "model-unconfirmed management fixture", platform: "openai", type: "oauth", status: "active", schedulable: true },
];
let origin, proxy, account, creates = 0, applies = 0, exchanges = 0, proxyAPIRequests = 0;
const steps = [];
const server = http.createServer(async (req, res) => {
  try {
    const u = new URL(req.url, origin || "http://fixture");
    const ok = data => { res.setHeader("Content-Type", "application/json"); res.end(JSON.stringify({code:0, data})); };
    const form = (action, html) => { res.setHeader("Content-Type", "text/html"); res.end(`<form action="${action}">${html}<button type="submit">Continue</button></form>`); };
    if (!u.pathname.startsWith("/api/")) {
      switch (u.pathname) {
        case "/oauth/authorize": return form("/password", "<input type=email name=email>");
        case "/password": assert.equal(u.searchParams.get("email"), "new@example.test"); steps.push("email"); return form("/totp", "<input type=password name=password>");
        case "/totp": assert.equal(u.searchParams.get("password"), "fixture-password"); steps.push("password"); return form("/consent", "<input name=code autocomplete=one-time-code>");
        case "/consent": assert.equal(u.searchParams.get("code"), totp(seed)); steps.push("totp"); return form("/callback", "<p>Allow access</p>");
        case "/callback": steps.push("consent"); return res.writeHead(302, {Location:"http://localhost:1455/auth/callback?code=fixture-code&state=fixture-state"}).end();
        default: return res.writeHead(404).end();
      }
    }
    assert.equal(req.headers["x-api-key"], "fixture-key");
    let raw = ""; for await (const b of req) raw += b;
    const body = raw ? JSON.parse(raw) : null;
    const proxyDTO = () => ({id:5, protocol:"http", host:"127.0.0.1", port:proxy.port, status:"active", username:"fixture-proxy-user", password:"fixture-proxy-password"});
    if (req.method === "GET" && u.pathname === "/api/v1/admin/accounts") {
      const items = [...(account ? [account] : []), ...iqAccounts];
      return ok({page:1, pages:1, total:items.length, items});
    }
    if (u.pathname.startsWith("/api/v1/admin/proxies")) {
      proxyAPIRequests++;
      assert.ok(!direct, "direct login called a proxy management endpoint");
      if (req.method === "GET" && u.pathname === "/api/v1/admin/proxies/all") return ok([proxyDTO()]);
      if (req.method === "GET" && u.pathname === "/api/v1/admin/proxies/5") return ok(proxyDTO());
    }
    if (req.method === "GET" && u.pathname === "/api/v1/admin/accounts/7") return ok(account);
    if (u.pathname.endsWith("/generate-auth-url")) {
      if (direct) assert.equal(Object.hasOwn(body, "proxy_id"), false);
      else assert.equal(body.proxy_id, proxyID);
      const url = new URL(origin + "/oauth/authorize");
      Object.entries({client_id:"fixture-client",state:"fixture-state",redirect_uri:"http://localhost:1455/auth/callback",code_challenge:"fixture-challenge",code_challenge_method:"S256",response_type:"code"}).forEach(([k,v])=>url.searchParams.set(k,v));
      return ok({auth_url:url.href, session_id:"fixture-session"});
    }
    if (u.pathname.endsWith("/exchange-code")) {
      assert.equal(body.session_id, "fixture-session"); assert.equal(body.code,"fixture-code"); assert.equal(body.state,"fixture-state");
      assert.equal(Object.hasOwn(body, "proxy_id"), false, "OAuth exchange must reuse the session's network settings");
      exchanges++;
      return ok({email:"new@example.test", access_token:"fixture-at", refresh_token:"fixture-rt", expires_at:2000000000,plan_type:"plus",subscription_expires_at:"2027-02-01T00:00:00Z"});
    }
    if (req.method === "POST" && u.pathname === "/api/v1/admin/accounts") {
      assert.equal(steps.length,4,"new account must be authorized before creation");
      assert.equal(body.proxy_id, proxyID);
      assert.equal(body.credentials.refresh_token,"fixture-rt");
      creates++;
      account={id:7,name:body.name,platform:"openai",type:"oauth",status:"active",schedulable:true,credentials:body.credentials,proxy_id:proxyID};
      return ok(account);
    }
    if (req.method === "POST" && u.pathname === "/api/v1/admin/accounts/7/apply-oauth-credentials") {
      assert.equal(body.credentials.refresh_token,"fixture-rt"); applies++;
      account={...account,status:"active",error_message:"",temp_unschedulable_reason:"",credentials_status:{has_refresh_token:true},credentials:{...account.credentials,...body.credentials}};
      return ok(account);
    }
    return res.writeHead(404).end();
  } catch (error) { res.writeHead(500).end("fixture assertion failed"); console.error(error); }
});
function run(driver, binary, config, status, env, extraArgs = []) {
  return new Promise((resolve,reject)=>{
    const child = spawn(driver,["-binary",binary,"-config",config,"-status",status,...extraArgs],{env});
    let output="";
    const timer=setTimeout(()=>{child.kill();reject(Error("merged SDK fixture exceeded deadline"));},65000);
    child.stdout.on("data",b=>output+=b); child.stderr.on("data",b=>output+=b);
    child.on("error",err=>{clearTimeout(timer);reject(err);});
    child.on("exit",code=>{clearTimeout(timer);code===0?resolve(output):reject(Error(output));});
  });
}
(async()=>{
  await new Promise(resolve=>server.listen(0,"127.0.0.1",resolve));
  origin=`http://127.0.0.1:${server.address().port}`;
  proxy=await startHTTPProxy({targetOrigin:origin,username:"fixture-proxy-user",password:"fixture-proxy-password"});
  const binary=process.env.MERGED_E2E_BINARY || path.join(root,"runtimes/windows-amd64/iqguard.exe");
  const driver=process.env.MERGED_E2E_DRIVER || path.join(root,"runtimes/windows-amd64/e2e-host.exe");
  const config=path.join(dir,"config.json");
  const loginAccount = { email: "new@example.test", password: "fixture-password", totp_secret: seed };
  if (!direct) {
    loginAccount.proxy = {
      protocol: "http", host: "127.0.0.1", port: proxy.port,
      username: "fixture-proxy-user", password: "fixture-proxy-password",
    };
  }
  fs.writeFileSync(config, JSON.stringify({
    connection: { admin_base_url: origin, admin_api_key: "fixture-key", runner_hostname: "legacy-different-host" },
    enabled: false,
    disable_on_failure: false,
    auto_login: { enabled: true, managed_runtime: true, interval_seconds: 15, login_accounts: [loginAccount] },
  }));
  try {
    account={id:7,name:"existing platform account",platform:"openai",type:"oauth",status:"error",schedulable:true,error_message:"401 invalid_grant",credentials:{email:"new@example.test",access_token:"fixture-private-platform-token",plan_type:"plus"},proxy_id:proxyID};
    const directoryConfig=path.join(dir,"directory.json");
    const directoryStatus=path.join(dir,"directory-status.json");
    fs.writeFileSync(directoryConfig,JSON.stringify({connection:{admin_base_url:origin,admin_api_key:"fixture-key",runner_hostname:"legacy-different-host"},enabled:false,disable_on_failure:false,auto_login:{enabled:false,login_accounts:[]}}));
    const directoryOutput=await run(driver,binary,directoryConfig,directoryStatus,{...process.env},["-directory-only"]);
    assert.match(directoryOutput,/PLATFORM DIRECTORY SDK PASS/);
    const directoryRaw=fs.readFileSync(directoryStatus,"utf8");
    assert.ok(!directoryRaw.includes("fixture-private-platform-token"));
    const directorySnapshot=JSON.parse(directoryRaw).auto_login;
    assert.equal(directorySnapshot.platform_total,3);
    assert.equal(directorySnapshot.platform_accounts[0].id,7);
    assert.equal(directorySnapshot.platform_accounts[0].auth_status,"auth_error");
    assert.equal(directorySnapshot.platform_accounts[0].login_available,false);
    assert.equal(directorySnapshot.platform_accounts[0].login_issue,"credentials_missing");
    assert.equal(creates+applies+exchanges,0,"directory read must never authorize or create accounts");
    account=undefined;
    for(const scenario of ["import","recover"]){
      if(scenario==="recover") account={...account,status:"error",error_message:"401 invalid_grant",credentials_status:{has_refresh_token:false}};
      const statusPath=path.join(dir,scenario+".json");
      const env={...process.env,AUTHRECOVERY_TEST_NODE:process.execPath,AUTHRECOVERY_TEST_AUTH_ORIGIN:origin,AUTHRECOVERY_TEST_DATA:path.join(dir,scenario+"-runtime"),PLAYWRIGHT_BROWSERS_PATH:browsers};
      const output=await run(driver,binary,config,statusPath,env);
      assert.match(output,/MERGED SDK PASS/);
      assert.ok(output.split(/\r?\n/u).includes(`RUNTIME VERSION PASS: ${version}`), "runtime version differs from the release manifest");
      for(const secret of [seed,"fixture-password","fixture-at","fixture-rt","fixture-proxy-password"]) assert.ok(!output.includes(secret),"secret present in driver output");
      const snapshot=JSON.parse(fs.readFileSync(statusPath,"utf8"));
      assert.equal(snapshot.enabled,false); assert.equal(snapshot.auto_login.enabled,true);
      assert.equal(snapshot.last_job_status,"done"); assert.equal(snapshot.auto_login.checked,3);
      assert.equal(snapshot.auto_login.accounts[0].plan_type,"plus");
      assert.equal(snapshot.auto_login.accounts[0].subscription_expires_at,"2027-02-01T00:00:00.000Z");
      assert.notEqual(snapshot.auto_login.accounts[0].subscription_expires_at,snapshot.auto_login.accounts[0].token_expires_at);
      if(scenario==="recover") assert.ok(snapshot.auto_login.history.some(row=>row.account_id===7&&row.result==="recovered"));
      assert.equal(account.status,"active");
      assert.equal(account.proxy_id, proxyID);
    }
    assert.equal(creates,1); assert.equal(applies,1); assert.equal(exchanges,2);
    assert.deepEqual(steps,["email","password","totp","consent","email","password","totp","consent"]);
    if (direct) {
      assert.equal(proxyAPIRequests, 0, "direct login must not call any proxy management endpoints");
      assert.deepEqual(proxy.hits, [], "direct login must not send browser requests to the proxy");
    } else {
      for (const pathname of ["/oauth/authorize", "/password", "/totp", "/consent", "/callback"]) {
        assert.ok(proxy.hits.filter((row) => row.authenticated && new URL(row.url, "http://fixture").pathname === pathname).length >= 2,
          "proxy bypass at " + pathname);
      }
    }
    console.log(`MERGED E2E PASS: v${version}, platform directory with login disabled, SDK/IQ task, and Chromium/TOTP OAuth ${direct ? "direct" : "proxied"} creation and recovery`);
  } finally { await proxy.close(); server.close(); fs.rmSync(dir,{recursive:true,force:true}); }
})().catch(error=>{console.error(error);server.close();process.exitCode=1;});
