import assert from "node:assert/strict";
import test from "node:test";
import {
  customMapDefinitions,
  importBlocks,
  locateEditedSite,
  parseConfig,
  sourceEntries,
  sourceRuleCandidate,
  sourceBlock,
  updateSourceBlock,
  withSourceLocationNotes,
} from "../src/nginxConfig.ts";

test("plain-source path notes survive editing and can be cleared without changing surrounding comments", () => {
  const raw = [
    "server {", "    listen 9080;", "    server_name example.test;",
    "    location / { return 200 ok; }", "    # 保留我的注释",
    "    location /api/ { return 200 ok; }", "    location = /api/ { return 200 ok; }", "}",
  ].join("\r\n");
  const file = {name: "custom-notes.conf", content: raw};
  const {source} = sourceBlock(sourceEntries([file])[0]);
  const locations = importBlocks(raw, "").rules[0].locations;
  locations[0].name = '下载 # "A"';
  locations[1].custom_note = true;
  const saved = updateSourceBlock(source, raw, raw, locations).content;
  const reopened = importBlocks(saved, "").rules[0].locations;
  assert.deepEqual(reopened.map(l => [l.name, l.custom_note]), [['下载 # "A"', true], ["/api/", true]]);
  assert.equal(withSourceLocationNotes(saved, reopened), saved);
  assert.equal(withSourceLocationNotes(saved, []), raw);
  const inline = raw.replace("    # 保留我的注释\r\n    location /api/", "    location /other/ { return 200 ok; } location /api/");
  assert.equal(importBlocks(withSourceLocationNotes(inline, locations), "").rules[0].locations[1].name, locations[0].name);
});

test("preserve line offsets, skip maps, and handle escaped or quoted delimiters", () => {
  const content =
    '# comment\nmap $host $v { default "a; }"; }\nserver { listen 443 ssl; server_name one.test; location / { proxy_pass http://127.0.0.1:9080; } }\nserver { listen 9080; return 200 ${name}; }';
  const entries = sourceEntries([{ name: "custom-one.conf", content }]);
  assert.equal(entries.length, 2);
  assert.deepEqual(entries[0].protocols, ["https"]);
  assert.equal(entries[1].line, 4);
  assert.equal(content.slice(entries[1].start, entries[1].start + 6), "server");
  assert.throws(() => parseConfig("server { listen 80;"), /第 1 行/);
});
test("custom maps keep their source line and context across mixed files", () => {
  const http = { name: "custom-app.conf", content: [
    "# map $ignored $comment {}", "map $host $route { default main; }",
    'server { return 200 "map $x $y {}"; }', 'map "$host:$uri" $key { default ""; }',
  ].join("\n") };
  const stream = { name: "custom-app.stream", content: "map $remote_addr $route { default tcp; }" };
  const invalid = { name: "custom-broken.conf", content: "map $a $b {" };
  const { maps, unreadable } = customMapDefinitions([http, invalid, stream]);
  assert.deepEqual(maps.map(m => [m.file.name, m.scope, m.source, m.variable, m.line]), [
    [http.name, "HTTP 全局", "$host", "$route", 2],
    [http.name, "HTTP 全局", "$host:$uri", "$key", 4],
    [stream.name, "Stream 全局", "$remote_addr", "$route", 1],
  ]);
  assert.deepEqual(unreadable, [invalid]);
});

test("static error pages import independent paths and response modes", () => {
  const config = directives => `server { listen 9080; server_name example.test;
    location / { root "/vol1/1000/Web"; index index.html index.htm; ${directives} }
    location /docs/ { alias /srv/docs/; error_page 404 = /docs/missing.html; }
  }`;
  const sample = "error_page 403 = /index.html;";
  const rule = importBlocks(config(sample), "").rules[0];
  assert.deepEqual(rule.root_location.error_pages, {403: {path: "/index.html", use_target_status: true}});
  assert.deepEqual(rule.locations[0].settings.error_pages, {404: {path: "/docs/missing.html", use_target_status: true}});
  const paired = importBlocks(config(sample + ' error_page 404 "/错误 页面.html";'), "").rules[0];
  assert.deepEqual(paired.root_location.error_pages[404], {path: "/错误 页面.html", use_target_status: false});
  for (const extra of ["error_page 403 /other;", "error_page 404 =200 /missing;", "error_page 500 /oops;",
    "error_page 404 //other.test/;", "error_page 404 /../private;", "error_page 404 /$uri;"]) {
    assert.throws(() => importBlocks(config(sample + extra), ""), /error_page/);
  }
});

