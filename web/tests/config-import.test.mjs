import assert from "node:assert/strict";
import { after, test } from "node:test";
import { createServer } from "vite";

globalThis.location = { pathname: "/" };
const vite = await createServer({ configFile: false, optimizeDeps: { noDiscovery: true }, server: { middlewareMode: true, hmr: false }, appType: "custom" });
after(() => { delete globalThis.location; return vite.close(); });
const { previewImport, configFragment } = await vite.ssrLoadModule("/src/configImport.ts");
const { parseConfig } = await vite.ssrLoadModule("/src/nginxConfig.ts");

const {createCustomConfig} = await vite.ssrLoadModule("/src/customConfigCreate.ts");

test("unwrap a single scope for an include, keeping comments and original line numbers", () => {
  const source = "# header\nstream # inner scope\n{\n  # retain\n  upstream app { server 127.0.0.1:9000; }\n}\n# tail";
  const result = configFragment(source, parseConfig(source), "http");
  assert.equal(result.scope, "stream");
  assert.equal(parseConfig(result.text)[0].line, 5);
  for (const comment of ["# header", "# inner scope", "# retain", "# tail"]) assert.ok(result.text.includes(comment));
});

test("linked import validates all declarations before saving and keeps references ordered independently of source", async t => {
  const input = `http {
    server {listen 19801; server_name bundle.test; location / {proxy_pass http://APP/api/;}}
    upstream app { server 127.0.0.1:19802; }
  }`;
  let previews = 0;
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(url, "/api/config-import/preview");
    previews++;
    const {pools, rules} = JSON.parse(init.body);
    const [pool] = pools;
    assert.equal(pool.name, "app");
    assert.equal(rules[0].root_location.upstream_pool_id, pool.id);
    assert.equal(rules[0].root_location.upstream_path, "/api/");
    return Response.json([`upstream fnproxy_up_${pool.id} {server 127.0.0.1:19802;}`, "server {}"]);
  });
  const result = await previewImport(input, "", {}, "http");
  assert.equal(result.draft.rules.length, 1);
  const withHeader = await previewImport(input.replace("upstream app", "add_header X a; upstream app"), "", {}, "http");
  assert.match(withHeader.sourceForm.entry.file.content, /add_header X a; upstream app/);
  await assert.rejects(previewImport(input.replace("upstream app", "upstream APP {server 127.0.0.1:1;} upstream app"), "", {}, "http"), /名称重复/);
  assert.equal(previews, 1);
});

test("combined sources keep definitions, conditions, include order and untouched sites together", async t => {
  const input = `# first: 中文
map $host $origin {
  include "maps/blue team.inc";
  \\include "literal-key";
  default 127.0.0.1:9000;
}
upstream local { server unix:/run/site.sock; }
server {
  listen 9801;
  server_name app.test;
  include snippets/headers.inc;
  if ($arg_mode = preview) { return 202; }
  location /api/ { proxy_pass http://\${origin}$request_uri; }
  location /files/ { proxy_pass http://unix:/run/files.sock:/data/; }
}
server { listen 9802; location / { return 204; } }
`;
  t.mock.method(globalThis, "fetch", () => assert.fail("preview must not save or apply a custom file"));
  const result = await previewImport(input, "", {custom_configs: [{name: "import.conf", content: "include old.inc;"}]}, "stream");
  assert.deepEqual(result.sourceForm.entry.file, {name: "import-2.conf", content: input});
  const {parameterGroups, editParameters} = await vite.ssrLoadModule("/src/nginxConfig.ts");
  const fields = parameterGroups(result.sourceForm.entry).flatMap(g => g.fields);
  assert.deepEqual(fields.filter(f => f.directive === "include").map(f => f.value), ['"maps/blue team.inc"', "snippets/headers.inc"]);
  assert.ok(fields.some(f => !f.directive && f.value === '\\include "literal-key"'));
  assert.equal(editParameters(input, fields), input);
});

