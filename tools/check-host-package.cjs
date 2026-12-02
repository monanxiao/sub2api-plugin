"use strict";
// Exercise the unmodified host installer in an isolated dependency fixture.
// Only RuntimeKey is parameterized so Windows can check both Linux entries.
const fs = require("node:fs");
const path = require("node:path");
const { execFileSync } = require("node:child_process");
const root = path.resolve(__dirname, "..");
const { version } = JSON.parse(fs.readFileSync(path.join(root, "manifest.source.json"), "utf8"));
const artifact = path.resolve(process.argv[2] || path.join(root, "releases", `iq-guard-${version}.s2plugin`));
const hostSource = process.argv[3] || process.env.SUB2API_SOURCE;
const reference = hostSource
  ? path.resolve(hostSource, "backend/internal/service")
  : path.join(__dirname, "host-fixture");
if (!fs.existsSync(artifact)) throw Error(`Plugin package not found: ${artifact}`);
function readHostSource(name) {
  return fs.readFileSync(path.join(reference, hostSource ? name : `${name}.txt`), "utf8");
}
const goFile = process.platform === "win32" ? "go.exe" : "go";
const bundledGo = path.join(root, ".tools/go/bin", goFile);
const go = process.env.GO || (fs.existsSync(bundledGo) ? bundledGo : goFile);
const dir = fs.mkdtempSync(path.join(root, ".host-package-check-"));
function write(name, data) { const target = path.join(dir, name); fs.mkdirSync(path.dirname(target), {recursive:true}); fs.writeFileSync(target,data); }
try {
  const trust = fs.readFileSync(path.join(root, "publisher-config.yaml"),"utf8");
  const publisher = trust.match(/^\s+(iqguard-[a-f0-9]+):\s*"([A-Za-z0-9+/=]+)"\s*$/m);
  if(!publisher) throw Error("publisher public configuration missing");
  let mod = fs.readFileSync(path.join(root,"go.mod"),"utf8").replace(/^module iqguard/m,"module github.com/Wei-Shaw/sub2api").replace(/^go [\d.]+/m,"go 1.27.4").replace(/^\s*github\.com\/Wei-Shaw\/sub2api v0\.0\.0\s*$/m,"").replace(/^replace github\.com\/Wei-Shaw\/sub2api => .*$/m,"");
  const localCache = path.join(root, ".tools/go-mod-cache/golang.org/x/mod@v0.41.0");
  const localMod = process.env.X_MOD_DIR || (fs.existsSync(path.join(localCache, "go.mod")) ? localCache : undefined);
  mod += "\nrequire golang.org/x/mod v0.41.0\n";
  if (localMod) mod += `replace golang.org/x/mod => ${JSON.stringify(path.resolve(localMod).replaceAll("\\", "/"))}\n`;
  write("go.mod", mod);
  write("go.sum", fs.readFileSync(path.join(root, "go.sum")));
  for (const file of ["runtime.go", "plugin.pb.go", "plugin_grpc.pb.go"]) {
    write(`pkg/pluginapi/v1/${file}`, fs.readFileSync(path.join(root, "third_party/sub2api/pkg/pluginapi/v1", file)));
  }
  for (const file of ["plugin_package.go", "plugin_compatibility.go"]) {
    write(`internal/service/${file}`, readHostSource(file));
  }
  let manifest = readHostSource("plugin_manifest.go").replaceAll("\r\n", "\n");
  const runtimeKey = 'func (m PluginManifest) RuntimeKey() string {\n\treturn runtime.GOOS + "-" + runtime.GOARCH\n}';
  if (!manifest.includes(runtimeKey) || !manifest.includes('"runtime"')) {
    throw Error("Host RuntimeKey implementation does not match the installer fixture");
  }
  if (!/^\s*"os"\s*$/m.test(manifest)) manifest = manifest.replace('"runtime"', '"runtime"\n\t"os"');
  manifest = manifest.replace(runtimeKey, `func (m PluginManifest) RuntimeKey() string {
  if target := os.Getenv("HOST_CHECK_RUNTIME"); target != "" {
    return target
  }
  return runtime.GOOS + "-" + runtime.GOARCH
}`);
  write("internal/service/plugin_manifest.go", manifest);
  write("internal/service/fixture_constants.go",'package service\nconst PlatformOpenAI="openai"\nconst AccountTypeOAuth="oauth"\n');
  write("internal/config/config.go",`package config
type Config struct { Plugins PluginConfig }
type PluginConfig struct { DataDir string; MaxUploadBytes int64; MaxUncompressedBytes int64; AllowUnsigned bool; TrustedPublishers map[string]string }
`);
  write("internal/service/release_test.go",`package service
import("context";"encoding/json";"io";"mime/multipart";"net/http";"net/http/httptest";"os";"path/filepath";"testing";"time";"github.com/Wei-Shaw/sub2api/internal/config")
func TestInstallMergedRelease(t *testing.T) {
 for _, arch := range []string{"linux-amd64","linux-arm64"} { t.Run(arch,func(t *testing.T) {
  t.Setenv("HOST_CHECK_RUNTIME",arch)
  cfg:= &config.Config{Plugins:config.PluginConfig{DataDir:t.TempDir(),MaxUploadBytes:128*1024*1024,MaxUncompressedBytes:256*1024*1024,TrustedPublishers:map[string]string{os.Getenv("HOST_CHECK_KEY_ID"):os.Getenv("HOST_CHECK_PUBLIC_KEY")}}}
  f,err:=os.Open(os.Getenv("HOST_CHECK_ARTIFACT"));if err!=nil{t.Fatal(err)};defer f.Close()
  result,err:=NewPluginPackageInstaller(cfg,PluginHostInfo{Version:"v0.2.26"}).Install(context.Background(),f,nil)
  if err!=nil{t.Fatal(err)}
  if result.PluginKey!="local.iq-guard"||result.Version!=${JSON.stringify(version)}||result.SignatureStatus!=PluginSignatureTrusted||!result.Compatibility.Compatible {t.Fatalf("unexpected installation: id=%s version=%s signature=%s compatibility=%+v",result.PluginKey,result.Version,result.SignatureStatus,result.Compatibility)}
  if len(result.Manifest.Capabilities)!=1||result.Manifest.Capabilities[0].ID!=PluginCapabilityOpenAIOAuthOutbound {t.Fatal("unexpected extra capability")}
  for _, file:=range []string{"assets/worker.tar.gz","assets/runtime-amd64.json","assets/runtime-arm64.json",result.Manifest.UI.Entrypoint,result.Manifest.Runtimes[arch].Path} { if _,err:=os.Stat(filepath.Join(result.InstallPath,filepath.FromSlash(file)));err!=nil{t.Fatal(err)} }
  t.Logf("installed %s with trusted signature, declared hashes, upload limits and runtime entry",arch)
 }) }
}
func TestUploadMergedRelease(t *testing.T) {
 t.Setenv("HOST_CHECK_RUNTIME","linux-amd64")
 cfg:= &config.Config{Plugins:config.PluginConfig{DataDir:t.TempDir(),MaxUploadBytes:128*1024*1024,MaxUncompressedBytes:256*1024*1024,TrustedPublishers:map[string]string{os.Getenv("HOST_CHECK_KEY_ID"):os.Getenv("HOST_CHECK_PUBLIC_KEY")}}}
 installer:=NewPluginPackageInstaller(cfg,PluginHostInfo{Version:"v0.2.26"})
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  r.Body=http.MaxBytesReader(w,r.Body,cfg.Plugins.MaxUploadBytes+(1<<20))
  file,header,err:=r.FormFile("plugin");if err!=nil{http.Error(w,err.Error(),400);return};defer file.Close()
  if r.MultipartForm!=nil{defer r.MultipartForm.RemoveAll()}
  if filepath.Ext(header.Filename)!=".s2plugin"{http.Error(w,"invalid extension",400);return}
  result,err:=installer.Install(r.Context(),file,nil);if err!=nil{http.Error(w,err.Error(),400);return}
  w.Header().Set("Content-Type","application/json");w.WriteHeader(http.StatusCreated)
  _=json.NewEncoder(w).Encode(map[string]any{"code":0,"data":map[string]any{"plugin_key":result.PluginKey,"version":result.Version,"signature_status":result.SignatureStatus}})
 }));defer server.Close()
 reader,writer:=io.Pipe();defer reader.Close()
 form:=multipart.NewWriter(writer)
 sent:=make(chan error,1)
 go func(){
  err:=func()error{
   file,err:=os.Open(os.Getenv("HOST_CHECK_ARTIFACT"));if err!=nil{return err};defer file.Close()
   part,err:=form.CreateFormFile("plugin",filepath.Base(file.Name()));if err!=nil{return err}
   if _,err=io.Copy(part,file);err!=nil{return err};return form.Close()
  }()
  _=writer.CloseWithError(err);sent<-err
 }()
 request,err:=http.NewRequest(http.MethodPost,server.URL+"/api/v1/admin/plugins/upload",reader);if err!=nil{t.Fatal(err)}
 request.Header.Set("Content-Type",form.FormDataContentType())
 started:=time.Now();client:= &http.Client{Timeout:10*time.Second}
 response,err:=client.Do(request);if err!=nil{t.Fatal(err)};defer response.Body.Close()
 raw,err:=io.ReadAll(io.LimitReader(response.Body,65536));if err!=nil{t.Fatal(err)}
 if err:= <-sent;err!=nil{t.Fatal(err)}
 if response.StatusCode!=http.StatusCreated{t.Fatalf("upload failed: status=%d body=%s",response.StatusCode,raw)}
 var result struct{Code int;Data struct{PluginKey string ` + "`json:\"plugin_key\"`" + `;Version string;Signature string ` + "`json:\"signature_status\"`" + `}}
 if err:=json.Unmarshal(raw,&result);err!=nil{t.Fatal(err)}
 if result.Code!=0||result.Data.PluginKey!="local.iq-guard"||result.Data.Version!=${JSON.stringify(version)}||result.Data.Signature!=string(PluginSignatureTrusted){t.Fatalf("unexpected upload response: %s",raw)}
 t.Logf("multipart HTTP upload, signature verification and extraction returned 201 in %s",time.Since(started))
}
`);
  const testEnvironment = {
    ...process.env,
    GOWORK: "off",
    HOST_CHECK_ARTIFACT: artifact,
    HOST_CHECK_KEY_ID: publisher[1],
    HOST_CHECK_PUBLIC_KEY: publisher[2],
  };
  const commandOptions = { cwd: dir, stdio: "inherit", env: testEnvironment };
  if (!localMod) execFileSync(go, ["mod", "download", "golang.org/x/mod"], commandOptions);
  execFileSync(go, ["test", "-mod=readonly", "./internal/service", "-run", "^Test(Install|Upload)MergedRelease$", "-v"], commandOptions);
} finally {
  if (path.dirname(fs.realpathSync(dir)) === root) fs.rmSync(dir, { recursive: true, force: true });
}