test("custom site summaries show only the root route's static directory alongside upstreams", () => {
  const content = `server { listen 39769; location / { root "/srv/static site"; } }
    server { root /srv/www; location / { try_files $uri /index.html; }
      location /assets/ { alias /srv/assets/; }
      location /api/ { proxy_pass http://api; }
    }
    server { root /srv/default; location / { proxy_pass http://other; } location /assets { root /srv/assets; } }
    server { root /srv/default; location ^~ / { alias /srv/site/; } }
    server { location /assets { root /srv/assets; } }
    server { root /srv/site; location / { root /srv/other; } location = / { return 204; } }
    server { root /srv/fallback; }`;
  const [files, mixed, proxy, override, subpath, exact, fallback] = sourceEntries([{name: "custom-static.conf", content}]);
  assert.equal(files.staticPath, "/srv/static site");
  assert.deepEqual(files.targets, []);
  assert.equal(mixed.staticPath, "/srv/www");
  assert.deepEqual(mixed.summaryTargets, []);
  assert.deepEqual(mixed.targets, ["http://api"]);
  assert.equal(proxy.staticPath, undefined);
  assert.deepEqual(proxy.targets, ["http://other"]);
  assert.equal(override.staticPath, "/srv/site/");
  assert.equal(subpath.staticPath, undefined);
  assert.equal(exact.staticPath, undefined);
  assert.equal(fallback.staticPath, "/srv/fallback");
});

test("custom site summaries show root upstreams and keep subpath upstreams available to the editor", () => {
  const content = `server { location /api { proxy_pass http://api; }
      location / { proxy_pass http://main; location /nested { proxy_pass http://nested; } }
    }
    server { location ^~ / { proxy_pass http://prefix; } location = / { fastcgi_pass unix:/app.sock; } }
    server { location /only { proxy_pass http://sub; } }
    server { return 301 https://other.test; location / { proxy_pass http://main; } }`;
  const [mixed, exact, subpath, redirect] = sourceEntries([{name: "custom-proxy.conf", content}]);
  assert.deepEqual(mixed.summaryTargets, ["http://main"]);
  assert.deepEqual(mixed.targets, ["http://api", "http://main", "http://nested"]);
  assert.deepEqual(exact.summaryTargets, ["unix:/app.sock"]);
  assert.deepEqual(subpath.summaryTargets, []);
  assert.deepEqual(redirect.summaryTargets, []);
  const [stream] = sourceEntries([{name: "custom-stream.stream", content: "server { listen 9000; proxy_pass upstream; }"}]);
  assert.deepEqual(stream.summaryTargets, ["upstream"]);
});

test("multi-server import, unsupported directives and ambiguous upstream URI", () => {
  const raw =
    "server {listen 19080;server_name test.local; location / { proxy_pass http://127.0.0.1:9000; proxy_read_timeout 5m; expires 3d; }}";
  assert.equal(
    importBlocks(raw + "\n" + raw.replace("test.local", "two.local"), "").rules
      .length,
    2,
  );
  assert.equal(
    importBlocks(raw, "").rules[0].root_location.read_timeout_seconds,
    300,
  );
  assert.throws(
    () => importBlocks(raw.replace("expires 3d;", "\ninclude extra.conf;"), ""),
    /第 2 行/,
  );
  assert.throws(
    () => importBlocks(raw.replace(":9000;", ":9000/$request_uri;"), ""),
    /proxy_pass/,
  );
});

test("preserve a proxy_pass root URI independently for each location", () => {
  const content = `server {
    listen 19080;
    server_name files.test;
    location /files/ { proxy_pass http://127.0.0.1:9000/; expires 30m; add_header Cache-Control public always; }
    location = /keep { proxy_pass https://[::1]; }
    location / { return 404; }
  }`;
  const rule = importBlocks(content, "").rules[0];
  assert.equal(rule.root_location.return_code, 404);
  assert.deepEqual(rule.locations.map(l => l.settings.upstream_path), ["/", ""]);
  const rootProxy = importBlocks(content.replace("return 404;", "proxy_pass https://[::1]/;"), "").rules[0];
  assert.equal(rootProxy.root_location.upstream_path, "/");
  assert.equal(rootProxy.root_location.upstream_port, 443);
  assert.throws(() => importBlocks(content.replace("location /files/", "location ~ /files/"), ""), /proxy_pass/);
});