test("unsupported managed syntax becomes an editable source file while managed validation errors still surface", async t => {
  const simple = "server { listen 9210; server_name site.test; location / { proxy_pass http://127.0.0.1:9000; } }";
  t.mock.method(globalThis, "fetch", async () => Response.json({error: "validation failure"}, {status: 400}));
  await assert.rejects(previewImport(simple, "", {}, "http"), /validation failure/);
  for (const input of [
    simple.replace("listen 9210", "listen 127.0.0.1:9210"),
    simple.replace("proxy_pass", "proxy_intercept_errors on; proxy_pass"),
    "server {listen 9210; return 200 ok;}",
  ]) assert.equal((await previewImport(input, "", {}, "http")).sourceForm.entry.file.content, input);
  const state = {custom_configs: [{name: "custom-site.conf", content: simple}]};
  const location = "location /extra { proxy_intercept_errors on; proxy_pass http://127.0.0.1:9000; }";
  const {sourceForm} = await previewImport(location, "custom-site.conf:0", state, "stream");
  assert.equal(sourceForm.baseFile, state.custom_configs[0]);
  assert.ok(sourceForm.entry.file.content.includes(location));
});

test("an exact saved managed rule keeps its original form when it contains advanced directives", async t => {
  const id = "123456abcdef";
  const input = `server { listen 9501; set $fnproxy_rule_id ${id}; if ($arg_ok) {return 200;} }`;
  const form = {kind: "rules", id, value: {id}};
  const calls = [];
  t.mock.method(globalThis, "fetch", async (url) => {
    calls.push(url);
    return url.endsWith("/config-form") ? Response.json(form) : Response.json({content: input});
  });
  assert.deepEqual(await previewImport(input, "", {rules: [form.value]}, "http"), {form});
  assert.equal(calls.length, 2);
});

test("main and mixed context configurations cannot become a custom HTTP or stream include", async () => {
  for (const input of [
    'events {} http {server { include site.inc; }}',
    'http {include http.inc;} stream {include stream.inc;}',
    'stream {server {location / {proxy_pass http://unix:/tmp/x.sock;}}}',
    'http {if ($arg_x) {return 200;}}',
  ]) await assert.rejects(previewImport(input, "", {}, "http"));
});

test("a plain or wrapped HTTP map uses the atomic file import even for an existing setting", async t => {
  t.mock.method(globalThis, "fetch", () => assert.fail("previewing the editor must not update settings"));
  const input = "map $host $route { default new; }";
  const state = {settings: {routing: {maps: [{variable: "$route", default: "old"}]}}};
  for (const text of [input, "http { " + input + " }"]) {
    const {sourceForm} = await previewImport(text, "", state, "http");
    assert.equal(sourceForm.entry.file.content.trim(), input);
    assert.equal(sourceForm.entry.file.name, "import.conf");
    assert.equal(state.settings.routing.maps[0].default, "old");
  }
});

test("HTTP-only managed routing forms do not take ownership of stream routing definitions", async t => {
  t.mock.method(globalThis, "fetch", () => assert.fail("stream maps do not use the HTTP settings API"));
  const input = "map $remote_addr $origin { default 127.0.0.1:9000; }";
  for (const text of [input, "stream { " + input + " }"]) {
    const {sourceForm} = await previewImport(text, "", {}, "stream");
    assert.equal(sourceForm.entry.file.name, "import.stream");
    assert.equal(sourceForm.entry.file.content.trim(), input);
  }
  const {sourceForm} = await previewImport("http { gzip on; gzip_types text/plain; }", "", {}, "stream");
  assert.equal(sourceForm.entry.file.name, "import.conf");
});

test("preserves additional module directives when the pasted wrapper or site identifies the context", async () => {
  const charset = "charset_map windows-1251 utf-8 { C0 D090; }";
  const input = "http { " + charset + " }";
  assert.equal((await previewImport(input, "", {}, "http")).sourceForm.entry.file.content.trim(), charset);
  const withSite = charset + "\nserver {listen 9500; include snippets/site.inc;}";
  assert.equal((await previewImport(withSite, "", {}, "http")).sourceForm.entry.file.content, withSite);
  for (const misplaced of ["worker_processes 2", "proxy_pass http://example.test", "return 200", "ssl_preread on"]) {
    await assert.rejects(previewImport("http { include site.inc; " + misplaced + "; }", "", {}, "http"));
  }
});

