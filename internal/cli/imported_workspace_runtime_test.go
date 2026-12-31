package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/config"
)

// TestImportedWorkspaceRuntime exercises the real Buf descriptor and TS
// generators and generated hooks against the checkout's runtime. The workspace
// guard remains in force, so the positive case tests the lower-level emitter;
// separate tests exercise the hooks pipeline's rejection.
// Run npm ci in web-runtime before running this integration test; its pinned
// protoc-gen-es and Vitest make the fixture independent of another checkout.
func TestImportedWorkspaceRuntime(t *testing.T) {
	if testing.Short() || os.Getenv("FORGE_TEST_IMPORTED_WORKSPACE_RUNTIME") != "1" {
		t.Skip("opt in with FORGE_TEST_IMPORTED_WORKSPACE_RUNTIME=1 after provisioning web-runtime dependencies and buf")
	}
	_, file, _, _ := runtime.Caller(0)
	runtimeDir := filepath.Join(filepath.Dir(file), "../../web-runtime")
	plugin := filepath.Join(runtimeDir, "node_modules/.bin/protoc-gen-es")
	vitest := filepath.Join(runtimeDir, "node_modules/.bin/vitest")
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("protoc-gen-es missing: run npm ci in web-runtime: %v", err)
	}
	if _, err := os.Stat(vitest); err != nil {
		t.Fatalf("vitest missing: run npm ci in web-runtime: %v", err)
	}
	if _, err := exec.LookPath("buf"); err != nil {
		t.Fatalf("buf is required for this test: %v", err)
	}
	resetCleanupRunState(t)
	dir := t.TempDir()
	proto := `syntax = "proto3";
package PACKAGE;
message GetThingRequest { string id = 1; }
message GetThingResponse { string name = 1; }
service FooService { rpc GetThing(GetThingRequest) returns (GetThingResponse); }
`
	for _, x := range []struct{ module, pkg string }{{"own", "app"}, {"other", "other"}} {
		mod := filepath.Join(dir, x.module)
		writeHookFixture(t, filepath.Join(mod, "buf.yaml"), "version: v2\n")
		writeHookFixture(t, filepath.Join(mod, x.pkg, "v1/foo.proto"), strings.ReplaceAll(proto, "PACKAGE", x.pkg+".v1"))
		out := filepath.Join(dir, "frontends/web/src/gen", x.module)
		if err := os.MkdirAll(out, 0755); err != nil {
			t.Fatal(err)
		}
		tmpl := filepath.Join(dir, "buf."+x.module+".yaml")
		writeHookFixture(t, tmpl, "version: v2\nplugins:\n  - local: "+plugin+"\n    out: "+out+"\n    opt: target=ts\n")
		cmd := exec.Command("buf", "generate", "--template", tmpl)
		cmd.Dir = mod
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("buf generate: %v\n%s", err, b)
		}
	}
	own, err := extractImportedServices(dir, "own")
	if err != nil {
		t.Fatal(err)
	}
	imported, err := extractImportedServices(dir, "other")
	if err != nil {
		t.Fatal(err)
	}
	fe := config.FrontendConfig{Name: "web", Type: "vite-spa"}.WithDir("frontends/web")
	cfg := (&config.ProjectConfig{Name: "myapp", Frontends: []config.FrontendConfig{fe}}).WithFrontendWorkspaces(true)
	// Real workspace project hooks, with the project API module mapped to the
	// generated own descriptor in the Vitest config below.
	if err := generateFrontendHooks(&cfg, own, dir, nil); err != nil {
		t.Fatal(err)
	}
	tmpl, err := parseHooksTemplate()
	if err != nil {
		t.Fatal(err)
	}
	imp := config.ImportedHooks{ProtoRoot: "other", GenDir: "other", Services: []string{"other.v1.FooService"}}
	local := "frontends/web/src/hooks/other"
	starter := filepath.Join(dir, local, "foo-service-hooks.test.tsx")
	writeHookFixture(t, starter, "// app-owned starter; never replace\n")
	seam := filepath.Join(dir, "frontends/web/src/lib/connect.ts")
	writeHookFixture(t, seam, runtimeFixtureConnect)
	testSeam := filepath.Join(dir, "frontends/web/src/lib/test-utils.tsx")
	writeHookFixture(t, testSeam, "// app-owned test seam\n")
	barrel := filepath.Join(dir, "packages/hooks/src/generated/index.ts")
	barrelBefore, err := os.ReadFile(barrel)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := writeImportedHookFiles(tmpl, fe, imp, imported, dir, local, nil); err != nil {
			t.Fatal(err)
		}
		for p, want := range map[string]string{starter: "// app-owned starter; never replace\n", seam: runtimeFixtureConnect, testSeam: "// app-owned test seam\n", barrel: string(barrelBefore)} {
			got, err := os.ReadFile(p)
			if err != nil || string(got) != want {
				t.Fatalf("owned file changed %s: %v", p, err)
			}
		}
	}
	// Shared transport is explicitly wired to the adopted frontend's project
	// transport, as a workspace frontend would do at startup.
	writeHookFixture(t, filepath.Join(dir, "packages/hooks/src/transport.ts"), `export { projectClient as connectClient } from "../../../frontends/web/src/lib/connect";`)
	writeHookFixture(t, filepath.Join(dir, "fixture.test.tsx"), runtimeFixtureTest)
	configText := `import { defineConfig } from "vitest/config";
export default defineConfig({resolve:{alias:{
 "@reliantlabs/forge-web-runtime/service-hooks": RUNTIME+"/src/service-hooks.ts",
 "@reliantlabs/forge-web-runtime/transport-scope": RUNTIME+"/src/transport-scope.tsx",
 "@myapp/api": ROOT+"/frontends/web/src/gen/own",
 "@": ROOT+"/frontends/web/src"
}},test:{environment:"jsdom"}});`
	configText = strings.ReplaceAll(configText, "RUNTIME", "`"+filepath.ToSlash(runtimeDir)+"`")
	configText = strings.ReplaceAll(configText, "ROOT", "`"+filepath.ToSlash(dir)+"`")
	writeHookFixture(t, filepath.Join(dir, "vitest.config.ts"), configText)
	if err := os.Symlink(filepath.Join(runtimeDir, "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(vitest, "run", "fixture.test.tsx")
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("vitest: %v\n%s", err, b)
	}
}