test("edit only selected server parameters and preserve surrounding source", async () => {
  const { parameterGroups, editParameters } = await import("../src/nginxConfig.ts");
  const content = '# test\nserver { listen 9090 ssl; server_name a b; location / { proxy_set_header X "a;b"; proxy_pass http://old; # note\ninclude custom; } }\nserver { location / { proxy_pass http://old; } }\n';
  const groups = parameterGroups(sourceEntries([{name: "custom-test.conf", content}])[0]);
  assert.deepEqual(groups.map(g => g.title), ["server", "server › location /"]);
  const fields = groups.flatMap(g => g.fields);
  assert.equal(editParameters(content, fields), content);
  const target = fields.find(f => f.original === "http://old");
  target.value = "http://new";
  assert.equal(editParameters(content, fields), content.replace("http://old", "http://new"));
  for (const value of ["", "foo; return 200", "foo # comment", "foo {}"]) {
    target.value = value;
    assert.throws(() => editParameters(content, fields));
  }
});

test("whole-file form preserves scopes, data rows, comments and module directives", async () => {
  const { parameterGroups, editParameters } = await import("../src/nginxConfig.ts");
  const content = [
    "map $host $target {",
    '  "a b" backend; # routing',
    "}",
    "upstream backend { server 127.0.0.1:8011 weight=3; keepalive 8; }",
    "server { location / { if ($arg_test) { custom_module foo",
    "  # keep this comment",
    "  bar; } } }",
    "server { return 204; }",
  ].join("\n");
  const fields = parameterGroups({file: { name: "custom-many.conf", content }}).flatMap(g => g.fields);
  const row = fields.find(f => f.label === "映射条目");
  assert.equal(row.original, '"a b" backend');
  row.value = '"c d" backend';
  fields.find(f => f.directive === "keepalive").value = "12";
  const custom = fields.find(f => f.directive === "custom_module");
  custom.value = custom.original.replace("bar", "baz");
  assert.equal(editParameters(content, fields), content.replace('"a b"', '"c d"').replace("keepalive 8", "keepalive 12").replace("bar;", "baz;"));
  custom.value = "foo;\nadd_header X bad";
  assert.throws(() => editParameters(content, fields));
});

test("import dual-stack SPA with per-path proxy headers, caching and timeouts", () => {
  const config = `server {
    listen 18959;
    listen [::]:18959;
    server_name 192.168.31.95;
    root /vol1/test/points-admin;
    index index.html;
    client_max_body_size 55m;
    location / {
        try_files $uri $uri/ /index.html;
    }
    location /api/ {
        proxy_pass http://127.0.0.1:18080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 60s;
    }
    location /files/ {
        proxy_pass http://127.0.0.1:18081;
        expires 30m;
        add_header Cache-Control "public";
    }
}
`;
  const rule = importBlocks(config, "").rules[0];
  assert.equal(rule.listen_type, "dual");
  assert.equal(rule.listen_port, 18959);
  assert.equal(rule.client_max_body_mb, 55);
  assert.equal(rule.root_location.backend_type, "static");
  assert.equal(rule.root_location.static_path, "/vol1/test/points-admin");
  assert.deepEqual(rule.root_location.index_files, ["index.html"]);
  assert.deepEqual(rule.root_location.try_files, ["$uri", "$uri/", "/index.html"]);
  const [api, files] = rule.locations.map(location => location.settings);
  assert.equal(api.explicit_proxy_headers, true);
  assert.equal(api.request_headers.find(h => h.name === "Host").value, "$host");
  assert.equal(api.proxy_http_version, "1.1");
  assert.equal(api.read_timeout_seconds, 60);
  assert.equal(files.expires, "30m");
  assert.deepEqual(files.response_headers, [{name: "Cache-Control", value: "public", always: false}]);
  assert.throws(() => importBlocks(config.replace("[::]:18959", "[::]:19000"), ""), /listen/);
  assert.throws(() => importBlocks(config.replace("try_files", "unsupported_option"), ""), /unsupported_option/);
});