test("infers the scope of included handlers and offers a choice for ambiguous sites", async () => {
  const state = {custom_configs: [], stream_rules: []};
  const udp = "server { listen 19071 udp; include transport.inc; }";
  const ssl = "ssl_preread on; include transport.inc;";
  for (const text of [udp, ssl]) {
    const fragment = configFragment(text, parseConfig(text), "http");
    assert.equal(fragment.scope, "stream");
    assert.equal(fragment.sharedScope, false);
    assert.equal((await previewImport(text, "", state, "http")).sourceForm.entry.file.name, "import.stream");
  }
  const shared = "server { listen 19072; include handler.inc; }";
  for (const scope of ["http", "stream"]) {
    const fragment = configFragment(shared, parseConfig(shared), scope);
    assert.equal(fragment.sharedScope, true);
    assert.equal(fragment.scope, scope);
    assert.equal((await previewImport(shared, "", state, scope)).sourceForm.entry.file.name,
      scope === "http" ? "import.conf" : "import.stream");
  }
  for (const [prefix, scope, page] of [["up", "http", "stream"], ["stream", "stream", "http"]]) {
    const pool = `upstream fnproxy_${prefix}_abcdef123456 { server 127.0.0.1:9800; }`;
    const imported = configFragment(pool, parseConfig(pool), page);
    assert.equal(imported.scope, scope);
    assert.equal(imported.sharedScope, false);
  }
  const wrapped = "http { " + shared + " }";
  assert.equal(configFragment(wrapped, parseConfig(wrapped), "stream").sharedScope, false);
});

const emptyState = {rules: [], stream_rules: []};
const site = "server {listen 19801; server_name form.test; location / {proxy_pass http://127.0.0.1:19802;}}";

test("automatic creation commits the complete verified preview once", async t => {
  const paths = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    paths.push(url);
    const draft = JSON.parse(init.body);
    assert.equal(draft.new_file_name, "site.conf");
    assert.equal(draft.rules[0].name, "site.conf");
    assert.deepEqual(draft.rules[0].domains, ["form.test"]);
    assert.equal(draft.rules[0].inherit_nginx_body_size, true);
    assert.equal(draft.rules[0].root_location.inherit_proxy_defaults, true);
    if (url.endsWith("/save")) assert.deepEqual(draft.expected, [site]);
    return Response.json([site]);
  });
  assert.deepEqual(await createCustomConfig({name:"site.conf", content:site}, emptyState), {kind:"rules", count:1, pools:0});
  assert.deepEqual(paths, ["/api/config-import/preview", "/api/config-import/save"]);
});

test("a named stream file supplies the display name for each converted listener", async t => {
  const sites = [18101, 18102].map(port => `server {listen ${port}; proxy_pass 127.0.0.1:18103;}`);
  const file = {name: "custom-two.stream", content: sites.join("\n")};
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.ok(url.endsWith("/preview") || url.endsWith("/save"));
    const {streams} = JSON.parse(init.body);
    assert.deepEqual(streams.map(rule => [rule.name, rule.listen_port]), [[file.name, 18101], [file.name, 18102]]);
    assert.notEqual(streams[0].id, streams[1].id);
    return Response.json(sites);
  });
  const result = await createCustomConfig(file, emptyState);
  assert.equal(result.kind, "rules");
  assert.equal(result.count, 2);
});