const runtimeFixtureConnect = `import { createClient } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
export const calls: string[] = [];
function transport(expected: string, name: string) {
 return {
  async unary(method: any, signal: any, timeout: any, header: any, message: any) {
   const fqn = method.parent.typeName; calls.push(fqn);
   if (fqn !== expected) throw new Error("wrong transport: " + fqn);
   return {stream:false, service:method.parent, method, header:new Headers(), trailer:new Headers(), message:create(method.output,{name})};
  },
  async stream() { throw new Error("unexpected stream"); }
 } as any;
}
const project = transport("app.v1.FooService", "project");
const imported = transport("other.v1.FooService", "imported");
export function projectClient(service: any): any { return connectClient(service); }
export function connectClient(service: any): any {
 if (service.typeName === "app.v1.FooService") return createClient(service, project);
 if (service.typeName === "other.v1.FooService") return createClient(service, imported);
 throw new Error("unknown service: " + service.typeName);
}
`

const runtimeFixtureTest = `import React, { act } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { expect, it } from "vitest";
import { createTransportScope } from "@reliantlabs/forge-web-runtime/transport-scope";
import { create } from "@bufbuild/protobuf";
import { useGetThing as useOwn, fooServiceQueries as ownQueries } from "./packages/hooks/src/generated/foo-service-hooks_gen";
import { useGetThing as useOther, fooServiceQueries as otherQueries } from "./frontends/web/src/hooks/other/foo-service-hooks_gen";
import { calls } from "./frontends/web/src/lib/connect";
it("routes generated hooks to separate origins and caches; scope overrides fallback", async () => {
 const client = new QueryClient({defaultOptions:{queries:{retry:false, staleTime:Infinity}}});
 let own: any, other: any;
 function App() { own=useOwn({id:"same"}); other=useOther({id:"same"}); return null; }
 const root=createRoot(document.createElement("div"));
 await act(async()=>{root.render(<QueryClientProvider client={client}><App/></QueryClientProvider>);});
 for(let i=0;i<100 && (!own?.data || !other?.data);i++) await act(async()=>{await new Promise(r=>setTimeout(r,10));});
 expect(own.data?.name).toBe("project"); expect(other.data?.name).toBe("imported");
 expect(calls.sort()).toEqual(["app.v1.FooService","other.v1.FooService"]);
 const a=ownQueries.getThing({id:"same"}), b=otherQueries.getThing({id:"same"});
 expect(a.queryKey[0]).toBe("fooService"); expect(b.queryKey[0]).toBe("other.v1.FooService");
 expect(client.getQueryData(a.queryKey)).toEqual(own.data); expect(client.getQueryData(b.queryKey)).toEqual(other.data);
 await client.fetchQuery(a); await client.fetchQuery(b); expect(calls).toHaveLength(2);
 const scopedCalls:string[]=[];
 const scope=createTransportScope({id:"override",transport:{async unary(method:any) {scopedCalls.push(method.parent.typeName); return {stream:false,service:method.parent,method,header:new Headers(),trailer:new Headers(),message:create(method.output,{name:"scoped"})};},async stream(){throw Error("unexpected");}} as any});
 expect((await scope.queryClient.fetchQuery(b)).name).toBe("scoped");
 expect(scopedCalls).toEqual(["other.v1.FooService"]); expect(calls).toHaveLength(2);
 await act(async()=>root.unmount()); client.clear(); scope.queryClient.clear();
});`