test("editing a custom rule replaces only its UTF-8 block and retains its tracking identity", () => {
  const prefix = "# 另一个站点\nserver { listen 9090; }\n";
  const suffix = "\n# 结束\n";
  const rendered = 'server {\n    set $fnproxy_rule_id "new";\n    listen 9092;\n}\n';
  for (const tracking of ['', '    set $fnproxy_rule_id "original";\n']) {
    const original = "server {\n" + tracking + "    listen 9091;\n}";
    const file = { name: "custom.conf", content: prefix + original + suffix };
    const entry = sourceEntries([file])[1];
    const { source } = sourceBlock(entry);
    const { content, end } = updateSourceBlock(source, rendered);
    assert.equal(content, prefix + original.replace("9091", "9092") + suffix);
    assert.equal(end, Buffer.byteLength(content.slice(0, -suffix.length)));
  }
});

test("plain HTTP configuration restores advanced location handlers and hostname order", () => {
  for (const [directives, backend] of [
    ["grpc_pass grpcs://127.0.0.1:9000;", "grpc"],
    ["set $memcached_key $uri; memcached_pass 127.0.0.1:9000;", "memcached"],
    ["stub_status;", "status"],
    ["return 302 https://other.test$request_uri;", "return"],
    ["alias /srv/files/; autoindex on;", "static"],
  ]) {
    const config = `server { listen 9002; server_name z.test a.test; location / { ${directives} } }`;
    const rule = importBlocks(config, "").rules[0];
    assert.deepEqual(rule.domains, ["z.test", "a.test"]);
    assert.equal(rule.root_location.backend_type, backend);
  }
});

test("import UTF-8 directory listings without dropping independent charset settings", () => {
  const parse = body => importBlocks(`server { listen 9002; server_name files.test; location / { ${body} } }`, "").rules[0].root_location;
  for (const directives of ["autoindex on; charset utf-8;", "charset UTF-8; autoindex on;", "autoindex on;"]) {
    assert.equal(parse("root /srv/files; " + directives).autoindex, true);
  }
  for (const body of [
    "root /srv/files; autoindex on; charset gbk;",
    "root /srv/files; autoindex off; charset utf-8;",
    "root /srv/files; charset utf-8;",
    "proxy_pass http://127.0.0.1:9000; charset utf-8;",
  ]) assert.throws(() => parse(body), /charset/);
});

test("tracked static sites retain directory options and report the original unsupported directive", () => {
  const config = `# imported site
server {
  listen 9080;
  server_name files.test;
  set $fnproxy_rule_id "07661d5c20dc5a25";
  location ^~ /json/ { alias /srv/files/; autoindex_format json; autoindex_exact_size off; autoindex_localtime on; autoindex on; }
  location / { root /srv/files; autoindex on; charset utf-8; }
}`;
  const candidate = text => sourceRuleCandidate(sourceEntries([{name: "custom-files.conf", content: text}])[0], []);
  const {rule, generated} = candidate(config);
  assert.equal(generated, false);
  assert.equal(rule.root_location.autoindex_format, undefined);
  const listing = rule.locations[0].settings;
  assert.equal(listing.autoindex_format, "json");
  assert.equal(listing.autoindex_exact_size, false);
  assert.equal(listing.autoindex_localtime, true);
  for (const directive of ["autoindex_format other", "autoindex_format json extra", "autoindex_format json; autoindex_format html", "autoindex_exact_size invalid", "random_index on"]) {
    assert.throws(() => candidate(config.replace("autoindex_format json", directive)), /第 6 行 · 请保留为原文/);
  }
  assert.throws(() => candidate(config.replace("autoindex on; }", "autoindex off; }")), /autoindex_format json/);
});

test("conversion errors refer to the complete file, including preceding server blocks", async () => {
  const { sourceRuleCandidate, ConfigLineError } = await import("../src/nginxConfig.ts");
  for (const newline of ["\n", "\r\n"]) {
    const lines = Array(40).fill("");
    lines[0] = "# 中文 🚀";
    lines[2] = "server { listen 8081; } server { listen 8082; }";
    lines[20] = "server { listen 8083; server_name test.local; location / { return 404; }";
    lines[33] = "location /app/ {";
    lines[34] = "    proxy_pass http://127.0.0.1:9000/$request_uri;";
    lines[35] = "} }";
    const entries = sourceEntries([{ name: "custom-test.conf", content: lines.join(newline) }]);
    assert.equal(entries[2].line, 21);
    assert.throws(() => sourceRuleCandidate(entries[2], []),
      error => error instanceof ConfigLineError && error.line === 35 && error.message.includes("第 35 行"));
  }
});