test("automatic creation accepts a reordered root while preserving regex location precedence", async t => {
  const head = "server { listen 19801; server_name files.test; ";
  const listing = "location ^~ /json/ { alias /srv/files/; autoindex on; autoindex_format json; autoindex_exact_size off; autoindex_localtime on; charset utf-8; }";
  const root = "location / { root /srv/files; }";
  const first = "location ~ ^/a { return 201; }";
  const second = "location ~ ^/abc { return 202; }";
  const input = {name: "custom-files.conf", content: head + listing + first + root + second + "}"};
  let rendered = head + root + listing + first + second + "}";
  t.mock.method(globalThis, "fetch", async (url, init) => {
    if (url.endsWith("/custom-configs")) {
      assert.equal(JSON.parse(init.body).content, input.content);
      return Response.json(input);
    }
    assert.ok(url.endsWith("/preview") || url.endsWith("/save"));
    assert.equal(JSON.parse(init.body).rules[0].locations[0].settings.autoindex_exact_size, false);
    return Response.json([rendered]);
  });
  assert.equal((await createCustomConfig(input, emptyState)).kind, "rules");
  rendered = head + root + listing + second + first + "}";
  assert.equal((await createCustomConfig(input, emptyState)).kind, "file");
});

test("mixed files, syntax errors and lossy rendering keep the whole original", async t => {
  const files = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    if (url.endsWith("/preview")) return Response.json([site.replace("proxy_pass", "proxy_buffering off; proxy_pass")]);
    assert.equal(url, "/api/custom-configs");
    const file = JSON.parse(init.body);
    files.push(file.content);
    return Response.json(file);
  });
  for (const [content, issue] of [
    [site + "\nserver {\nif ($arg_a) { return 403; }\n}", /第 3 行.*if/],
    ["server {\nlisten 8080", /第 2 行.*未闭合/],
    [site, /第 1 行.*proxy_buffering/],
  ]) {
    const result = await createCustomConfig({name:"custom-site.conf", content}, emptyState);
    assert.equal(result.kind, "file");
    assert.match(result.reason, issue);
    assert.equal(files.at(-1), content);
  }
});

test("a failed commit or unavailable preview never triggers a second write", async t => {
  let failCommit = false;
  const paths = [];
  t.mock.method(globalThis, "fetch", async url => {
    paths.push(url);
    if (url.endsWith("/preview") && failCommit) return Response.json([site]);
    return Response.json({error:"failed"}, {status:failCommit ? 400 : 503});
  });
  const file = {name:"custom-site.conf", content:site};
  await assert.rejects(createCustomConfig(file, emptyState), /failed/);
  failCommit = true;
  await assert.rejects(createCustomConfig(file, emptyState), /failed/);
  assert.deepEqual(paths, ["/api/config-import/preview","/api/config-import/preview","/api/config-import/save"]);
});

test("a rejected batch points to the failing server and falls back exactly once", async t => {
  const paths = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    paths.push(url);
    const data = JSON.parse(init.body);
    if (url.endsWith("/custom-configs")) return Response.json(data);
    return data.rules.length > 1 ? Response.json({error:"监听地址冲突"}, {status:400}) : Response.json([site]);
  });
  const file = {name:"custom-two.conf", content:site + "\n\n" + site};
  const result = await createCustomConfig(file, emptyState);
  assert.match(result.reason, /第 3 行.*监听地址冲突/);
  assert.deepEqual(paths, ["/api/config-import/preview", "/api/config-import/preview", "/api/custom-configs"]);
});

test("comments stay with their own form and forward references bind to the pool ID", async t => {
  const pool = "upstream app {server 127.0.0.1:19802;}";
  const originalSite = site.replace("127.0.0.1:19802","app").replace("location /", "# 入口 $fnproxy_rule_id\nlocation /");
  const source = "# 网站\n" + originalSite + " # 站点尾\n# 节点组\n" + pool + "\n# 文件尾";
  const paths = [];
  t.mock.method(globalThis, "fetch", async (url, init) => {
    paths.push(url);
    const {pools:[group],rules:[rule]} = JSON.parse(init.body);
    assert.equal(group.nginx_name, "app");
    assert.equal(rule.root_location.upstream_pool_id, group.id);
    assert.deepEqual(rule.comments.map(c => c.text), ["# 网站","# 入口 $fnproxy_rule_id","# 站点尾"]);
    assert.deepEqual(group.comments.map(c => c.text), ["# 节点组","# 文件尾"]);
    return Response.json(["# 节点组\n" + pool + "\n# 文件尾", "# 网站\n" + originalSite + " # 站点尾"]);
  });
  assert.equal((await createCustomConfig({name:"custom-app.conf",content:source},emptyState)).kind, "rules");
  assert.deepEqual(paths,["/api/config-import/preview","/api/config-import/save"]);
});