test("import literal proxy paths without adding or removing a slash", () => {
  for (const path of ["", "/", "/backend/", "/backend"]) {
    const config = `server { listen 9080; server_name files.test;
      location / { proxy_pass http://127.0.0.1:9000${path}; }
      location /app/ { proxy_pass https://[::1]:9443${path}; } }`;
    const rule = importBlocks(config, "").rules[0];
    assert.equal(rule.root_location.upstream_path, path);
    assert.equal(rule.locations[0].settings.upstream_path, path);
  }
});

test("refuse lossy handler combinations and rewrites after return", () => {
  const location = body => importBlocks("location /demo { " + body + " }", "target").location;
  assert.throws(() => location("return 204;\nrewrite ^ /changed permanent;"), /第 2 行.*rewrite/);
  assert.throws(() => location("return 204;\nproxy_pass http://127.0.0.1:8001;"), /第 2 行.*proxy_pass/);
  const rule = location("rewrite ^ /changed permanent; return 204;");
  assert.equal(rule.settings.rewrites[0].flag, "permanent");
  assert.equal(rule.settings.return_code, 204);
});

test("import extended path matches, access lists, filters and DAV defaults", () => {
  const config = `server { listen 19091; server_name matrix.test;
    location / { mirror /copy; sub_filter old new; valid_referers server_names; return 204; }
    location ^~ /files/ { root /srv/files; dav_methods PUT DELETE; allow 127.0.0.1; deny all; }
    location ~* ^/assets { return 203; }
    location @fallback { return 404; }
  }`;
  const rule = importBlocks(config, "").rules[0];
  assert.deepEqual(rule.locations.map(l => l.match), ["priority_prefix", "regex_i", "named"]);
  assert.deepEqual(rule.locations[0].settings.deny, ["all"]);
  assert.equal(rule.locations[0].settings.dav.min_delete_depth, 0);
  assert.equal(rule.root_location.sub_filter_once, true);
  assert.equal(rule.root_location.mirror_request_body, true);
  assert.throws(() => importBlocks(config.replace("return 404", "proxy_pass http://127.0.0.1:9000/path"), ""), /proxy_pass/);
});

test("Try Files accepts Nginx arguments and legacy commas, preserving quoted filenames", async () => {
  const {parseDirectiveArguments, formatDirectiveArguments: formatTryFiles} = await import("../src/nginxConfig.ts");
  const parseTryFiles = input => parseDirectiveArguments(input, "try_files");
  const spa = ["$uri", "$uri/", "/index.html"];
  assert.deepEqual(parseTryFiles("$uri $uri/ /index.html"), spa);
  assert.deepEqual(parseTryFiles("$uri, $uri/, /index.html"), spa);
  assert.deepEqual(parseTryFiles(""), []);
  const paths = ["/one two", "/a,b", "/a'b", '/a"b', "/a\\b", "=404"];
  assert.deepEqual(parseTryFiles(formatTryFiles(paths)), paths);
  assert.throws(() => parseTryFiles("$uri"), /回退/);
  assert.throws(() => parseTryFiles('$uri "missing'), /未闭合/);
});

test("resolve declared HTTP pools without losing the original Host or URI", () => {
  const id = "abcdefabcdef";
  const pools = new Map([["api_pool", id]]);
  const body = directives => `server { listen 19092; server_name pools.test; location / {
    proxy_pass http://api_pool/backend/; ${directives}
  } }`;
  const root = importBlocks(body(""), "", 1, pools).rules[0].root_location;
  assert.equal(root.upstream_pool_id, id);
  assert.equal(root.upstream_path, "/backend/");
  const mixed = importBlocks(body("").replace("api_pool/", "API_Pool/"), "", 1, pools).rules[0].root_location;
  assert.equal(mixed.upstream_pool_id, id);
  assert.equal(mixed.request_headers[0].value, "API_Pool");
  assert.deepEqual(root.request_headers.map(h => [h.name,h.value]), [["Host", "api_pool"]]);
  const headers = importBlocks(body("proxy_set_header Host $host; add_header X-Backend $proxy_host;"), "", 1, pools).rules[0].root_location;
  assert.equal(headers.request_headers[0].value, "$host");
  assert.equal(headers.response_headers[0].value, "api_pool");
  assert.equal(importBlocks(body("").replace("api_pool", "fnproxy_up_" + id), "").rules[0].root_location.upstream_pool_id, id);
  assert.throws(() => importBlocks(body(""), ""), /proxy_pass/);
  assert.throws(() => importBlocks(body("proxy_ssl_server_name on;").replace("http:", "https:"), "", 1, pools), /proxy_pass/);
});

test("recover server-level static root and Nginx-escaped location regexes", () => {
  const source = String.raw`server { listen 19093; server_name spa.test;
    root /srv/www; index home.html;
    location ~* "\\.(js|css)$" { expires 1h; }
    location ~ \.txt$ { return 204; }
  }`;
  const rule = importBlocks(source, "").rules[0];
  assert.equal(rule.root_location.static_path, "/srv/www");
  assert.deepEqual(rule.root_location.index_files, ["home.html"]);
  assert.deepEqual(rule.locations.map(l => l.path), [String.raw`\.(js|css)$`, String.raw`\.txt$`]);
});

test("restore independent effective buffering for each location and standalone fragments", () => {
  const config = `server {listen 19094; server_name ws.test;
    location / {proxy_pass http://127.0.0.1:8080; proxy_buffering off;}
    location /mixed {proxy_pass http://127.0.0.1:8080; proxy_buffering on; proxy_request_buffering off;}
    location /inherited {proxy_pass http://127.0.0.1:8080;}
  }`;
  const rule = importBlocks(config, "").rules[0];
  assert.equal(rule.root_location.proxy_buffering, false);
  assert.equal(rule.root_location.proxy_request_buffering, undefined);
  assert.equal(rule.locations[0].settings.proxy_buffering, true);
  assert.equal(rule.locations[0].settings.proxy_request_buffering, false);
  assert.equal(rule.locations[1].settings.proxy_buffering, undefined);
  const raw = "location /ws/ {proxy_pass http://127.0.0.1:8080; proxy_request_buffering on;}";
  assert.equal(importBlocks(raw, "target").location.settings.proxy_request_buffering, true);
  assert.throws(() => importBlocks(raw.replace("on;", "maybe;"), "target"), /proxy_request_buffering/);
  assert.throws(() => importBlocks(raw.replace("on;", "on; proxy_request_buffering off;"), "target"), /proxy_request_buffering/);
});

test("convert wildcard listeners, older TLS HTTP/2 syntax and native request limits", () => {
  const cert = "/cert/abcdefabcdef/";
  const config = `server {listen *:19443 ssl http2; listen [::]:19443 ssl http2; server_name site.test;
    ssl_certificate ${cert}fullchain.pem; ssl_certificate_key ${cert}privkey.pem;
    client_max_body_size 2048k; location / { return 204; }}`;
  const rule = importBlocks(config, "").rules[0];
  assert.equal(rule.listen_type, "dual");
  assert.equal(rule.http2, true);
  assert.equal(rule.client_max_body_size, "2048k");
  assert.equal(rule.client_max_body_mb, 2);
  for (const token of ["512k", "512K", "524288", "1", "1G", "0k", "0008k"]) {
    assert.equal(importBlocks(config.replace("2048k", token), "").rules[0].client_max_body_size, token);
  }
  assert.equal(importBlocks(config.replace("2048k", "0"), "").rules[0].client_max_body_mb, 0);
  for (const invalid of ["512kb", "-1", "101g"]) {
    assert.throws(() => importBlocks(config.replace("2048k", invalid), ""), /client_max_body_size/);
  }
  assert.throws(() => importBlocks(config.replace("[::]:19443 ssl http2", "[::]:19443 ssl"), ""), /listen/);
});