test("unsupported pool directives keep comments and all servers in the original file", async t => {
  const content = "# 上游\nupstream app {\n zone app 64k;\n server 127.0.0.1:8080;\n}\n" + site;
  const paths = [];
  t.mock.method(globalThis, "fetch",async (url, init) => {
    paths.push(url);
    const file = JSON.parse(init.body);
    assert.equal(file.content,content);
    return Response.json(file);
  });
  assert.match((await createCustomConfig({name:"custom-app.conf",content},emptyState)).reason,/第 3 行.*zone/);
  assert.deepEqual(paths,["/api/custom-configs"]);
});

test("edit a commented HTTP site with a source-file upstream and a literal hash", async () => {
  const {sourceRulePools} = await vite.ssrLoadModule("/src/customConfigCreate.ts");
  const {readCommentedBlocks} = await vite.ssrLoadModule("/src/configComments.ts");
  const {sourceEntries, sourceRuleCandidate, updateSourceBlock, parameterGroups} = await vite.ssrLoadModule("/src/nginxConfig.ts");
  const prefix = "upstream qa052_nodes { server 127.0.0.1:38452; }\n\n";
  const raw = 'server {\n    listen 38452; # 052 测试入口\n    server_name example.test;\n    location / { proxy_pass http://qa052_nodes/__qa_backend; # 052 引用服务组\n    }\n    location = /__qa_backend { return 200 "qa#052"; }\n}';
  const file = {name:"custom-issue5-metrics.conf", content:prefix + raw + "\n"};
  const [entry] = sourceEntries([file]);
  const pools = sourceRulePools(entry, {custom_configs:[file], upstream_pools:[]});
  const {rule, source} = sourceRuleCandidate(entry, [], pools.ids);
  assert.equal(pools.temporary[0].nginx_name, "qa052_nodes");
  assert.equal(rule.root_location.upstream_pool_id, pools.temporary[0].id);
  assert.equal(rule.locations[0].settings.return_target, "qa#052");
  assert.equal(parameterGroups({file:{...file,content:raw}},entry.line)[0].line, 3);
  assert.deepEqual(readCommentedBlocks(raw)[0].comments.map(c=>[c.text, c.anchor]), [
    ["# 052 测试入口", "/server:0/listen:0"], ["# 052 引用服务组", "/server:0/location /:0/proxy_pass:0"],
  ]);
  const tracking = '    set $fnproxy_rule_id "0123456789ab";';
  const tracked = raw.replace("    listen", tracking + " # 追踪\n    listen");
  const trackedFile = {...file, content:prefix + tracked};
  const original = sourceEntries([trackedFile])[0];
  const {sourceBlock} = await vite.ssrLoadModule("/src/nginxConfig.ts");
  const edited = updateSourceBlock(sourceBlock(original).source, tracked.replace("0123456789ab","abcdef123456").replace("38452","38454"));
  assert.equal(edited.content, prefix + tracked.replace("38452","38454"));
  assert.equal(updateSourceBlock(source, raw.replace("    listen",tracking+"\n    listen")).content, file.content);
});

test("a disabled source site may reference an upstream with the display name of a managed pool", async () => {
  const {sourceRulePools} = await vite.ssrLoadModule("/src/customConfigCreate.ts");
  const file = {name:"custom-old.conf",content:"upstream qa052_nodes { server 127.0.0.1:38452; }"};
  const managed = {id:"abcdef123456", name:"qa052_nodes",protocol:"http"};
  const {ids,temporary:[source]} = sourceRulePools({disabled:true,targets:["http://qa052_nodes/path"]},{upstream_pools:[managed],custom_configs:[file]});
  assert.equal(source.nginx_name,"qa052_nodes");
  assert.notEqual(source.name,managed.name);
  assert.equal(ids.get("qa052_nodes"),source.id);
  assert.equal(ids.get("fnproxy_up_abcdef123456"),managed.id);
});