test("persist and restore the original upstream redirect mapping", () => {
  const id = "abcdefabcdef", pools = new Map([["old_pool", id]]);
  const parse = (name, uri, redirect) => importBlocks(`location /api/ { proxy_pass http://${name}${uri}; ${redirect} }`, "target", 1, pools).location.settings;
  for (const uri of ["", "/backend/", "/backend"]) {
    const stored = parse("Old_Pool", uri, "proxy_redirect default;");
    assert.deepEqual(stored.proxy_redirect, {pool_id: id, original_host: "Old_Pool"});
    const canonical = `proxy_redirect "http://Old_Pool${uri || "/"}" "${uri ? "/api/" : "/"}";`;
    assert.deepEqual(parse("fnproxy_up_" + id, uri, canonical).proxy_redirect, stored.proxy_redirect);
  }
  assert.deepEqual(parse("Old_Pool", "/backend", "proxy_redirect off;").proxy_redirect, {pool_id: id, disabled: true});
  assert.throws(() => parse("Old_Pool", "", "proxy_redirect ~pattern replacement;"), /proxy_redirect/);
  assert.throws(() => parse("fnproxy_up_" + id, "", "proxy_redirect http://old/wrong/ /;"), /proxy_redirect/);
});

test("literal punctuation inside an unquoted filename keeps its original argument and offsets", async () => {
  const {parameterGroups, editParameters} = await import("../src/nginxConfig.ts");
  const raw = `server { location / { include /tmp/O'Reilly.inc; return 200 ends}here; } }`;
  const fields = parameterGroups({file: {name: "custom-files.conf", content: raw}}).flatMap(g => g.fields);
  assert.equal(fields.find(f => f.directive === "include").value, "/tmp/O'Reilly.inc");
  assert.equal(fields.find(f => f.directive === "return").value, "200 ends}here");
  assert.equal(editParameters(raw, fields), raw);
  assert.deepEqual(parseConfig(`if ($arg_x = "a b") {return 204;}`)[0].words, ["if", "($arg_x", "=", "a b", ")"]);
  assert.throws(() => parseConfig('include "one"two;'));
  const {parseDirectiveArguments} = await import("../src/nginxConfig.ts");
  const parseTryFiles = input => parseDirectiveArguments(input, "try_files");
  assert.deepEqual(parseTryFiles("/O'Reilly.html =404"), ["/O'Reilly.html", "=404"]);
});

test("list the backends of conditional and nested locations under their own routes", () => {
  const source = `server {
    location /api {
      if ($arg_beta) { proxy_pass http://beta; }
      proxy_pass http://stable;
      location /api/php { fastcgi_pass unix:/run/api.sock; }
    }
    location /write { limit_except GET { proxy_pass http://writer; } }
    location /files { root /srv/www; }
  }`;
  const [site] = sourceEntries([{name: "custom-test.conf", content: source}]);
  assert.deepEqual(site.targets, ["http://beta", "http://stable", "unix:/run/api.sock", "http://writer"]);
  assert.deepEqual(site.routes, ["location /api → http://beta → http://stable", "location /api/php → unix:/run/api.sock",
    "location /write → http://writer", "location /files"]);
});

test("native list fields keep argument boundaries and repeated access directives", async () => {
  const {parseDirectiveArguments: parse, formatDirectiveArguments: format} = await import("../src/nginxConfig.ts");
  const index = ["home page.html", "comma,name.html", "/fallback"];
  assert.deepEqual(parse('index "home page.html" comma,name.html /fallback;', "index"), index);
  assert.deepEqual(parse(format(index), "index"), index);
  assert.deepEqual(parse("allow 192.0.2.1;\nallow 10.0.0.0/8;", "allow", true), ["192.0.2.1", "10.0.0.0/8"]);
  assert.throws(() => parse("allow 10.0.0.1 all;", "allow", true));
  assert.throws(() => parse("allow all; deny all;", "allow", true));
  assert.deepEqual(parse('valid_referers none blocked "~example[0-9]{2,4}";', "valid_referers"), ["none","blocked","~example[0-9]{2,4}"]);
  assert.deepEqual(parse('$uri,v /fallback', "try_files"), ["$uri,v", "/fallback"]);
  assert.deepEqual(parse('$arg_x "$cookie_session,suffix"', "proxy_cache_bypass"), ["$arg_x", "$cookie_session,suffix"]);
  assert.deepEqual(parse("PUT DELETE MKCOL", "dav_methods"), ["PUT","DELETE","MKCOL"]);
});

test("native units and equivalent imported fields retain the exact represented value", async () => {
  const {parseQuantity, formatQuantity} = await import("../src/nginxQuantity.ts");
  for (const [text, unit, value] of [
    ["1h 30m", "seconds", 5400], ["1m30s", "seconds", 90], ["3000ms","seconds",3],
    ["2h","minutes",120], ["120","minutes",2], ["2048K","mib",2], ["1048576","mib",1], ["4k","bytes",4096],
  ]) {
    assert.equal(parseQuantity(text,unit), value);
    assert.equal(parseQuantity(formatQuantity(value,unit),unit), value);
  }
  for (const [text, unit] of [["500ms","seconds"],["512k","mib"],["1m1h","seconds"],["1k!","kib"],["","seconds"]]) {
    assert.throws(() => parseQuantity(text,unit));
  }
  const loc = importBlocks("location /api { proxy_pass http://127.0.0.1:80; proxy_read_timeout 1m30s; }", "target").location;
  assert.equal(loc.settings.read_timeout_seconds,90);
});

test("a disabled custom site remains selectable and round trips without touching its neighbours", async () => {
  const { matchSource, replaceSourceRange } = await import("../src/nginxConfig.ts");
  const raw = 'server {\r\n listen 38452; # 测试入口\r\n server_name example.test; location / { proxy_pass http://nodes/path; }\r\n}';
  const head = '# 说明\nupstream nodes { server 127.0.0.1:8000; }';
  const tail = 'server { listen 38453; }\n';
  const file = {name: "custom-test.conf", content: head + raw + tail, disabled_servers: [0]};
  const entries = sourceEntries([file]);
  assert.equal(entries.length, 2);
  const [site, neighbour] = entries;
  assert.equal(site.title, "example.test");
  assert.equal(matchSource(site, "", "all", "disabled"), true);
  assert.equal(matchSource(neighbour, "", "all", "disabled"), false);
  assert.deepEqual(site.targets, ["http://nodes/path"]);
  const block = sourceBlock(site);
  assert.equal(block.raw, raw);
  assert.equal(replaceSourceRange(block.source, block.raw).content, head + raw + tail);
  assert.equal(sourceEntries([{...file, content: "# server { listen 1234; }\n"}]).length, 0);
});

test("whole-file source edits relocate the selected disabled site without selecting a sibling", () => {
  const server = "server { listen 38452; server_name demo.invalid; }";
  const content = "# 文件头\n" + server + "\nupstream pool { server 127.0.0.1:9000; }\n# 文件尾";
  const [site] = sourceEntries([{name: "custom-demo.conf", content, disabled_servers: [0]}]);
  const moved = locateEditedSite(site, "# 新增注释\n" + content);
  assert.equal(moved.line, site.line + 1);
  assert.equal(sourceBlock(moved).raw, server);
  assert.equal(locateEditedSite(site, content.replace("demo.invalid", "new.invalid")).title, "new.invalid");
  assert.throws(() => locateEditedSite(site, content.replace(server, "")), /唯一定位/);
  assert.throws(() => locateEditedSite(site, "# 新增注释\n" + content + "\n" + server), /唯一定位/);
  assert.deepEqual(sourceEntries([{name: site.file.name, content: "# " + server}]), []);
});

test("source form keeps bound listeners, cleartext HTTP/2 and the actual gateway parameters", () => {
  const raw = 'server { listen 127.0.0.1:18080; listen [::1]:18080; http2 on; server_name qa.invalid; location / { fastcgi_param REQUEST_URI $request_uri; fastcgi_pass 127.0.0.1:9091; } }';
  const rule = importBlocks(raw, "", 1, new Map(), true).rules[0];
  assert.equal(rule.listen_ipv4, "127.0.0.1");
  assert.equal(rule.listen_ipv6, "::1");
  assert.equal(rule.cleartext_http2, true);
  assert.deepEqual(rule.root_location.gateway_params.map(p => [p.name,p.value]), [["REQUEST_URI","$request_uri"]]);
});

test("changing one source field preserves unrelated bytes, directive order and comments", () => {
  const file = {name:"custom-many.conf", content:"# prefix\nserver { listen 127.0.0.1:18080; # entry\n server_name before.test; location / { return 200 'ok'; } }\n# end\n"};
  const {source} = sourceBlock(sourceEntries([file])[0]);
  const baseline = 'server { listen 127.0.0.1:18080; server_name before.test; set $fnproxy_rule_id "abc123"; location "/" { return 200 "ok"; } }';
  assert.equal(updateSourceBlock(source,baseline,baseline).content,file.content);
  assert.equal(updateSourceBlock(source,baseline.replace("before.test","after.test"),baseline).content,file.content.replace("before.test","after.test"));
});
